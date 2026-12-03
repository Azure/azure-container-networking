package nodenetworkconfig

import (
	"context"
	"sync"

	"github.com/Azure/azure-container-networking/cns"
	"github.com/Azure/azure-container-networking/cns/logger"
	"github.com/Azure/azure-container-networking/cns/restserver"
	cnstypes "github.com/Azure/azure-container-networking/cns/types"
	"github.com/Azure/azure-container-networking/crd/nodenetworkconfig"
	"github.com/Azure/azure-container-networking/crd/nodenetworkconfig/api/v1alpha"
	"github.com/pkg/errors"
	v1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
)

type cnsClient interface {
	CreateOrUpdateNetworkContainersInternal([]restserver.NetworkContainerGoal) cnstypes.ResponseCode
	MustEnsureNoStaleNCs(validNCIDs []string)
}

type nodenetworkconfigSink func(*v1alpha.NodeNetworkConfig) error

// Deprecated: use nodenetworkconfigSink instead
type nodeNetworkConfigListener interface {
	// Deprecated: use nodenetworkconfigSink instead
	Update(*v1alpha.NodeNetworkConfig) error // phasing this out in favor of the sink
}

type nncGetter interface {
	Get(context.Context, types.NamespacedName) (*v1alpha.NodeNetworkConfig, error)
}

// Reconciler watches for CRD status changes
type Reconciler struct {
	cnscli             cnsClient
	ipampoolmonitorcli nodenetworkconfigSink
	nnccli             nncGetter
	once               sync.Once
	started            chan any
	nodeIP             string
	isSwiftV2          bool
	initializer        nodenetworkconfigSink
	ipv6PrefixClamp    int
	prefixSinks        []func([]string) error
}

// NewReconciler creates a NodeNetworkConfig Reconciler which will get updates from the Kubernetes
// apiserver for NNC events.
// Provided nncListeners are passed the NNC after the Reconcile preprocesses it. Note: order matters! The
// passed Listeners are notified in the order provided.
func NewReconciler(cnscli cnsClient, initializer nodenetworkconfigSink, monitor nodeNetworkConfigListener, nodeIP string, isSwiftV2 bool, ipv6PrefixClamp int, enableBlackholeRoutes bool) *Reconciler {
	r := &Reconciler{
		cnscli:             cnscli,
		ipampoolmonitorcli: monitor.Update,
		started:            make(chan any),
		nodeIP:             nodeIP,
		isSwiftV2:          isSwiftV2,
		initializer:        initializer,
		ipv6PrefixClamp:    ipv6PrefixClamp,
	}
	r.configurePlatformSink(enableBlackholeRoutes)
	return r
}

// WithPrefixSink registers fn to receive the overlay NCs' primary prefixes on
// every reconcile, after the NCs are applied. Sinks run as NNC listeners: an
// error fails the reconcile and delays the Reconciler from being Started.
func (r *Reconciler) WithPrefixSink(fn func([]string) error) {
	r.prefixSinks = append(r.prefixSinks, fn)
}

// Reconcile is called on CRD status changes
func (r *Reconciler) Reconcile(ctx context.Context, req reconcile.Request) (reconcile.Result, error) {
	listenersToNotify := []nodenetworkconfigSink{}
	nnc, err := r.nnccli.Get(ctx, req.NamespacedName)
	if err != nil {
		if apierrors.IsNotFound(err) {
			hasNNC.Set(0)
			logger.Printf("[cns-rc] CRD not found, ignoring %v", err)
			return reconcile.Result{}, errors.Wrapf(client.IgnoreNotFound(err), "NodeNetworkConfig %v not found", req.NamespacedName)
		}
		logger.Errorf("[cns-rc] Error retrieving CRD from cache : %v", err)
		return reconcile.Result{}, errors.Wrapf(err, "failed to get NodeNetworkConfig %v", req.NamespacedName)
	}
	hasNNC.Set(1)
	logger.Printf("[cns-rc] CRD Spec: %+v", nnc.Spec)

	ipAssignments := 0

	// during node upgrades, an nnc may be updated with new ncs. at any given time, only the ncs
	// that exist in the nnc are valid. any others that may have been previously created and no
	// longer exist in the nnc should be considered stale.
	ncCount := len(nnc.Status.NetworkContainers)
	ncs.Set(float64(ncCount))
	validNCIDs := make([]string, ncCount)
	for i := range nnc.Status.NetworkContainers {
		validNCIDs[i] = nnc.Status.NetworkContainers[i].ID
	}
	r.cnscli.MustEnsureNoStaleNCs(validNCIDs)

	// call initFunc on first reconcile and never again
	if r.initializer != nil {
		if err := r.initializer(nnc); err != nil {
			logger.Errorf("[cns-rc] initializer failed during reconcile: %v", err)
			return reconcile.Result{}, errors.Wrap(err, "initializer failed during reconcile")
		}
		r.initializer = nil
	}

	// for each NC, parse it in to a CreateNCRequest and forward it to the appropriate Listener
	goals := make([]restserver.NetworkContainerGoal, 0, ncCount)
	// Dual-stack overlay uses separate IPv4 and IPv6 network containers.
	var prefixes []string
	for i := range nnc.Status.NetworkContainers {
		// check if this NC matches the Node IP if we have one to check against
		if r.nodeIP != "" {
			if r.nodeIP != nnc.Status.NetworkContainers[i].NodeIP {
				// skip this NC since it was created for a different node
				logger.Printf("[cns-rc] skipping network container %s found in NNC because node IP doesn't match, got %s, expected %s",
					nnc.Status.NetworkContainers[i].ID, nnc.Status.NetworkContainers[i].NodeIP, r.nodeIP)
				continue
			}
		}

		var req *cns.CreateNetworkContainerRequest
		var err error
		validateVersion := false
		switch nnc.Status.NetworkContainers[i].AssignmentMode { //nolint:exhaustive // skipping dynamic case
		// For Overlay and Vnet Scale Scenarios
		case v1alpha.Static:
			req, err = CreateNCRequestFromStaticNC(nnc.Status.NetworkContainers[i], r.isSwiftV2, r.ipv6PrefixClamp)
			if nnc.Status.NetworkContainers[i].Type == v1alpha.Overlay {
				prefixes = append(prefixes, nnc.Status.NetworkContainers[i].PrimaryIP)
			}
		// For Pod Subnet scenario
		default: // For backward compatibility, default will be treated as Dynamic too.
			req, err = CreateNCRequestFromDynamicNC(nnc.Status.NetworkContainers[i])
			validateVersion = true
			// in dynamic, we will also push this NNC to the IPAM Pool Monitor when we're done.
			listenersToNotify = append(listenersToNotify, r.ipampoolmonitorcli)
		}

		if err != nil {
			logger.Errorf("[cns-rc] failed to generate CreateNCRequest from NC: %v, assignmentMode %s", err,
				nnc.Status.NetworkContainers[i].AssignmentMode)
			return reconcile.Result{}, errors.Wrapf(err, "failed to generate CreateNCRequest from NC "+
				"assignmentMode %s", nnc.Status.NetworkContainers[i].AssignmentMode)
		}

		goals = append(goals, restserver.NetworkContainerGoal{Request: req, ValidateVersion: validateVersion})
		ipAssignments += len(req.SecondaryIPConfigs)
	}

	for _, sink := range r.prefixSinks {
		listenersToNotify = append(listenersToNotify, func(*v1alpha.NodeNetworkConfig) error {
			return sink(prefixes)
		})
	}

	// apply all NCs of the NNC together, so that a failure leaves CNS state unchanged
	responseCode := r.cnscli.CreateOrUpdateNetworkContainersInternal(goals)
	if err := restserver.ResponseCodeToError(responseCode); err != nil {
		logger.Errorf("[cns-rc] Error creating or updating NCs in reconcile: %v", err) //nolint:staticcheck // will migrate to logger/v2
		return reconcile.Result{}, errors.Wrap(err, "failed to create or update network containers")
	}

	// record assigned IPs metric
	allocatedIPs.Set(float64(ipAssignments))

	// push the NNC to the registered NNC listeners.
	for _, l := range listenersToNotify {
		if err := l(nnc); err != nil {
			return reconcile.Result{}, errors.Wrap(err, "nnc listener return error during update")
		}
	}

	// we have received and pushed an NNC update, we are "Started"
	r.once.Do(func() {
		close(r.started)
		logger.Printf("[cns-rc] CNS NNC Reconciler Started")
	})
	return reconcile.Result{}, nil
}

// Started blocks until the Reconciler has reconciled at least once,
// then, and any time that it is called after that, it immediately returns true.
// It accepts a cancellable Context and if the context is closed
// before Start it will return false. Passing a closed Context after the
// Reconciler is started is indeterminate.
func (r *Reconciler) Started(ctx context.Context) (bool, error) {
	select {
	case <-r.started:
		return true, nil
	case <-ctx.Done():
		return false, errors.Wrap(ctx.Err(), "context closed")
	}
}

// SetupWithManager Sets up the reconciler with a new manager, filtering using NodeNetworkConfigFilter on nodeName.
// filterGenerationChange will check the old and new object's generation and only reconcile updates where the
// generation is the same. This is typically used in IPAMv1 but should be set to false in IPAMv2.
func (r *Reconciler) SetupWithManager(mgr ctrl.Manager, node *v1.Node, filterGenerationChange bool) error {
	r.nnccli = nodenetworkconfig.NewClient(mgr.GetClient())
	err := ctrl.NewControllerManagedBy(mgr).
		For(&v1alpha.NodeNetworkConfig{}).
		WithEventFilter(predicate.Funcs{
			// ignore delete events.
			DeleteFunc: func(event.DeleteEvent) bool {
				return false
			},
			UpdateFunc: func(ue event.UpdateEvent) bool {
				if ue.ObjectOld == nil || ue.ObjectNew == nil {
					return false
				}
				if filterGenerationChange {
					return ue.ObjectOld.GetGeneration() == ue.ObjectNew.GetGeneration()
				}
				return true
			},
		}).
		WithEventFilter(predicate.NewPredicateFuncs(func(object client.Object) bool {
			// match on node controller ref for all other events.
			return metav1.IsControlledBy(object, node)
		})).
		WithEventFilter(predicate.NewPredicateFuncs(func(object client.Object) bool {
			// only process events on objects that are not being deleted.
			return object.GetDeletionTimestamp().IsZero()
		})).
		Complete(r)
	if err != nil {
		return errors.Wrap(err, "failed to set up reconciler with manager")
	}
	return nil
}
