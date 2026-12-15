package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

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
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/client"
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

// mockNMAgentClient is a mock implementation of the HomeAzGetter interface
type mockNMAgentClient struct {
	homeAzResponse nmagent.AzResponse
	err            error
	calls          int
}

func (m *mockNMAgentClient) GetHomeAz(_ context.Context) (nmagent.AzResponse, error) {
	m.calls++
	return m.homeAzResponse, m.err
}

// mockNodeInfoClient is a mock implementation of the NodeInfoClient interface
type mockNodeInfoClient struct {
	createdNodeInfo *mtv1alpha1.NodeInfo
	err             error
	storedHomeAZ    string
	getErr          error
	getCalls        int
}

func (m *mockNodeInfoClient) Get(_ context.Context, name string) (*mtv1alpha1.NodeInfo, error) {
	m.getCalls++
	if m.getErr != nil {
		return nil, m.getErr
	}
	if m.storedHomeAZ == "" {
		return nil, errors.Wrap(apierrors.NewNotFound(schema.GroupResource{Resource: "nodeinfo"}, name), "get NodeInfo")
	}
	return &mtv1alpha1.NodeInfo{Spec: mtv1alpha1.NodeInfoSpec{HomeAZ: m.storedHomeAZ}}, nil
}

func (m *mockNodeInfoClient) CreateOrUpdate(_ context.Context, nodeInfo *mtv1alpha1.NodeInfo, _ string) error {
	m.createdNodeInfo = nodeInfo
	return m.err
}

func TestBuildNodeInfoSpec_WithHomeAZ(t *testing.T) {
	tests := []struct {
		name            string
		vmUniqueID      string
		vmUniqueIDErr   error
		homeAzResponse  nmagent.AzResponse
		homeAzErr       error
		expectedSpec    mtv1alpha1.NodeInfoSpec
		expectedNodeErr bool
	}{
		{
			name:           "success with HomeAZ zone 1",
			vmUniqueID:     "test-vm-unique-id",
			vmUniqueIDErr:  nil,
			homeAzResponse: nmagent.AzResponse{HomeAz: 1},
			homeAzErr:      nil,
			expectedSpec: mtv1alpha1.NodeInfoSpec{
				VMUniqueID: "test-vm-unique-id",
				HomeAZ:     "AZ01",
			},
			expectedNodeErr: false,
		},
		{
			name:           "success with HomeAZ zone 2",
			vmUniqueID:     "another-vm-id",
			vmUniqueIDErr:  nil,
			homeAzResponse: nmagent.AzResponse{HomeAz: 2},
			homeAzErr:      nil,
			expectedSpec: mtv1alpha1.NodeInfoSpec{
				VMUniqueID: "another-vm-id",
				HomeAZ:     "AZ02",
			},
			expectedNodeErr: false,
		},
		{
			name:           "success with HomeAZ zone 10",
			vmUniqueID:     "vm-id-zone10",
			vmUniqueIDErr:  nil,
			homeAzResponse: nmagent.AzResponse{HomeAz: 10},
			homeAzErr:      nil,
			expectedSpec: mtv1alpha1.NodeInfoSpec{
				VMUniqueID: "vm-id-zone10",
				HomeAZ:     "AZ10",
			},
			expectedNodeErr: false,
		},
		{
			name:           "HomeAZ not available",
			vmUniqueID:     "test-vm-id",
			vmUniqueIDErr:  nil,
			homeAzResponse: nmagent.AzResponse{},
			homeAzErr:      errors.New("nmagent HomeAZ not available"),
			expectedSpec: mtv1alpha1.NodeInfoSpec{
				VMUniqueID: "test-vm-id",
				HomeAZ:     "", // HomeAZ should be empty when not available
			},
			expectedNodeErr: true,
		},
		{
			name:            "IMDS error", // should fail
			vmUniqueID:      "",
			vmUniqueIDErr:   errors.New("imds error"),
			homeAzResponse:  nmagent.AzResponse{HomeAz: 1},
			homeAzErr:       nil,
			expectedSpec:    mtv1alpha1.NodeInfoSpec{},
			expectedNodeErr: true,
		},
		{
			name:           "HomeAZ zone 0", // should be treated as not available
			vmUniqueID:     "test-vm-id",
			vmUniqueIDErr:  nil,
			homeAzResponse: nmagent.AzResponse{HomeAz: 0},
			homeAzErr:      nil,
			expectedSpec: mtv1alpha1.NodeInfoSpec{
				VMUniqueID: "test-vm-id",
				HomeAZ:     "",
			},
			expectedNodeErr: false,
		},
	}

	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			imdsCli := &mockIMDSClient{
				vmUniqueID: test.vmUniqueID,
				err:        test.vmUniqueIDErr,
			}
			nmaCli := &mockNMAgentClient{
				homeAzResponse: test.homeAzResponse,
				err:            test.homeAzErr,
			}
			nodeInfoCli := &mockNodeInfoClient{}
			node := &corev1.Node{
				ObjectMeta: metav1.ObjectMeta{
					Name: "test-node",
					UID:  "test-uid",
				},
			}

			err := buildAndCreateNodeInfo(context.Background(), imdsCli, nmaCli, nodeInfoCli, node)
			if err != nil && !test.expectedNodeErr {
				t.Fatal("unexpected error: err:", err)
			}
			if err == nil && test.expectedNodeErr {
				t.Fatal("expected error but received none")
			}

			if err != nil {
				// we should make no further assertions
				return
			}

			got := nodeInfoCli.createdNodeInfo.Spec
			exp := test.expectedSpec

			if exp.HomeAZ != got.HomeAZ {
				t.Error("received NodeInfo HomeAZ differs from expected: exp:", exp.HomeAZ, "got:", got.HomeAZ)
			}

			if exp.VMUniqueID != got.VMUniqueID {
				t.Error("received NodeInfo VMUniqueID differs from expected: exp:", exp.VMUniqueID, "got:", got.VMUniqueID)
			}
		})
	}
}

func TestBuildAndCreateNodeInfo_StoredHomeAZ(t *testing.T) {
	const (
		confirmedAZ   = "AZ01"
		placeholderAZ = "AZ00"
	)
	tests := []struct {
		name        string
		storedAZ    string
		responseAZ  uint
		lookupErr   error
		readErr     error
		writeErr    error
		wantAZ      string
		wantErr     error
		wantLookups int
	}{
		{name: "zero cannot clear confirmed zone", storedAZ: confirmedAZ, wantAZ: confirmedAZ},
		{name: "different zone cannot replace confirmed zone", storedAZ: confirmedAZ, responseAZ: 2, wantAZ: confirmedAZ},
		{name: "same zone is retained", storedAZ: confirmedAZ, responseAZ: 1, wantAZ: confirmedAZ},
		{name: "lookup failure cannot discard confirmed zone", storedAZ: confirmedAZ, lookupErr: assert.AnError, wantAZ: confirmedAZ},
		{name: "invalid response cannot replace confirmed zone", storedAZ: confirmedAZ, responseAZ: 100, wantAZ: confirmedAZ},
		{name: "highest confirmed zone is retained", storedAZ: "AZ99", responseAZ: 1, wantAZ: "AZ99"},
		{name: "placeholder is retained on zero", storedAZ: placeholderAZ, wantAZ: placeholderAZ, wantLookups: 1},
		{name: "placeholder can become confirmed", storedAZ: placeholderAZ, responseAZ: 2, wantAZ: "AZ02", wantLookups: 1},
		{name: "first registration discovers zone", responseAZ: 2, wantAZ: "AZ02", wantLookups: 1},
		{name: "missing NodeInfo and zero leave zone absent", wantLookups: 1},
		{name: "initial lookup errors remain fatal", lookupErr: assert.AnError, wantErr: assert.AnError, wantLookups: 1},
		{name: "read errors remain fatal", readErr: assert.AnError, wantErr: assert.AnError},
		{name: "write errors remain fatal", storedAZ: confirmedAZ, writeErr: assert.AnError, wantErr: assert.AnError},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			nodeInfoCli := &mockNodeInfoClient{storedHomeAZ: tt.storedAZ, getErr: tt.readErr, err: tt.writeErr}
			nmaCli := &mockNMAgentClient{homeAzResponse: nmagent.AzResponse{HomeAz: tt.responseAZ}, err: tt.lookupErr}
			node := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "test-node", UID: "test-uid"}}
			err := buildAndCreateNodeInfo(t.Context(), &mockIMDSClient{vmUniqueID: "test-vm"}, nmaCli, nodeInfoCli, node)
			if tt.wantErr != nil {
				require.ErrorIs(t, err, tt.wantErr)
				if tt.readErr != nil || tt.lookupErr != nil {
					require.Nil(t, nodeInfoCli.createdNodeInfo)
				}
			} else {
				require.NoError(t, err)
				require.NotNil(t, nodeInfoCli.createdNodeInfo)
				assert.Equal(t, tt.wantAZ, nodeInfoCli.createdNodeInfo.Spec.HomeAZ)
				assert.Equal(t, "test-vm", nodeInfoCli.createdNodeInfo.Spec.VMUniqueID)
			}
			assert.Equal(t, 1, nodeInfoCli.getCalls)
			assert.Equal(t, tt.wantLookups, nmaCli.calls)
		})
	}
}

func TestBuildAndCreateNodeInfo_ApplyPreservesHomeAZ(t *testing.T) {
	const storedAZ = "AZ01"
	gvk := mtv1alpha1.GroupVersion.WithKind("NodeInfo")
	for _, tt := range []struct {
		name       string
		responseAZ uint
		lookupErr  error
	}{
		{name: "zero"},
		{name: "different zone", responseAZ: 2},
		{name: "invalid zone", responseAZ: 100},
		{name: "lookup failure", lookupErr: assert.AnError},
	} {
		t.Run(tt.name, func(t *testing.T) {
			stored := &mtv1alpha1.NodeInfo{
				TypeMeta:   metav1.TypeMeta{APIVersion: gvk.GroupVersion().String(), Kind: gvk.Kind},
				ObjectMeta: metav1.ObjectMeta{Name: "test-node"},
				Spec:       mtv1alpha1.NodeInfoSpec{VMUniqueID: "test-vm", HomeAZ: storedAZ},
			}
			var getCalls, applyCalls atomic.Int32
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				switch r.Method {
				case http.MethodGet:
					getCalls.Add(1)
					assert.NoError(t, json.NewEncoder(w).Encode(stored))
				case http.MethodPost:
					w.WriteHeader(http.StatusConflict)
					assert.NoError(t, json.NewEncoder(w).Encode(apierrors.NewAlreadyExists(
						schema.GroupResource{Group: gvk.Group, Resource: "nodeinfo"}, stored.Name).ErrStatus))
				case http.MethodPatch:
					applyCalls.Add(1)
					assert.Equal(t, "application/apply-patch+yaml", r.Header.Get("Content-Type"))
					assert.Equal(t, "azure-cns", r.URL.Query().Get("fieldManager"))
					assert.Equal(t, "true", r.URL.Query().Get("force"))
					var applied mtv1alpha1.NodeInfo
					if err := json.NewDecoder(r.Body).Decode(&applied); !assert.NoError(t, err) {
						w.WriteHeader(http.StatusBadRequest)
						return
					}
					assert.Equal(t, storedAZ, applied.Spec.HomeAZ, "apply must not omit or replace the stored HomeAZ")
					assert.Equal(t, stored.Spec.VMUniqueID, applied.Spec.VMUniqueID)
					assert.NoError(t, json.NewEncoder(w).Encode(stored))
				default:
					t.Errorf("unexpected request: %s %s", r.Method, r.URL)
					w.WriteHeader(http.StatusMethodNotAllowed)
				}
			}))
			t.Cleanup(server.Close)
			mapper := meta.NewDefaultRESTMapper([]schema.GroupVersion{mtv1alpha1.GroupVersion})
			mapper.Add(gvk, meta.RESTScopeRoot)
			cli, err := client.New(&rest.Config{Host: server.URL}, client.Options{Scheme: multitenancy.Scheme, Mapper: mapper})
			require.NoError(t, err)
			nmaCli := &mockNMAgentClient{homeAzResponse: nmagent.AzResponse{HomeAz: tt.responseAZ}, err: tt.lookupErr}
			node := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: stored.Name, UID: "test-uid"}}
			require.NoError(t, buildAndCreateNodeInfo(t.Context(), &mockIMDSClient{vmUniqueID: stored.Spec.VMUniqueID},
				nmaCli, &multitenancy.NodeInfoClient{Cli: cli}, node))
			assert.Equal(t, int32(1), getCalls.Load())
			assert.Equal(t, int32(1), applyCalls.Load())
			assert.Zero(t, nmaCli.calls)
		})
	}
}

// TestBuildAndCreateNodeInfo_MultiTenantCRD verifies that buildAndCreateNodeInfo
// correctly creates a NodeInfo CRD in the MultiTenantCRD channel mode scenario.
func TestBuildAndCreateNodeInfo_MultiTenantCRD(t *testing.T) {
	tests := []struct {
		name        string
		vmUniqueID  string
		homeAz      uint
		expectedAZ  string
		expectError bool
	}{
		{
			name:        "multi-tenant CRD with valid HomeAZ",
			vmUniqueID:  "mt-vm-unique-id",
			homeAz:      3,
			expectedAZ:  "AZ03",
			expectError: false,
		},
		{
			name:        "multi-tenant CRD with no HomeAZ",
			vmUniqueID:  "mt-vm-no-az",
			homeAz:      0,
			expectedAZ:  "",
			expectError: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			imdsCli := &mockIMDSClient{
				vmUniqueID: tt.vmUniqueID,
			}
			nmaCli := &mockNMAgentClient{
				homeAzResponse: nmagent.AzResponse{HomeAz: tt.homeAz},
			}
			nodeInfoCli := &mockNodeInfoClient{}
			node := &corev1.Node{
				ObjectMeta: metav1.ObjectMeta{
					Name: "mt-test-node",
					UID:  "mt-test-uid",
				},
			}

			err := buildAndCreateNodeInfo(context.Background(), imdsCli, nmaCli, nodeInfoCli, node)
			if tt.expectError {
				assert.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.NotNil(t, nodeInfoCli.createdNodeInfo)
			assert.Equal(t, tt.vmUniqueID, nodeInfoCli.createdNodeInfo.Spec.VMUniqueID)
			assert.Equal(t, tt.expectedAZ, nodeInfoCli.createdNodeInfo.Spec.HomeAZ)
			assert.Equal(t, "mt-test-node", nodeInfoCli.createdNodeInfo.Name)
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
