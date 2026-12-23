package ipampool

import (
	"context"
	"math"
	"slices"
	"time"

	"github.com/Azure/azure-container-networking/crd/nodenetworkconfig/api/v1alpha"
	"github.com/pkg/errors"
	"go.uber.org/zap"
)

const (
	// DefaultMaxIPs default maximum allocatable IPs on a k8s Node.
	DefaultMaxIPs = 250
	// fieldManager is the field manager used when patching the NodeNetworkConfig.
	fieldManager = "azure-cns"
)

type nodeNetworkConfigSpecUpdater interface {
	PatchSpec(context.Context, *v1alpha.NodeNetworkConfigSpec, string) (*v1alpha.NodeNetworkConfig, error)
}

type ipStateStore interface {
	PreparePoolRelease(target int64, ncIDs []string) ([]string, error)
}

type scaler struct {
	batch  int64
	buffer float64
	max    int64
}

type Monitor struct {
	z                     *zap.Logger
	scaler                scaler
	nnccli                nodeNetworkConfigSpecUpdater
	store                 ipStateStore
	demand                int64
	demandSource          <-chan int
	nncSource             <-chan v1alpha.NodeNetworkConfig
	legacyMetricsObserver func(context.Context) error
}

func NewMonitor(z *zap.Logger, store ipStateStore, nnccli nodeNetworkConfigSpecUpdater, demandSource <-chan int, nncSource <-chan v1alpha.NodeNetworkConfig) *Monitor {
	return &Monitor{
		z:            z.With(zap.String("component", "ipam-pool-monitor")),
		store:        store,
		nnccli:       nnccli,
		demandSource: demandSource,
		nncSource:    nncSource,
	}
}

// Start runs the pool reconcile loop.
// Start waits for the first NodeNetworkConfig from nncSource before it reconciles.
// After initialization, Start reconciles on each source update or every 60 seconds.
func (pm *Monitor) Start(ctx context.Context) error {
	pm.z.Debug("starting")
	observe := pm.legacyMetricsObserver
	if observe == nil {
		observe = func(context.Context) error { return nil }
	}
	maxReconcileDelay := time.NewTicker(60 * time.Second)
	defer maxReconcileDelay.Stop()
	var observed *v1alpha.NodeNetworkConfig
	for {
		// proceed when things happen:
		select {
		case <-ctx.Done(): // calling context has closed, we'll exit.
			return errors.Wrap(ctx.Err(), "pool monitor context closed")
		case demand := <-pm.demandSource: // updated demand for IPs, recalculate request
			pm.demand = int64(demand)
			pm.z.Info("demand update", zap.Int64("demand", pm.demand))
		case nnc := <-pm.nncSource:
			observed = &nnc
			pm.scaler.max = min(nnc.Status.Scaler.MaxIPCount, DefaultMaxIPs)
			if pm.scaler.max < 1 {
				pm.scaler.max = DefaultMaxIPs
			}
			pm.scaler.batch = min(max(nnc.Status.Scaler.BatchSize, 1), pm.scaler.max)
			pm.scaler.buffer = math.Abs(float64(nnc.Status.Scaler.RequestThresholdPercent)) / 100
			pm.z.Info("scaler update", zap.Int64("batch", pm.scaler.batch), zap.Float64("buffer", pm.scaler.buffer), zap.Int64("max", pm.scaler.max), zap.Int64("request", nnc.Spec.RequestedIPCount))
		case <-maxReconcileDelay.C: // try to reconcile the pool every maxReconcileDelay to prevent drift or lockups.
		}
		if observed == nil {
			continue
		}
		if err := pm.reconcile(ctx, observed); err != nil {
			pm.z.Error("reconcile failed", zap.Error(err))
		}
		if err := observe(ctx); err != nil {
			pm.z.Error("legacy metrics observer failed", zap.Error(err))
		}
	}
}

func (pm *Monitor) reconcile(ctx context.Context, nnc *v1alpha.NodeNetworkConfig) error {
	// calculate the target state from the current pool state and scaler
	s := pm.scaler
	target := calculateTargetIPCountOrMax(pm.demand, s.batch, s.max, s.buffer)
	pm.z.Info("calculated new request", zap.Int64("demand", pm.demand), zap.Int64("batch", s.batch), zap.Int64("max", s.max), zap.Float64("buffer", s.buffer), zap.Int64("target", target))
	var dynamicNCs []string
	for i := range nnc.Status.NetworkContainers {
		nc := &nnc.Status.NetworkContainers[i]
		if nc.AssignmentMode != v1alpha.Static {
			dynamicNCs = append(dynamicNCs, nc.ID)
		}
	}
	pending, err := pm.store.PreparePoolRelease(target, dynamicNCs)
	if err != nil {
		return errors.Wrap(err, "failed to prepare IP release")
	}
	// The store returns IDs in map order. Do not reorder the informer's slice.
	slices.Sort(pending)
	if target == nnc.Spec.RequestedIPCount {
		observed := slices.Clone(nnc.Spec.IPsNotInUse)
		slices.Sort(observed)
		if slices.Equal(pending, observed) {
			return nil
		}
	}
	spec := v1alpha.NodeNetworkConfigSpec{RequestedIPCount: target, IPsNotInUse: pending}
	if _, err := pm.nnccli.PatchSpec(ctx, &spec, fieldManager); err != nil {
		return errors.Wrap(err, "failed to patch NNC spec")
	}
	pm.z.Info("scaled pool", zap.Int64("request", target))
	return nil
}

// WithLegacyMetricsObserver sets the observer before Start runs.
func (pm *Monitor) WithLegacyMetricsObserver(observer func(context.Context) error) {
	pm.legacyMetricsObserver = observer
}

// calculateTargetIPCountOrMax calculates the target IP count request
// using the scaling function and clamps the result at maxIPs.
func calculateTargetIPCountOrMax(demand, batch, maxIPs int64, buffer float64) int64 {
	targetRequest := calculateTargetIPCount(demand, batch, buffer)
	if targetRequest > maxIPs {
		// clamp request at maxIPs
		targetRequest = maxIPs
	}
	return targetRequest
}

// calculateTargetIPCount calculates an IP count request based on the
// current demand, batch size, and buffer.
// ref: https://github.com/Azure/azure-container-networking/blob/master/docs/feature/ipammath/0-background.md
// the idempotent scaling function is:
// Target = Batch \times \lceil buffer + \frac{Demand}{Batch} \rceil
func calculateTargetIPCount(demand, batch int64, buffer float64) int64 {
	return batch * int64(math.Ceil(buffer+float64(demand)/float64(batch)))
}
