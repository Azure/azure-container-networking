package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Azure/azure-container-networking/cns"
	"github.com/Azure/azure-container-networking/cns/fakes"
	"github.com/Azure/azure-container-networking/cns/logger"
	"github.com/Azure/azure-container-networking/crd/multitenancy"
	mtv1alpha1 "github.com/Azure/azure-container-networking/crd/multitenancy/api/v1alpha1"
	"github.com/Azure/azure-container-networking/nmagent"
	"github.com/pkg/errors"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
)

const (
	testHomeAZ   = "AZ03"
	testNodeName = "test-node"
	testNodeUID  = "node-uid"
	testVMID     = "vm-id"
)

// MockHTTPClient is a mock implementation of HTTPClient
type MockHTTPClient struct {
	Response *http.Response
	Err      error
}

// Post is the implementation of the Post method for MockHTTPClient
func (m *MockHTTPClient) Do(_ *http.Request) (*http.Response, error) {
	return m.Response, m.Err
}

func TestSendRegisterNodeRequest_StatusOK(t *testing.T) {
	ctx := context.Background()
	logger.InitLogger("testlogs", 0, 0, "./")
	httpServiceFake := fakes.NewHTTPServiceFake()
	nodeRegisterReq := cns.NodeRegisterRequest{
		NumCores:             2,
		NmAgentSupportedApis: nil,
	}

	url := "https://localhost:9000/api"

	// Create a mock HTTP client
	mockResponse := &http.Response{
		StatusCode: http.StatusOK,
		Body:       io.NopCloser(bytes.NewBufferString(`{"status": "success", "OrchestratorType": "Kubernetes", "DncPartitionKey": "1234", "NodeID": "5678"}`)),
		Header:     make(http.Header),
	}

	mockClient := &MockHTTPClient{Response: mockResponse, Err: nil}

	assert.NoError(t, sendRegisterNodeRequest(ctx, mockClient, httpServiceFake, nodeRegisterReq, url))
}

func TestSendRegisterNodeRequest_StatusAccepted(t *testing.T) {
	ctx := context.Background()
	logger.InitLogger("testlogs", 0, 0, "./")
	httpServiceFake := fakes.NewHTTPServiceFake()
	nodeRegisterReq := cns.NodeRegisterRequest{
		NumCores:             2,
		NmAgentSupportedApis: nil,
	}

	url := "https://localhost:9000/api"

	// Create a mock HTTP client
	mockResponse := &http.Response{
		StatusCode: http.StatusAccepted,
		Body:       io.NopCloser(bytes.NewBufferString(`{"status": "accepted", "OrchestratorType": "Kubernetes", "DncPartitionKey": "1234", "NodeID": "5678"}`)),
		Header:     make(http.Header),
	}

	mockClient := &MockHTTPClient{Response: mockResponse, Err: nil}

	assert.Error(t, sendRegisterNodeRequest(ctx, mockClient, httpServiceFake, nodeRegisterReq, url))
}

// mockIMDSClient is a mock implementation of the VMUniqueIDGetter interface
type mockIMDSClient struct {
	vmUniqueID string
	err        error
}

func (m *mockIMDSClient) GetVMUniqueID(_ context.Context) (string, error) {
	return m.vmUniqueID, m.err
}

type homeAZGetterFunc func(context.Context) (nmagent.AzResponse, error)

func (f homeAZGetterFunc) GetHomeAz(ctx context.Context) (nmagent.AzResponse, error) {
	return f(ctx)
}

func testNodeInfo(t *testing.T, node *corev1.Node, vmID, homeAZ string) *mtv1alpha1.NodeInfo {
	t.Helper()
	info := &mtv1alpha1.NodeInfo{
		ObjectMeta: metav1.ObjectMeta{Name: node.Name},
		Spec:       mtv1alpha1.NodeInfoSpec{VMUniqueID: vmID, HomeAZ: homeAZ},
	}
	require.NoError(t, controllerutil.SetOwnerReference(node, info, multitenancy.Scheme))
	return info
}

func TestBuildAndCreateNodeInfo_PreservesHomeAZWithoutBlocking(t *testing.T) {
	for _, tt := range []struct {
		name       string
		vmID       string
		ownerUID   types.UID
		homeAZ     string
		expectedAZ string
	}{
		{name: "new node"},
		{name: "same node and VM", vmID: testVMID, ownerUID: testNodeUID, homeAZ: testHomeAZ, expectedAZ: testHomeAZ},
		{name: "VM ID case insensitive", vmID: "VM-ID", ownerUID: testNodeUID, homeAZ: "AZ10", expectedAZ: "AZ10"},
		{name: "different VM", vmID: "old-vm", ownerUID: testNodeUID, homeAZ: testHomeAZ},
		{name: "reused node name", vmID: testVMID, ownerUID: "old-node", homeAZ: testHomeAZ},
		{name: "missing node owner", vmID: testVMID, homeAZ: testHomeAZ},
		{name: "empty zone", vmID: testVMID, ownerUID: testNodeUID},
		{name: "unknown zone", vmID: testVMID, ownerUID: testNodeUID, homeAZ: unknownHomeAZ},
		{name: "invalid zone", vmID: testVMID, ownerUID: testNodeUID, homeAZ: "AZ100"},
		{name: "malformed zone", vmID: testVMID, ownerUID: testNodeUID, homeAZ: "AZ+1"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				node := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: testNodeName, UID: testNodeUID}}
				builder := fake.NewClientBuilder().WithScheme(multitenancy.Scheme)
				if tt.vmID != "" {
					oldNode := node.DeepCopy()
					oldNode.UID = tt.ownerUID
					info := testNodeInfo(t, oldNode, tt.vmID, tt.homeAZ)
					if tt.ownerUID == "" {
						info.OwnerReferences = nil
					}
					info.Annotations = map[string]string{"keep": "metadata"}
					builder.WithObjects(info)
				}
				cli := builder.Build()
				nma := homeAZGetterFunc(func(ctx context.Context) (nmagent.AzResponse, error) {
					<-ctx.Done()
					return nmagent.AzResponse{}, ctx.Err()
				})

				require.NoError(t, buildAndCreateNodeInfo(ctx, &mockIMDSClient{vmUniqueID: testVMID}, nma, cli, node))
				info := &mtv1alpha1.NodeInfo{}
				require.NoError(t, cli.Get(ctx, client.ObjectKeyFromObject(node), info))
				assert.Equal(t, testVMID, info.Spec.VMUniqueID)
				assert.Equal(t, tt.expectedAZ, info.Spec.HomeAZ)
				assert.True(t, nodeInfoMatchesVM(info, node, testVMID))
				if tt.vmID != "" {
					assert.Equal(t, "metadata", info.Annotations["keep"])
				}
				synctest.Wait()
				cancel()
			})
		})
	}
}

func TestBuildAndCreateNodeInfo_StartupErrors(t *testing.T) {
	for _, operation := range []string{"imds", "get", "create", "patch"} {
		t.Run(operation, func(t *testing.T) {
			ctx := t.Context()
			node := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: testNodeName, UID: testNodeUID}}
			expectedErr := errors.New("startup error")
			imds := &mockIMDSClient{vmUniqueID: testVMID}
			builder := fake.NewClientBuilder().WithScheme(multitenancy.Scheme)
			hooks := interceptor.Funcs{}
			switch operation {
			case "imds":
				imds.err = expectedErr
			case "get":
				hooks.Get = func(context.Context, client.WithWatch, client.ObjectKey, client.Object, ...client.GetOption) error {
					return expectedErr
				}
			case "create":
				hooks.Create = func(context.Context, client.WithWatch, client.Object, ...client.CreateOption) error {
					return expectedErr
				}
			case "patch":
				builder.WithObjects(testNodeInfo(t, node, testVMID, testHomeAZ))
				hooks.Patch = func(context.Context, client.WithWatch, client.Object, client.Patch, ...client.PatchOption) error {
					return expectedErr
				}
			}
			nma := homeAZGetterFunc(func(context.Context) (nmagent.AzResponse, error) {
				t.Error("HomeAZ discovery must not start after a startup error")
				return nmagent.AzResponse{}, nil
			})
			err := buildAndCreateNodeInfo(ctx, imds, nma, builder.WithInterceptorFuncs(hooks).Build(), node)
			require.ErrorIs(t, err, expectedErr)
		})
	}
}

func TestDiscoverNodeHomeAZ_RecoversAndStops(t *testing.T) {
	for _, homeAZ := range []uint{1, 10, 99} {
		t.Run(strconv.FormatUint(uint64(homeAZ), 10), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				node := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: testNodeName, UID: testNodeUID}}
				cli := fake.NewClientBuilder().WithScheme(multitenancy.Scheme).Build()
				attempts := 0
				nma := homeAZGetterFunc(func(context.Context) (nmagent.AzResponse, error) {
					attempts++
					switch attempts {
					case 1:
						return nmagent.AzResponse{HomeAz: 9}, errors.New("transient lookup failure")
					case 2:
						return nmagent.AzResponse{}, nil
					case 3:
						return nmagent.AzResponse{HomeAz: 100}, nil
					default:
						return nmagent.AzResponse{HomeAz: homeAZ}, nil
					}
				})
				require.NoError(t, buildAndCreateNodeInfo(ctx, &mockIMDSClient{vmUniqueID: testVMID}, nma, cli, node))
				synctest.Wait()
				info := &mtv1alpha1.NodeInfo{}
				require.NoError(t, cli.Get(ctx, client.ObjectKeyFromObject(node), info))
				assert.Empty(t, info.Spec.HomeAZ)

				time.Sleep(time.Minute)
				synctest.Wait()
				require.NoError(t, cli.Get(ctx, client.ObjectKeyFromObject(node), info))
				assert.Equal(t, fmt.Sprintf("AZ%02d", homeAZ), info.Spec.HomeAZ)
				assert.Equal(t, 4, attempts)
				time.Sleep(time.Minute)
				assert.Equal(t, 4, attempts, "discovery must stop after persisting a valid zone")
				require.NoError(t, cli.Get(ctx, client.ObjectKeyFromObject(node), info))
				assert.Equal(t, fmt.Sprintf("AZ%02d", homeAZ), info.Spec.HomeAZ)
			})
		})
	}
}

func TestDiscoverNodeHomeAZ_RetriesConflictsWithoutLosingState(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		node := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: testNodeName, UID: testNodeUID}}
		conflicted := false
		cli := fake.NewClientBuilder().WithScheme(multitenancy.Scheme).
			WithObjects(testNodeInfo(t, node, testVMID, "AZ02")).
			WithInterceptorFuncs(interceptor.Funcs{
				Patch: func(ctx context.Context, cli client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
					info := obj.(*mtv1alpha1.NodeInfo)
					if info.Spec.HomeAZ == testHomeAZ && !conflicted {
						conflicted = true
						current := &mtv1alpha1.NodeInfo{}
						require.NoError(t, cli.Get(ctx, client.ObjectKeyFromObject(node), current))
						current.Annotations = map[string]string{"concurrent": "preserved"}
						require.NoError(t, cli.Update(ctx, current))
					}
					return cli.Patch(ctx, obj, patch, opts...)
				},
			}).Build()
		nma := homeAZGetterFunc(func(context.Context) (nmagent.AzResponse, error) {
			return nmagent.AzResponse{HomeAz: 3}, nil
		})
		require.NoError(t, buildAndCreateNodeInfo(ctx, &mockIMDSClient{vmUniqueID: testVMID}, nma, cli, node))
		synctest.Wait()
		info := &mtv1alpha1.NodeInfo{}
		require.NoError(t, cli.Get(ctx, client.ObjectKeyFromObject(node), info))
		assert.Equal(t, "AZ02", info.Spec.HomeAZ)
		time.Sleep(time.Minute)
		synctest.Wait()
		require.NoError(t, cli.Get(ctx, client.ObjectKeyFromObject(node), info))
		assert.Equal(t, testHomeAZ, info.Spec.HomeAZ)
		assert.Equal(t, "preserved", info.Annotations["concurrent"])
	})
}

func TestDiscoverNodeHomeAZ_DoesNotUpdateReplacement(t *testing.T) {
	const (
		deleted       = "deleted"
		nodeUIDChange = "node UID"
	)
	for _, tt := range []struct {
		change  string
		timeout bool
	}{
		{change: deleted},
		{change: "VM"},
		{change: nodeUIDChange},
		{change: deleted, timeout: true},
		{change: "VM", timeout: true},
		{change: nodeUIDChange, timeout: true},
	} {
		t.Run(fmt.Sprintf("%s/timeout=%t", tt.change, tt.timeout), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				node := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: testNodeName, UID: testNodeUID}}
				cli := fake.NewClientBuilder().WithScheme(multitenancy.Scheme).Build()
				release := make(chan struct{})
				nma := homeAZGetterFunc(func(ctx context.Context) (nmagent.AzResponse, error) {
					<-release
					if tt.timeout {
						<-ctx.Done()
						return nmagent.AzResponse{}, ctx.Err()
					}
					return nmagent.AzResponse{HomeAz: 3}, nil
				})
				require.NoError(t, buildAndCreateNodeInfo(ctx, &mockIMDSClient{vmUniqueID: testVMID}, nma, cli, node))
				synctest.Wait()
				info := &mtv1alpha1.NodeInfo{}
				require.NoError(t, cli.Get(ctx, client.ObjectKeyFromObject(node), info))
				switch tt.change {
				case deleted:
					require.NoError(t, cli.Delete(ctx, info))
				case "VM":
					info.Spec.VMUniqueID = "replacement-vm"
					require.NoError(t, cli.Update(ctx, info))
				case nodeUIDChange:
					info.OwnerReferences[0].UID = "replacement-node"
					require.NoError(t, cli.Update(ctx, info))
				}
				close(release)
				if tt.timeout {
					time.Sleep(2 * time.Minute)
				}
				synctest.Wait()
				err := cli.Get(ctx, client.ObjectKeyFromObject(node), info)
				if tt.change == deleted {
					require.True(t, apierrors.IsNotFound(err))
				} else {
					require.NoError(t, err)
					assert.Empty(t, info.Spec.HomeAZ)
				}
			})
		})
	}
}

func TestDiscoverNodeHomeAZ_TimesOutWithoutLosingStoredZone(t *testing.T) {
	for _, tt := range []struct {
		name   string
		exists bool
		homeAZ string
	}{
		{name: "new node"},
		{name: "empty zone", exists: true},
		{name: "unknown zone", exists: true, homeAZ: unknownHomeAZ},
		{name: "valid zone", exists: true, homeAZ: testHomeAZ},
	} {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx := t.Context()
				node := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: testNodeName, UID: testNodeUID}}
				builder := fake.NewClientBuilder().WithScheme(multitenancy.Scheme)
				if tt.exists {
					builder.WithObjects(testNodeInfo(t, node, testVMID, tt.homeAZ))
				}
				cli := builder.Build()
				attempts := 0
				nma := homeAZGetterFunc(func(context.Context) (nmagent.AzResponse, error) {
					attempts++
					return nmagent.AzResponse{}, errors.New("lookup unavailable")
				})
				require.NoError(t, buildAndCreateNodeInfo(ctx, &mockIMDSClient{vmUniqueID: testVMID}, nma, cli, node))
				synctest.Wait()
				time.Sleep(2*time.Minute - time.Nanosecond)
				synctest.Wait()
				info := &mtv1alpha1.NodeInfo{}
				require.NoError(t, cli.Get(ctx, client.ObjectKeyFromObject(node), info))
				if validHomeAZ(tt.homeAZ) {
					assert.Equal(t, tt.homeAZ, info.Spec.HomeAZ)
				} else {
					assert.Empty(t, info.Spec.HomeAZ, "AZ00 must not be written before the discovery deadline")
				}
				time.Sleep(time.Nanosecond)
				synctest.Wait()
				attemptsAtTimeout := attempts
				require.Greater(t, attemptsAtTimeout, 1)
				require.NoError(t, cli.Get(ctx, client.ObjectKeyFromObject(node), info))
				if validHomeAZ(tt.homeAZ) {
					assert.Equal(t, tt.homeAZ, info.Spec.HomeAZ)
				} else {
					assert.Equal(t, unknownHomeAZ, info.Spec.HomeAZ)
				}
				time.Sleep(2 * time.Minute)
				assert.Equal(t, attemptsAtTimeout, attempts, "no requests after the two-minute deadline")
			})
		})
	}
}

func TestDiscoverNodeHomeAZ_TimeoutFallbackRetriesConflicts(t *testing.T) {
	for _, concurrentAZ := range []string{"", testHomeAZ} {
		t.Run(concurrentAZ, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx := t.Context()
				node := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: testNodeName, UID: testNodeUID}}
				conflicted := false
				cli := fake.NewClientBuilder().WithScheme(multitenancy.Scheme).
					WithInterceptorFuncs(interceptor.Funcs{
						Patch: func(ctx context.Context, cli client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
							info := obj.(*mtv1alpha1.NodeInfo)
							if info.Spec.HomeAZ == unknownHomeAZ && !conflicted {
								conflicted = true
								current := &mtv1alpha1.NodeInfo{}
								require.NoError(t, cli.Get(ctx, client.ObjectKeyFromObject(node), current))
								current.Spec.HomeAZ = concurrentAZ
								current.Annotations = map[string]string{"fallback": "retained"}
								require.NoError(t, cli.Update(ctx, current))
							}
							return cli.Patch(ctx, obj, patch, opts...)
						},
					}).Build()
				nma := homeAZGetterFunc(func(context.Context) (nmagent.AzResponse, error) {
					return nmagent.AzResponse{}, errors.New("discovery unavailable")
				})
				require.NoError(t, buildAndCreateNodeInfo(ctx, &mockIMDSClient{vmUniqueID: testVMID}, nma, cli, node))
				synctest.Wait()
				time.Sleep(2 * time.Minute)
				synctest.Wait()
				require.True(t, conflicted)
				time.Sleep(30 * time.Second)
				synctest.Wait()
				info := &mtv1alpha1.NodeInfo{}
				require.NoError(t, cli.Get(ctx, client.ObjectKeyFromObject(node), info))
				expectedAZ := unknownHomeAZ
				if concurrentAZ != "" {
					expectedAZ = concurrentAZ
				}
				assert.Equal(t, expectedAZ, info.Spec.HomeAZ)
				assert.Equal(t, "retained", info.Annotations["fallback"])
			})
		})
	}
}

func TestDiscoverNodeHomeAZ_CancelsInFlightLookup(t *testing.T) {
	for _, shutdown := range []bool{false, true} {
		t.Run(strconv.FormatBool(shutdown), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				node := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: testNodeName, UID: testNodeUID}}
				cli := fake.NewClientBuilder().WithScheme(multitenancy.Scheme).Build()
				canceled := false
				nma := homeAZGetterFunc(func(ctx context.Context) (nmagent.AzResponse, error) {
					<-ctx.Done()
					canceled = true
					return nmagent.AzResponse{HomeAz: 3}, nil
				})
				require.NoError(t, buildAndCreateNodeInfo(ctx, &mockIMDSClient{vmUniqueID: testVMID}, nma, cli, node))
				synctest.Wait()
				if shutdown {
					cancel()
				} else {
					time.Sleep(2 * time.Minute)
				}
				synctest.Wait()
				assert.True(t, canceled)
				info := &mtv1alpha1.NodeInfo{}
				require.NoError(t, cli.Get(t.Context(), client.ObjectKeyFromObject(node), info))
				if shutdown {
					assert.Empty(t, info.Spec.HomeAZ, "shutdown must not trigger the AZ00 fallback")
				} else {
					assert.Equal(t, unknownHomeAZ, info.Spec.HomeAZ, "a late response must not be persisted after cancellation")
				}
			})
		})
	}
}
