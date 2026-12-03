// Package ciliumnode publishes the node's overlay pod CIDRs to its CiliumNode.
//
// Under Cilium's delegated IPAM nobody writes CiliumNode.spec.ipam.podCIDRs, so
// Cilium has no per-node pod CIDR for the local node (it uses a placeholder) nor
// for remote nodes (hybrid routing and ClusterMesh need it). In overlay mode the
// node's pod CIDR is the overlay NC's primary prefix from the NodeNetworkConfig,
// which this package mirrors into the CiliumNode.
//
// The Publisher is deliberately decoupled from the NNC reconciler's success path:
// the CiliumNode is created by the Cilium agent, which may come up after CNS (or
// never, e.g. with CiliumNode creation disabled), and CNS must keep serving IPs
// regardless. The Publisher never creates or deletes CiliumNodes; it only
// merge-patches spec.ipam.podCIDRs on an existing one, and keeps retrying in the
// background until it can.
package ciliumnode

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"sync"
	"time"

	"go.uber.org/zap"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// GVK is the CiliumNode kind. It is accessed as unstructured because importing
// Cilium's API types would pull ~200 Cilium agent packages into CNS for a
// single field.
var GVK = schema.GroupVersionKind{Group: "cilium.io", Version: "v2", Kind: "CiliumNode"}

// ciliumNodePodCIDRs is the only part of a CiliumNode the Publisher reads and
// patches. Marshaled, it is the merge patch that sets spec.ipam.podCIDRs;
// omitempty keeps an empty set from becoming a null, which would delete the field.
type ciliumNodePodCIDRs struct {
	Spec struct {
		IPAM struct {
			PodCIDRs []string `json:"podCIDRs,omitempty"`
		} `json:"ipam"`
	} `json:"spec"`
}

const (
	// DefaultRetryInterval is the retry delay while the CiliumNode is missing or
	// can't be patched, for the first DefaultRetryWindow of consecutive failures.
	// A starting agent creates its CiliumNode within seconds, and when Cilium is
	// configured to require a pod CIDR (k8s-require-ipv4-pod-cidr) it waits for
	// this one, so retries are frequent at first.
	DefaultRetryInterval = 5 * time.Second
	// DefaultRetryWindow is how long the Publisher keeps retrying every
	// DefaultRetryInterval. Afterwards it retries every resync interval, so a node
	// whose CiliumNode never appears (e.g. Cilium with CiliumNode creation
	// disabled) settles at one GET per resync interval.
	DefaultRetryWindow = 5 * time.Minute
	// DefaultResyncInterval is how often the Publisher re-checks a published
	// CiliumNode, so that a recreated or modified CiliumNode is repaired.
	DefaultResyncInterval = 5 * time.Minute
)

var errCiliumNodeNotFound = errors.New("ciliumnode: not found")

// Publisher mirrors the node's overlay pod CIDRs into CiliumNode.spec.ipam.podCIDRs.
type Publisher struct {
	reader   client.Reader
	writer   client.Writer
	nodeName string
	logger   *zap.Logger

	retryInterval  time.Duration
	retryWindow    time.Duration
	resyncInterval time.Duration

	mu       sync.Mutex
	prefixes []string // normalized desired pod CIDRs; nil until the first NNC

	trigger chan struct{}
	lastErr string // last logged sync error, to log state changes only
}

// New returns a Publisher for the CiliumNode named nodeName. reader should be an
// uncached reader (e.g. manager.GetAPIReader()) so that no CiliumNode informer is
// needed: the CiliumNode CRD may not be installed when CNS starts.
func New(reader client.Reader, writer client.Writer, nodeName string, logger *zap.Logger) *Publisher {
	return &Publisher{
		reader:         reader,
		writer:         writer,
		nodeName:       nodeName,
		logger:         logger.With(zap.String("component", "ciliumnode-podcidr-publisher")),
		retryInterval:  DefaultRetryInterval,
		retryWindow:    DefaultRetryWindow,
		resyncInterval: DefaultResyncInterval,
		trigger:        make(chan struct{}, 1),
	}
}

// SetPrefixes records the desired pod CIDRs (the overlay NCs' primary prefixes)
// and wakes up the publishing loop if they changed. It never blocks and never
// fails, so it is safe to call from the NNC reconciler. Invalid prefixes are
// logged and dropped. An empty set (no overlay NCs) stops publishing, so a
// retired range isn't republished; the Publisher never clears a CiliumNode's
// pod CIDRs.
func (p *Publisher) SetPrefixes(prefixes []string) {
	normalized := p.normalize(prefixes)
	p.mu.Lock()
	changed := !slices.Equal(p.prefixes, normalized)
	if changed {
		p.prefixes = normalized
	}
	p.mu.Unlock()
	if !changed {
		return
	}
	if len(normalized) == 0 {
		p.logger.Info("no overlay pod CIDRs, stopped publishing to CiliumNode")
		return
	}
	p.logger.Info("overlay pod CIDRs updated", zap.Strings("podCIDRs", normalized))
	select {
	case p.trigger <- struct{}{}:
	default:
	}
}

// Run publishes the pod CIDRs until ctx is done: immediately on SetPrefixes
// changes, every retryInterval during the first retryWindow of consecutive
// failures, and every resyncInterval otherwise.
func (p *Publisher) Run(ctx context.Context) {
	timer := time.NewTimer(p.resyncInterval)
	defer timer.Stop()
	var failingSince time.Time // zero while in sync
	for {
		select {
		case <-ctx.Done():
			return
		case <-p.trigger:
		case <-timer.C:
		}

		err := p.sync(ctx)
		p.logSyncError(err)
		next := p.resyncInterval
		if err != nil {
			if failingSince.IsZero() {
				failingSince = time.Now()
			}
			if time.Since(failingSince) < p.retryWindow {
				next = p.retryInterval
			}
		} else {
			failingSince = time.Time{}
		}
		timer.Reset(next)
	}
}

// sync makes the CiliumNode's pod CIDRs match the desired ones.
func (p *Publisher) sync(ctx context.Context) error {
	p.mu.Lock()
	desired := p.prefixes
	p.mu.Unlock()
	if len(desired) == 0 {
		// no overlay NCs: nothing to publish, and the Publisher never clears a
		// CiliumNode's pod CIDRs
		return nil
	}

	cn := &unstructured.Unstructured{}
	cn.SetGroupVersionKind(GVK)
	if err := p.reader.Get(ctx, types.NamespacedName{Name: p.nodeName}, cn); err != nil {
		if apierrors.IsNotFound(err) {
			return errCiliumNodeNotFound
		}
		return fmt.Errorf("failed to get CiliumNode: %w", err)
	}

	var current ciliumNodePodCIDRs
	if err := runtime.DefaultUnstructuredConverter.FromUnstructured(cn.Object, &current); err != nil {
		p.logger.Warn("ignoring malformed CiliumNode spec.ipam.podCIDRs", zap.Error(err))
	}
	if slices.Equal(p.normalize(current.Spec.IPAM.PodCIDRs), desired) {
		return nil
	}

	var want ciliumNodePodCIDRs
	want.Spec.IPAM.PodCIDRs = desired
	patch, err := json.Marshal(want)
	if err != nil {
		return fmt.Errorf("failed to marshal CiliumNode patch: %w", err)
	}
	if err := p.writer.Patch(ctx, cn, client.RawPatch(types.MergePatchType, patch)); err != nil {
		if apierrors.IsNotFound(err) {
			return errCiliumNodeNotFound
		}
		return fmt.Errorf("failed to patch CiliumNode: %w", err)
	}
	p.logger.Info("published pod CIDRs to CiliumNode",
		zap.String("ciliumNode", p.nodeName), zap.Strings("old", current.Spec.IPAM.PodCIDRs), zap.Strings("new", desired))
	return nil
}

// logSyncError logs sync failures only when they change, so a CiliumNode that
// doesn't exist yet doesn't log every retry.
func (p *Publisher) logSyncError(err error) {
	msg := ""
	if err != nil {
		msg = err.Error()
	}
	if msg == p.lastErr {
		return
	}
	p.lastErr = msg
	switch {
	case err == nil:
		p.logger.Info("CiliumNode pod CIDRs in sync")
	case errors.Is(err, errCiliumNodeNotFound):
		p.logger.Info("waiting for the Cilium agent to create the CiliumNode", zap.String("ciliumNode", p.nodeName))
	case meta.IsNoMatchError(err):
		p.logger.Info("CiliumNode CRD not installed yet, will retry")
	default:
		p.logger.Warn("failed to publish pod CIDRs to CiliumNode, will retry", zap.Error(err))
	}
}

// normalize masks and sorts the prefixes (IPv4 first) and drops duplicates and
// invalid entries, so that equivalent sets compare equal.
func (p *Publisher) normalize(in []string) []string {
	parsed := make([]netip.Prefix, 0, len(in))
	for _, s := range in {
		pfx, err := netip.ParsePrefix(s)
		if err != nil {
			p.logger.Warn("ignoring invalid pod CIDR", zap.String("prefix", s), zap.Error(err))
			continue
		}
		parsed = append(parsed, pfx.Masked())
	}
	slices.SortFunc(parsed, func(a, b netip.Prefix) int {
		if a.Addr().Is4() != b.Addr().Is4() {
			if a.Addr().Is4() {
				return -1
			}
			return 1
		}
		if c := a.Addr().Compare(b.Addr()); c != 0 {
			return c
		}
		return a.Bits() - b.Bits()
	})
	parsed = slices.Compact(parsed)
	out := make([]string, len(parsed))
	for i, pfx := range parsed {
		out[i] = pfx.String()
	}
	return out
}
