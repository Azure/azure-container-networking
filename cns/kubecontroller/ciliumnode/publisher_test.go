package ciliumnode

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const (
	testNode    = "node-1"
	testPodCIDR = "10.244.1.0/24"
)

// fakeAPI serves a single CiliumNode (or none) and records merge patches.
type fakeAPI struct {
	client.Writer // only Patch is implemented

	mu      sync.Mutex
	cn      *unstructured.Unstructured
	patches []string
}

func (f *fakeAPI) Get(_ context.Context, key client.ObjectKey, obj client.Object, _ ...client.GetOption) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.cn == nil || key.Name != f.cn.GetName() {
		return apierrors.NewNotFound(schema.GroupResource{Group: "cilium.io", Resource: "ciliumnodes"}, key.Name) //nolint:wrapcheck // the fake returns the API server's NotFound as-is
	}
	f.cn.DeepCopyInto(obj.(*unstructured.Unstructured))
	return nil
}

func (f *fakeAPI) List(context.Context, client.ObjectList, ...client.ListOption) error {
	panic("not implemented")
}

func (f *fakeAPI) Patch(_ context.Context, obj client.Object, patch client.Patch, _ ...client.PatchOption) error {
	data, err := patch.Data(obj)
	if err != nil {
		return fmt.Errorf("failed to get patch data: %w", err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.cn == nil {
		return apierrors.NewNotFound(schema.GroupResource{Group: "cilium.io", Resource: "ciliumnodes"}, obj.GetName()) //nolint:wrapcheck // the fake returns the API server's NotFound as-is
	}
	f.patches = append(f.patches, string(data))
	return nil
}

func (f *fakeAPI) setCiliumNode(podCIDRs ...string) {
	cn := &unstructured.Unstructured{}
	cn.SetGroupVersionKind(GVK)
	cn.SetName(testNode)
	if podCIDRs != nil {
		_ = unstructured.SetNestedStringSlice(cn.Object, podCIDRs, "spec", "ipam", "podCIDRs")
	}
	f.mu.Lock()
	f.cn = cn
	f.mu.Unlock()
}

func (f *fakeAPI) patchCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.patches)
}

func newTestPublisher(api *fakeAPI) *Publisher {
	p := New(api, api, testNode, zap.NewNop())
	p.retryInterval = 10 * time.Millisecond
	p.resyncInterval = time.Hour
	return p
}

func TestSyncPatchesMissingPodCIDRs(t *testing.T) {
	api := &fakeAPI{}
	api.setCiliumNode()
	p := newTestPublisher(api)
	p.SetPrefixes([]string{testPodCIDR})

	require.NoError(t, p.sync(t.Context()))
	assert.Equal(t, []string{`{"spec":{"ipam":{"podCIDRs":["10.244.1.0/24"]}}}`}, api.patches)
}

func TestSyncSkipsEquivalentPodCIDRs(t *testing.T) {
	api := &fakeAPI{}
	api.setCiliumNode("fd00::/64", testPodCIDR)
	p := newTestPublisher(api)
	// unmasked and in a different order, but the same set
	p.SetPrefixes([]string{"10.244.1.7/24", "fd00::5/64"})

	require.NoError(t, p.sync(t.Context()))
	assert.Empty(t, api.patches)
}

func TestSyncReplacesStalePodCIDRs(t *testing.T) {
	api := &fakeAPI{}
	api.setCiliumNode("10.244.9.0/24")
	p := newTestPublisher(api)
	p.SetPrefixes([]string{testPodCIDR})

	require.NoError(t, p.sync(t.Context()))
	assert.Equal(t, []string{`{"spec":{"ipam":{"podCIDRs":["10.244.1.0/24"]}}}`}, api.patches)
}

func TestSyncMissingCiliumNode(t *testing.T) {
	api := &fakeAPI{}
	p := newTestPublisher(api)
	p.SetPrefixes([]string{testPodCIDR})

	require.ErrorIs(t, p.sync(t.Context()), errCiliumNodeNotFound)
	assert.Empty(t, api.patches)
}

func TestSyncWithoutPrefixesDoesNothing(t *testing.T) {
	api := &fakeAPI{}
	api.setCiliumNode(testPodCIDR)
	p := newTestPublisher(api)
	// non-overlay NNCs yield no prefixes, which must never clear the CiliumNode
	p.SetPrefixes(nil)
	p.SetPrefixes([]string{"not-a-prefix"})

	require.NoError(t, p.sync(t.Context()))
	assert.Empty(t, api.patches)
}

func TestSetPrefixesEmptyStopsPublishing(t *testing.T) {
	api := &fakeAPI{}
	api.setCiliumNode()
	p := newTestPublisher(api)
	p.SetPrefixes([]string{testPodCIDR})
	require.NoError(t, p.sync(t.Context()))
	require.Equal(t, 1, api.patchCount())

	// the last overlay NC is removed, then the CiliumNode is recreated: the
	// retired range must not be republished, and nothing is cleared either
	p.SetPrefixes(nil)
	api.setCiliumNode()
	require.NoError(t, p.sync(t.Context()))
	assert.Equal(t, 1, api.patchCount())
}

func TestNormalize(t *testing.T) {
	p := newTestPublisher(&fakeAPI{})
	got := p.normalize([]string{"fd00::1/64", "10.244.2.9/24", "bogus", testPodCIDR, "10.244.2.0/24"})
	assert.Equal(t, []string{testPodCIDR, "10.244.2.0/24", "fd00::/64"}, got)
}

func TestRunPublishesOnceCiliumNodeAppears(t *testing.T) {
	api := &fakeAPI{}
	p := newTestPublisher(api)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan struct{})
	go func() {
		p.Run(ctx)
		close(done)
	}()

	p.SetPrefixes([]string{testPodCIDR})
	// the agent creates the CiliumNode later; the retry interval picks it up
	time.Sleep(30 * time.Millisecond)
	assert.Zero(t, api.patchCount())
	api.setCiliumNode()
	require.Eventually(t, func() bool { return api.patchCount() == 1 }, time.Second, 5*time.Millisecond)

	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("Run did not return after context cancellation")
	}
}

func TestRunSlowsDownAfterRetryWindow(t *testing.T) {
	api := &countingAPI{}
	p := New(api, api, testNode, zap.NewNop())
	p.retryInterval = 10 * time.Millisecond
	p.retryWindow = 100 * time.Millisecond
	p.resyncInterval = 200 * time.Millisecond
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	go p.Run(ctx)

	p.SetPrefixes([]string{testPodCIDR})
	time.Sleep(150 * time.Millisecond)
	// every 10ms during the 100ms window: ~11 GETs
	fast := api.count()
	assert.Greater(t, fast, 5)
	time.Sleep(300 * time.Millisecond)
	cancel()
	// every 200ms after the window: 1-2 GETs in 300ms (30 without the window)
	assert.LessOrEqual(t, api.count()-fast, 4)
}

// countingAPI never has the CiliumNode and counts the GETs.
type countingAPI struct {
	fakeAPI
	gets int
}

func (c *countingAPI) Get(ctx context.Context, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
	c.mu.Lock()
	c.gets++
	c.mu.Unlock()
	return c.fakeAPI.Get(ctx, key, obj, opts...)
}

func (c *countingAPI) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.gets
}
