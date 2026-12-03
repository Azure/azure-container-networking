package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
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

const (
	testHomeAZPlaceholder  = "AZ00"
	testNodeInfoVMUniqueID = "test-vm"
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
}

func (m *mockNMAgentClient) GetHomeAz(_ context.Context) (nmagent.AzResponse, error) {
	return m.homeAzResponse, m.err
}

// mockNodeInfoClient is a mock implementation of the NodeInfoClient interface
type mockNodeInfoClient struct {
	createdNodeInfo *mtv1alpha1.NodeInfo
	err             error
	existingHomeAZ  string
	existing        bool
	getErr          error
	getCalls        int
}

func (m *mockNodeInfoClient) Get(_ context.Context, name string) (*mtv1alpha1.NodeInfo, error) {
	m.getCalls++
	if m.getErr != nil {
		return nil, m.getErr
	}
	if !m.existing && m.existingHomeAZ == "" {
		return nil, errors.Wrap(apierrors.NewNotFound(schema.GroupResource{Resource: "nodeinfo"}, name), "getting nodeinfo")
	}
	return &mtv1alpha1.NodeInfo{
		Spec: mtv1alpha1.NodeInfoSpec{HomeAZ: m.existingHomeAZ},
	}, nil
}

func (m *mockNodeInfoClient) CreateOrUpdate(_ context.Context, nodeInfo *mtv1alpha1.NodeInfo, _ string) error {
	m.createdNodeInfo = nodeInfo
	return m.err
}

func TestBuildNodeInfoSpec_WithHomeAZ(t *testing.T) {
	logger.InitLogger(t.Name(), 0, 0, t.TempDir()) //nolint:staticcheck // Startup uses the legacy logger.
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
			expectedNodeErr: false,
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

func TestBuildAndCreateNodeInfo_PreserveHomeAZ(t *testing.T) {
	logger.InitLogger(t.Name(), 0, 0, t.TempDir()) //nolint:staticcheck // Startup uses the legacy logger.
	lookupErr := errors.New("nmagent unavailable")
	readErr := errors.New("nodeinfo read denied")
	writeErr := errors.New("nodeinfo update rejected")
	tests := []struct {
		name      string
		homeAZ    uint
		lookupErr error
		storedAZ  string
		existing  bool
		readErr   error
		writeErr  error
		wantAZ    string
		wantErr   error
		wantReads int
	}{
		{name: "zero preserves confirmed zone", storedAZ: "AZ01", wantAZ: "AZ01", wantReads: 1},
		{name: "error preserves confirmed zone", lookupErr: lookupErr, storedAZ: "AZ02", wantAZ: "AZ02", wantReads: 1},
		{name: "error ignores populated response", homeAZ: 3, lookupErr: lookupErr, storedAZ: "AZ02", wantAZ: "AZ02", wantReads: 1},
		{name: "zero preserves placeholder", storedAZ: testHomeAZPlaceholder, wantAZ: testHomeAZPlaceholder, wantReads: 1},
		{name: "error preserves placeholder", lookupErr: lookupErr, storedAZ: testHomeAZPlaceholder, wantAZ: testHomeAZPlaceholder, wantReads: 1},
		{name: "zero without stored zone", wantReads: 1},
		{name: "error without stored zone", lookupErr: lookupErr, wantReads: 1},
		{name: "zero with existing empty spec", existing: true, wantReads: 1},
		{name: "error with existing empty spec", existing: true, lookupErr: lookupErr, wantReads: 1},
		{name: "read failure after zero", readErr: readErr, wantErr: readErr, wantReads: 1},
		{name: "read failure after lookup error", lookupErr: lookupErr, readErr: readErr, wantErr: readErr, wantReads: 1},
		{name: "write failure after zero", storedAZ: "AZ01", writeErr: writeErr, wantErr: writeErr, wantReads: 1},
		{name: "write failure after lookup error", lookupErr: lookupErr, storedAZ: "AZ01", writeErr: writeErr, wantErr: writeErr, wantReads: 1},
		{name: "valid zone needs no read", homeAZ: 1, wantAZ: "AZ01"},
		{name: "confirmed zone change still reaches validation", homeAZ: 2, storedAZ: "AZ01", writeErr: writeErr, wantErr: writeErr},
		{name: "placeholder can become confirmed zone", homeAZ: 2, storedAZ: testHomeAZPlaceholder, wantAZ: "AZ02"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			nodeInfoCli := &mockNodeInfoClient{
				existingHomeAZ: tt.storedAZ,
				existing:       tt.existing,
				getErr:         tt.readErr,
				err:            tt.writeErr,
			}
			node := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "test-node", UID: "test-uid"}}
			err := buildAndCreateNodeInfo(t.Context(),
				&mockIMDSClient{vmUniqueID: testNodeInfoVMUniqueID},
				&mockNMAgentClient{homeAzResponse: nmagent.AzResponse{HomeAz: tt.homeAZ}, err: tt.lookupErr},
				nodeInfoCli, node)
			assert.Equal(t, tt.wantReads, nodeInfoCli.getCalls)
			if tt.wantErr != nil {
				require.ErrorIs(t, err, tt.wantErr)
				if tt.readErr != nil {
					assert.Nil(t, nodeInfoCli.createdNodeInfo)
				}
				return
			}
			require.NoError(t, err)
			require.NotNil(t, nodeInfoCli.createdNodeInfo)
			assert.Equal(t, mtv1alpha1.NodeInfoSpec{VMUniqueID: testNodeInfoVMUniqueID, HomeAZ: tt.wantAZ}, nodeInfoCli.createdNodeInfo.Spec)
		})
	}
}

func TestBuildAndCreateNodeInfo_ApplyRetainsHomeAZ(t *testing.T) {
	logger.InitLogger(t.Name(), 0, 0, t.TempDir()) //nolint:staticcheck // Startup uses the legacy logger.
	for _, lookupErr := range []error{nil, errors.New("nmagent unavailable")} {
		name := "zero"
		if lookupErr != nil {
			name = "lookup error"
		}
		t.Run(name, func(t *testing.T) {
			stored := &mtv1alpha1.NodeInfo{
				TypeMeta:   metav1.TypeMeta{APIVersion: mtv1alpha1.GroupVersion.String(), Kind: "NodeInfo"},
				ObjectMeta: metav1.ObjectMeta{Name: "test-node"},
				Spec:       mtv1alpha1.NodeInfoSpec{VMUniqueID: testNodeInfoVMUniqueID, HomeAZ: "AZ01"},
			}
			var applied mtv1alpha1.NodeInfo
			var requests []string
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				requests = append(requests, r.Method)
				w.Header().Set("Content-Type", "application/json")
				switch r.Method {
				case http.MethodGet:
					assert.NoError(t, json.NewEncoder(w).Encode(stored))
				case http.MethodPost:
					w.WriteHeader(http.StatusConflict)
					assert.NoError(t, json.NewEncoder(w).Encode(&metav1.Status{
						TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Status"},
						Status:   metav1.StatusFailure,
						Reason:   metav1.StatusReasonAlreadyExists,
						Code:     http.StatusConflict,
					}))
				case http.MethodPatch:
					assert.Equal(t, "application/apply-patch+yaml", r.Header.Get("Content-Type"))
					assert.Equal(t, "azure-cns", r.URL.Query().Get("fieldManager"))
					assert.Equal(t, "true", r.URL.Query().Get("force"))
					assert.NoError(t, json.NewDecoder(r.Body).Decode(&applied))
					assert.NoError(t, json.NewEncoder(w).Encode(stored))
				default:
					t.Errorf("unexpected request: %s %s", r.Method, r.URL)
					w.WriteHeader(http.StatusMethodNotAllowed)
				}
			}))
			defer server.Close()
			mapper := meta.NewDefaultRESTMapper([]schema.GroupVersion{mtv1alpha1.GroupVersion})
			mapper.Add(mtv1alpha1.GroupVersion.WithKind("NodeInfo"), meta.RESTScopeRoot)
			cli, err := client.New(&rest.Config{Host: server.URL}, client.Options{
				Scheme: multitenancy.Scheme,
				Mapper: mapper,
			})
			require.NoError(t, err)
			node := &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: "test-node", UID: "test-uid"}}
			err = buildAndCreateNodeInfo(t.Context(), &mockIMDSClient{vmUniqueID: testNodeInfoVMUniqueID},
				&mockNMAgentClient{err: lookupErr}, &multitenancy.NodeInfoClient{Cli: cli}, node)
			require.NoError(t, err)
			assert.Equal(t, []string{http.MethodGet, http.MethodPost, http.MethodPatch}, requests)
			assert.Equal(t, stored.Spec, applied.Spec)
		})
	}
}

func TestBuildAndCreateNodeInfo_CanceledLookup(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	nodeInfoCli := &mockNodeInfoClient{existingHomeAZ: "AZ01"}
	err := buildAndCreateNodeInfo(ctx, &mockIMDSClient{vmUniqueID: testNodeInfoVMUniqueID},
		&mockNMAgentClient{err: context.Canceled}, nodeInfoCli, &corev1.Node{})
	require.ErrorIs(t, err, context.Canceled)
	assert.Zero(t, nodeInfoCli.getCalls)
	assert.Nil(t, nodeInfoCli.createdNodeInfo)
}

// TestBuildAndCreateNodeInfo_MultiTenantCRD verifies that buildAndCreateNodeInfo
// correctly creates a NodeInfo CRD in the MultiTenantCRD channel mode scenario.
func TestBuildAndCreateNodeInfo_MultiTenantCRD(t *testing.T) {
	logger.InitLogger(t.Name(), 0, 0, t.TempDir()) //nolint:staticcheck // Startup uses the legacy logger.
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
