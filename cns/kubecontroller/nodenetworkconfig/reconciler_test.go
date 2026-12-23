package nodenetworkconfig

import (
	"context"
	"testing"

	"github.com/Azure/azure-container-networking/cns"
	"github.com/Azure/azure-container-networking/cns/logger"
	"github.com/Azure/azure-container-networking/cns/restserver"
	cnstypes "github.com/Azure/azure-container-networking/cns/types"
	"github.com/Azure/azure-container-networking/crd/nodenetworkconfig/api/v1alpha"
	"github.com/pkg/errors"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
)

type cnsClientState struct {
	reqsByNCID map[string]*cns.CreateNetworkContainerRequest
}

type mockCNSClient struct {
	state            cnsClientState
	createOrUpdateNC func(*cns.CreateNetworkContainerRequest) cnstypes.ResponseCode
}

func (m *mockCNSClient) CreateOrUpdateNetworkContainersInternal(goals []restserver.NetworkContainerGoal) cnstypes.ResponseCode {
	for i := range goals {
		m.state.reqsByNCID[goals[i].Request.NetworkContainerid] = goals[i].Request
		if responseCode := m.createOrUpdateNC(goals[i].Request); responseCode != cnstypes.Success {
			return responseCode
		}
	}
	return cnstypes.Success
}

func (m *mockCNSClient) MustEnsureNoStaleNCs(validNCIDs []string) {
	valid := make(map[string]struct{})
	for _, ncID := range validNCIDs {
		valid[ncID] = struct{}{}
	}

	for ncID := range m.state.reqsByNCID {
		if _, ok := valid[ncID]; !ok {
			delete(m.state.reqsByNCID, ncID)
		}
	}
}

type mockNCGetter struct {
	get func(context.Context, types.NamespacedName) (*v1alpha.NodeNetworkConfig, error)
}

func (m *mockNCGetter) Get(ctx context.Context, key types.NamespacedName) (*v1alpha.NodeNetworkConfig, error) {
	return m.get(ctx, key)
}

func TestReconcile(t *testing.T) {
	logger.InitLogger("", 0, 0, "")
	tests := []struct {
		name               string
		in                 reconcile.Request
		ncGetter           mockNCGetter
		cnsClient          mockCNSClient
		nodeIP             string
		want               reconcile.Result
		wantCNSClientState cnsClientState
		wantNNC            *v1alpha.NodeNetworkConfig
		wantErr            bool
	}{
		{
			name: "unknown get err",
			ncGetter: mockNCGetter{
				get: func(context.Context, types.NamespacedName) (*v1alpha.NodeNetworkConfig, error) {
					return nil, errors.New("")
				},
			},
			wantErr: true,
		},
		{
			name: "not found",
			ncGetter: mockNCGetter{
				get: func(context.Context, types.NamespacedName) (*v1alpha.NodeNetworkConfig, error) {
					return nil, apierrors.NewNotFound(schema.GroupResource{}, "")
				},
			},
			wantErr: false,
		},
		{
			name: "no NCs",
			ncGetter: mockNCGetter{
				get: func(context.Context, types.NamespacedName) (*v1alpha.NodeNetworkConfig, error) {
					return &v1alpha.NodeNetworkConfig{}, nil
				},
			},
			wantErr: false,
		},
		{
			name: "invalid NCs",
			ncGetter: mockNCGetter{
				get: func(context.Context, types.NamespacedName) (*v1alpha.NodeNetworkConfig, error) {
					return &v1alpha.NodeNetworkConfig{
						Status: invalidStatusMultiNC,
					}, nil
				},
			},
			wantErr: true,
		},
		{
			name: "err in CreateOrUpdateNC",
			ncGetter: mockNCGetter{
				get: func(context.Context, types.NamespacedName) (*v1alpha.NodeNetworkConfig, error) {
					return &v1alpha.NodeNetworkConfig{
						Status: validSwiftStatus,
					}, nil
				},
			},
			cnsClient: mockCNSClient{
				createOrUpdateNC: func(*cns.CreateNetworkContainerRequest) cnstypes.ResponseCode {
					return cnstypes.UnexpectedError
				},
			},
			wantErr: true,
			wantCNSClientState: cnsClientState{
				reqsByNCID: map[string]*cns.CreateNetworkContainerRequest{validSwiftRequest.NetworkContainerid: validSwiftRequest},
			},
		},
		{
			name: "success",
			ncGetter: mockNCGetter{
				get: func(context.Context, types.NamespacedName) (*v1alpha.NodeNetworkConfig, error) {
					return &v1alpha.NodeNetworkConfig{
						Status: validSwiftStatus,
						Spec: v1alpha.NodeNetworkConfigSpec{
							RequestedIPCount: 1,
						},
					}, nil
				},
			},
			cnsClient: mockCNSClient{
				createOrUpdateNC: func(*cns.CreateNetworkContainerRequest) cnstypes.ResponseCode {
					return cnstypes.Success
				},
			},
			wantErr: false,
			wantCNSClientState: cnsClientState{
				reqsByNCID: map[string]*cns.CreateNetworkContainerRequest{validSwiftRequest.NetworkContainerid: validSwiftRequest},
			},
			wantNNC: &v1alpha.NodeNetworkConfig{
				Status: validSwiftStatus,
				Spec: v1alpha.NodeNetworkConfigSpec{
					RequestedIPCount: 1,
				},
			},
		},
		{
			name: "static NC does not send to nncSink",
			ncGetter: mockNCGetter{
				get: func(context.Context, types.NamespacedName) (*v1alpha.NodeNetworkConfig, error) {
					return &v1alpha.NodeNetworkConfig{
						Status: v1alpha.NodeNetworkConfigStatus{
							NetworkContainers: []v1alpha.NetworkContainer{validOverlayNC},
						},
					}, nil
				},
			},
			cnsClient: mockCNSClient{
				createOrUpdateNC: func(*cns.CreateNetworkContainerRequest) cnstypes.ResponseCode {
					return cnstypes.Success
				},
			},
			wantErr: false,
			wantCNSClientState: cnsClientState{
				reqsByNCID: map[string]*cns.CreateNetworkContainerRequest{validOverlayRequest.NetworkContainerid: validOverlayRequest},
			},
		},
		{
			name: "node IP mismatch",
			ncGetter: mockNCGetter{
				get: func(context.Context, types.NamespacedName) (*v1alpha.NodeNetworkConfig, error) {
					return &v1alpha.NodeNetworkConfig{
						Status: validSwiftStatus,
						Spec: v1alpha.NodeNetworkConfigSpec{
							RequestedIPCount: 1,
						},
					}, nil
				},
			},
			cnsClient: mockCNSClient{
				createOrUpdateNC: func(*cns.CreateNetworkContainerRequest) cnstypes.ResponseCode {
					return cnstypes.Success
				},
			},
			nodeIP:             "192.168.1.5", // nodeIP in above NNC status is 10.1.0.5
			wantErr:            false,
			wantCNSClientState: cnsClientState{}, // state should be empty since we should skip this NC
		},
	}
	for _, tt := range tests {
		tt := tt
		tt.cnsClient.state.reqsByNCID = make(map[string]*cns.CreateNetworkContainerRequest)
		if tt.wantCNSClientState.reqsByNCID == nil {
			tt.wantCNSClientState.reqsByNCID = make(map[string]*cns.CreateNetworkContainerRequest)
		}

		t.Run(tt.name, func(t *testing.T) {
			nncCh := make(chan v1alpha.NodeNetworkConfig, 1)
			r := NewReconciler(&tt.cnsClient, func(*v1alpha.NodeNetworkConfig) error { return nil }, nncCh, tt.nodeIP, false, 0, false)
			r.nnccli = &tt.ncGetter
			got, err := r.Reconcile(context.Background(), tt.in)
			if tt.wantErr {
				require.Error(t, err)
				assert.Empty(t, nncCh)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
			assert.Equal(t, tt.wantCNSClientState, tt.cnsClient.state)
			if tt.wantNNC != nil {
				require.Len(t, nncCh, 1)
				gotNNC := <-nncCh
				assert.Equal(t, *tt.wantNNC, gotNNC)
			} else {
				assert.Empty(t, nncCh)
			}
		})
	}
}

func TestReconcileNNCSinkContextCanceled(t *testing.T) {
	logger.InitLogger("", 0, 0, "") //nolint:staticcheck // legacy reconciler logger

	cnsClient := mockCNSClient{
		state:            cnsClientState{reqsByNCID: make(map[string]*cns.CreateNetworkContainerRequest)},
		createOrUpdateNC: func(*cns.CreateNetworkContainerRequest) cnstypes.ResponseCode { return cnstypes.Success },
	}
	ncGetter := mockNCGetter{get: func(context.Context, types.NamespacedName) (*v1alpha.NodeNetworkConfig, error) {
		return &v1alpha.NodeNetworkConfig{Status: validSwiftStatus}, nil
	}}

	unbufferedCh := make(chan v1alpha.NodeNetworkConfig)
	r := NewReconciler(&cnsClient, nil, unbufferedCh, "", false, 0, false)
	r.nnccli = &ncGetter

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	_, err := r.Reconcile(ctx, reconcile.Request{})
	require.ErrorIs(t, err, context.Canceled)
}

func TestReconcileStaleNCs(t *testing.T) {
	logger.InitLogger("", 0, 0, "")

	cnsClient := mockCNSClient{
		state:            cnsClientState{reqsByNCID: make(map[string]*cns.CreateNetworkContainerRequest)},
		createOrUpdateNC: func(*cns.CreateNetworkContainerRequest) cnstypes.ResponseCode { return cnstypes.Success },
	}

	nodeIP := "10.0.0.10"

	nncv1 := v1alpha.NodeNetworkConfig{
		Status: v1alpha.NodeNetworkConfigStatus{
			NetworkContainers: []v1alpha.NetworkContainer{
				{ID: "nc1", PrimaryIP: "10.1.0.10", SubnetAddressSpace: "10.1.0.0/24", NodeIP: nodeIP},
				{ID: "nc2", PrimaryIP: "10.1.0.11", SubnetAddressSpace: "10.1.0.0/24", NodeIP: nodeIP},
			},
		},
		Spec: v1alpha.NodeNetworkConfigSpec{RequestedIPCount: 10},
	}

	nncv2 := v1alpha.NodeNetworkConfig{
		Status: v1alpha.NodeNetworkConfigStatus{
			NetworkContainers: []v1alpha.NetworkContainer{
				{ID: "nc3", PrimaryIP: "10.1.0.12", SubnetAddressSpace: "10.1.0.0/24", NodeIP: nodeIP},
				{ID: "nc4", PrimaryIP: "10.1.0.13", SubnetAddressSpace: "10.1.0.0/24", NodeIP: nodeIP},
			},
		},
		Spec: v1alpha.NodeNetworkConfigSpec{RequestedIPCount: 10},
	}

	i := 0
	nncIterator := func(context.Context, types.NamespacedName) (*v1alpha.NodeNetworkConfig, error) {
		nncLog := []v1alpha.NodeNetworkConfig{nncv1, nncv2}
		for i < len(nncLog) {
			j := i
			i++
			return &nncLog[j], nil
		}

		return &nncLog[len(nncLog)-1], nil
	}

	nncCh := make(chan v1alpha.NodeNetworkConfig, 2)
	r := NewReconciler(&cnsClient, func(*v1alpha.NodeNetworkConfig) error { return nil }, nncCh, nodeIP, false, 0, false)
	r.nnccli = &mockNCGetter{get: nncIterator}

	_, err := r.Reconcile(context.Background(), reconcile.Request{})
	require.NoError(t, err)
	require.Len(t, nncCh, 1)

	assert.Contains(t, cnsClient.state.reqsByNCID, "nc1")
	assert.Contains(t, cnsClient.state.reqsByNCID, "nc2")

	_, err = r.Reconcile(context.Background(), reconcile.Request{})
	require.NoError(t, err)
	require.Len(t, nncCh, 2)

	assert.NotContains(t, cnsClient.state.reqsByNCID, "nc1")
	assert.NotContains(t, cnsClient.state.reqsByNCID, "nc2")
	assert.Contains(t, cnsClient.state.reqsByNCID, "nc3")
	assert.Contains(t, cnsClient.state.reqsByNCID, "nc4")
}

func TestReconcileInitializerRunsOnceOnSuccess(t *testing.T) {
	logger.InitLogger("", 0, 0, "")

	initializerCalls := 0
	initializer := func(*v1alpha.NodeNetworkConfig) error {
		initializerCalls++
		return nil
	}

	cnsClient := mockCNSClient{
		state:            cnsClientState{reqsByNCID: make(map[string]*cns.CreateNetworkContainerRequest)},
		createOrUpdateNC: func(*cns.CreateNetworkContainerRequest) cnstypes.ResponseCode { return cnstypes.Success },
	}

	ncGetter := mockNCGetter{get: func(context.Context, types.NamespacedName) (*v1alpha.NodeNetworkConfig, error) {
		return &v1alpha.NodeNetworkConfig{Status: validSwiftStatus}, nil
	}}

	r := NewReconciler(&cnsClient, initializer, nil, "", false, 0, false)
	r.nnccli = &ncGetter

	_, err := r.Reconcile(context.Background(), reconcile.Request{})
	require.NoError(t, err)
	_, err = r.Reconcile(context.Background(), reconcile.Request{})
	require.NoError(t, err)

	assert.Equal(t, 1, initializerCalls)
	assert.Nil(t, r.initializer)
}

func TestReconcileInitializerRetriesAfterFailure(t *testing.T) {
	logger.InitLogger("", 0, 0, "")

	initializerCalls := 0
	initializer := func(*v1alpha.NodeNetworkConfig) error {
		initializerCalls++
		if initializerCalls == 1 {
			return errors.New("init failed")
		}
		return nil
	}

	createCalls := 0
	cnsClient := mockCNSClient{
		state: cnsClientState{reqsByNCID: make(map[string]*cns.CreateNetworkContainerRequest)},
		createOrUpdateNC: func(*cns.CreateNetworkContainerRequest) cnstypes.ResponseCode {
			createCalls++
			return cnstypes.Success
		},
	}

	ncGetter := mockNCGetter{get: func(context.Context, types.NamespacedName) (*v1alpha.NodeNetworkConfig, error) {
		return &v1alpha.NodeNetworkConfig{Status: validSwiftStatus}, nil
	}}

	r := NewReconciler(&cnsClient, initializer, nil, "", false, 0, false)
	r.nnccli = &ncGetter

	_, err := r.Reconcile(context.Background(), reconcile.Request{})
	require.Error(t, err)
	assert.NotNil(t, r.initializer)
	assert.Equal(t, 1, initializerCalls)
	assert.Equal(t, 0, createCalls)

	_, err = r.Reconcile(context.Background(), reconcile.Request{})
	require.NoError(t, err)
	assert.Equal(t, 2, initializerCalls)
	assert.Equal(t, 1, createCalls)
	assert.Nil(t, r.initializer)
}

func TestReconcileNotifiesPrefixSink(t *testing.T) {
	logger.InitLogger("", 0, 0, "") //nolint:staticcheck // the reconciler still logs through the global logger

	cnsClient := mockCNSClient{
		state:            cnsClientState{reqsByNCID: make(map[string]*cns.CreateNetworkContainerRequest)},
		createOrUpdateNC: func(*cns.CreateNetworkContainerRequest) cnstypes.ResponseCode { return cnstypes.Success },
	}
	nnc := v1alpha.NodeNetworkConfig{
		Status: v1alpha.NodeNetworkConfigStatus{NetworkContainers: []v1alpha.NetworkContainer{validOverlayNC}},
	}

	nncCh := make(chan v1alpha.NodeNetworkConfig, 1)
	r := NewReconciler(&cnsClient, func(*v1alpha.NodeNetworkConfig) error { return nil }, nncCh, "", false, 0, false)
	r.nnccli = &mockNCGetter{get: func(context.Context, types.NamespacedName) (*v1alpha.NodeNetworkConfig, error) {
		return &nnc, nil
	}}
	var got []string
	r.WithPrefixSink(func(prefixes []string) error { got = prefixes; return nil })

	_, err := r.Reconcile(t.Context(), reconcile.Request{})
	require.NoError(t, err)
	assert.Equal(t, []string{overlayPrimaryIP}, got)
	assert.Empty(t, nncCh)

	started, err := r.Started(t.Context())
	require.NoError(t, err)
	assert.True(t, started)
}
