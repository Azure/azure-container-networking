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

func TestBuildAndCreateNodeInfo_StartupFallback(t *testing.T) {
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
				start := time.Now()
				writes := 0
				builder.WithInterceptorFuncs(interceptor.Funcs{
					Create: func(ctx context.Context, cli client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
						require.Equal(t, 2*time.Minute, time.Since(start), "do not create an intermediate NodeInfo")
						if err := cli.Create(ctx, obj, opts...); err != nil {
							return fmt.Errorf("creating test NodeInfo: %w", err)
						}
						writes++
						return nil
					},
					Patch: func(ctx context.Context, cli client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
						writes++
						require.Equal(t, 2*time.Minute, time.Since(start), "leave existing NodeInfo unchanged during retries")
						return cli.Patch(ctx, obj, patch, opts...)
					},
				})
				cli := builder.Build()
				attempts := 0
				nma := homeAZGetterFunc(func(context.Context) (nmagent.AzResponse, error) {
					attempts++
					return nmagent.AzResponse{}, assert.AnError
				})
				require.NoError(t, buildAndCreateNodeInfo(t.Context(), &mockIMDSClient{vmUniqueID: testVMID}, nma, &multitenancy.NodeInfoClient{Cli: cli}, node))
				require.Greater(t, attempts, 1)
				require.Equal(t, 1, writes)
				info := &mtv1alpha1.NodeInfo{}
				require.NoError(t, cli.Get(t.Context(), client.ObjectKeyFromObject(node), info))
				expectedAZ := tt.expectedAZ
				if expectedAZ == "" {
					expectedAZ = unknownHomeAZ
				}
				assert.Equal(t, expectedAZ, info.Spec.HomeAZ)
				assert.Equal(t, testVMID, info.Spec.VMUniqueID)
				if tt.vmID == "" {
					assert.True(t, nodeInfoMatchesVM(info, node, testVMID))
				} else {
					assert.Equal(t, "metadata", info.Annotations["keep"])
				}
				attemptsAtReturn := attempts
				time.Sleep(3 * time.Minute)
				assert.Equal(t, attemptsAtReturn, attempts, "no background discovery after startup")
				assert.Equal(t, 1, writes)
			})
		})
	}
}

func TestBuildAndCreateNodeInfo_StartupErrors(t *testing.T) {
	for _, tt := range []struct {
		operation string
		attempts  int
	}{{"imds", 0}, {"get", 0}, {"create", 1}, {"patch", 1}} {
		t.Run(tt.operation, func(t *testing.T) {
			node := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: testNodeName, UID: testNodeUID}}
			expectedErr := assert.AnError
			imds := &mockIMDSClient{vmUniqueID: testVMID}
			builder := fake.NewClientBuilder().WithScheme(multitenancy.Scheme)
			hooks := interceptor.Funcs{}
			switch tt.operation {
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
			attempts := 0
			nma := homeAZGetterFunc(func(context.Context) (nmagent.AzResponse, error) {
				attempts++
				return nmagent.AzResponse{HomeAz: 3}, nil
			})
			err := buildAndCreateNodeInfo(t.Context(), imds, nma, &multitenancy.NodeInfoClient{Cli: builder.WithInterceptorFuncs(hooks).Build()}, node)
			require.ErrorIs(t, err, expectedErr)
			assert.Equal(t, tt.attempts, attempts)
		})
	}
}

func TestBuildAndCreateNodeInfo_RetriesBeforeWritingValidZone(t *testing.T) {
	for _, homeAZ := range []uint{1, 10, 99} {
		for _, exists := range []bool{false, true} {
			t.Run(fmt.Sprintf("%d/existing=%t", homeAZ, exists), func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					node := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: testNodeName, UID: testNodeUID}}
					builder := fake.NewClientBuilder().WithScheme(multitenancy.Scheme)
					if exists {
						builder.WithObjects(testNodeInfo(t, node, testVMID, testHomeAZ))
					}
					cli := builder.Build()
					attempts := 0
					nma := homeAZGetterFunc(func(ctx context.Context) (nmagent.AzResponse, error) {
						info := &mtv1alpha1.NodeInfo{}
						err := cli.Get(ctx, client.ObjectKeyFromObject(node), info)
						if exists {
							require.NoError(t, err)
							assert.Equal(t, testHomeAZ, info.Spec.HomeAZ)
						} else {
							require.True(t, apierrors.IsNotFound(err), "do not create NodeInfo until discovery completes")
						}
						attempts++
						switch attempts {
						case 1:
							return nmagent.AzResponse{HomeAz: 9}, assert.AnError
						case 2:
							return nmagent.AzResponse{}, nil
						case 3:
							return nmagent.AzResponse{HomeAz: 100}, nil
						default:
							return nmagent.AzResponse{HomeAz: homeAZ}, nil
						}
					})
					require.NoError(t, buildAndCreateNodeInfo(t.Context(), &mockIMDSClient{vmUniqueID: testVMID}, nma, &multitenancy.NodeInfoClient{Cli: cli}, node))
					info := &mtv1alpha1.NodeInfo{}
					require.NoError(t, cli.Get(t.Context(), client.ObjectKeyFromObject(node), info))
					assert.Equal(t, fmt.Sprintf("AZ%02d", homeAZ), info.Spec.HomeAZ)
					assert.Equal(t, 4, attempts)
					time.Sleep(3 * time.Minute)
					assert.Equal(t, 4, attempts, "successful startup must not leave discovery running")
				})
			})
		}
	}
}

func TestBuildAndCreateNodeInfo_UsesOriginalCreateOrUpdate(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		node := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: testNodeName, UID: testNodeUID}}
		cli := fake.NewClientBuilder().WithScheme(multitenancy.Scheme).
			WithObjects(testNodeInfo(t, node, testVMID, "AZ02")).
			WithInterceptorFuncs(interceptor.Funcs{
				Create: func(ctx context.Context, cli client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
					assert.Empty(t, obj.GetResourceVersion(), "create-or-update must receive a fresh object, not the previously read resource version")
					return cli.Create(ctx, obj, opts...)
				},
				Patch: func(ctx context.Context, cli client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
					assert.Equal(t, types.ApplyPatchType, patch.Type())
					current := &mtv1alpha1.NodeInfo{}
					require.NoError(t, cli.Get(ctx, client.ObjectKeyFromObject(node), current))
					current.Spec.HomeAZ = "AZ04"
					current.Annotations = map[string]string{"concurrent": "preserved"}
					require.NoError(t, cli.Update(ctx, current))
					return cli.Patch(ctx, obj, patch, opts...)
				},
			}).Build()
		nma := homeAZGetterFunc(func(context.Context) (nmagent.AzResponse, error) {
			return nmagent.AzResponse{HomeAz: 3}, nil
		})
		err := buildAndCreateNodeInfo(t.Context(), &mockIMDSClient{vmUniqueID: testVMID}, nma, &multitenancy.NodeInfoClient{Cli: cli}, node)
		require.NoError(t, err)
		info := &mtv1alpha1.NodeInfo{}
		require.NoError(t, cli.Get(t.Context(), client.ObjectKeyFromObject(node), info))
		assert.Equal(t, testHomeAZ, info.Spec.HomeAZ)
		assert.Equal(t, "preserved", info.Annotations["concurrent"])
	})
}

func TestBuildAndCreateNodeInfo_CancelsInFlightLookup(t *testing.T) {
	for _, shutdown := range []bool{false, true} {
		t.Run(strconv.FormatBool(shutdown), func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				node := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: testNodeName, UID: testNodeUID}}
				cli := fake.NewClientBuilder().WithScheme(multitenancy.Scheme).Build()
				started := make(chan struct{})
				nma := homeAZGetterFunc(func(ctx context.Context) (nmagent.AzResponse, error) {
					close(started)
					<-ctx.Done()
					return nmagent.AzResponse{HomeAz: 3}, nil
				})
				result := make(chan error, 1)
				go func() {
					result <- buildAndCreateNodeInfo(ctx, &mockIMDSClient{vmUniqueID: testVMID}, nma, &multitenancy.NodeInfoClient{Cli: cli}, node)
				}()
				<-started
				info := &mtv1alpha1.NodeInfo{}
				require.True(t, apierrors.IsNotFound(cli.Get(t.Context(), client.ObjectKeyFromObject(node), info)))
				if shutdown {
					cancel()
					require.ErrorIs(t, <-result, context.Canceled)
					require.True(t, apierrors.IsNotFound(cli.Get(t.Context(), client.ObjectKeyFromObject(node), info)))
				} else {
					require.NoError(t, <-result)
					require.NoError(t, cli.Get(t.Context(), client.ObjectKeyFromObject(node), info))
					assert.Equal(t, unknownHomeAZ, info.Spec.HomeAZ, "discard valid-looking responses returned after the deadline")
				}
			})
		})
	}
}

func TestDiscoverNodeHomeAZ_TimeoutPreservesLastError(t *testing.T) {
	for _, tt := range []struct {
		name      string
		response  nmagent.AzResponse
		lookupErr error
		wantErr   error
	}{
		{name: "lookup failure", lookupErr: assert.AnError, wantErr: assert.AnError},
		{name: "invalid zone", response: nmagent.AzResponse{HomeAz: 100}, wantErr: errInvalidHomeAZ},
	} {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				nma := homeAZGetterFunc(func(context.Context) (nmagent.AzResponse, error) {
					return tt.response, tt.lookupErr
				})
				homeAZ, err := discoverNodeHomeAZ(t.Context(), nma)
				assert.Empty(t, homeAZ)
				require.ErrorIs(t, err, context.DeadlineExceeded)
				require.ErrorIs(t, err, tt.wantErr)
				if tt.response.HomeAz != 0 {
					assert.ErrorContains(t, err, "100")
				}
			})
		})
	}
}

func TestShouldDisableHostNCApipaEndpointAPIs(t *testing.T) {
	tests := []struct {
		channelMode string
		want        bool
	}{
		{channelMode: cns.CRD, want: true},
		{channelMode: cns.Direct, want: false},
		{channelMode: cns.Managed, want: false},
		{channelMode: cns.AzureHost, want: false},
		{channelMode: cns.MultiTenantCRD, want: false},
		{channelMode: "", want: false},
	}
	for _, tt := range tests {
		t.Run(tt.channelMode, func(t *testing.T) {
			assert.Equal(t, tt.want, shouldDisableHostNCApipaEndpointAPIs(tt.channelMode))
		})
	}
}
