package restserver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Azure/azure-container-networking/cns"
	"github.com/Azure/azure-container-networking/cns/common"
	"github.com/Azure/azure-container-networking/cns/fakes"
	"github.com/Azure/azure-container-networking/cns/types"
	acn "github.com/Azure/azure-container-networking/common"
	"github.com/Azure/azure-container-networking/nmagent"
	"github.com/Azure/azure-container-networking/store"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const expiredEndpointID = "expired"

const (
	ncResponsePrimaryID   = "nc1"
	ncResponseSecondaryID = "nc2"
	ncResponsePodName     = "pod"
	ncResponseNamespace   = "namespace"
	ncResponseGatewayIP   = "10.0.0.1"
)

// validLocalGatewayIP is a bare IP used across LocalIPConfiguration validation tests.
const validLocalGatewayIP = "169.254.0.1"

func TestGetAllNetworkContainerResponsesNMAgentVersionList(t *testing.T) {
	const ncID = cns.SwiftPrefix + ncResponsePrimaryID
	tests := []struct {
		name              string
		nmaErr            error
		nmaVersion        string
		vfpUpdateComplete bool
		wantResponse      cns.Response
	}{
		{
			name:              "nmagent error returns cached pending container",
			nmaErr:            errors.New("nmagent unavailable"), //nolint:err113 // Injected test failure.
			nmaVersion:        "1",
			vfpUpdateComplete: false,
		},
		{
			name:              "nmagent error returns cached complete container",
			nmaErr:            errors.New("nmagent unavailable"), //nolint:err113 // Injected test failure.
			nmaVersion:        "0",
			vfpUpdateComplete: true,
		},
		{
			name:              "successful version check returns pending status",
			nmaVersion:        "0",
			vfpUpdateComplete: false,
			wantResponse: cns.Response{
				ReturnCode: types.NetworkContainerVfpProgramPending,
				Message:    "NetworkContainer VFP programming is pending",
			},
		},
		{
			name:              "successful version check returns complete container",
			nmaVersion:        "1",
			vfpUpdateComplete: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			podInfo := cns.KubernetesPodInfo{PodName: ncResponsePodName, PodNamespace: ncResponseNamespace}
			orchestratorContext, err := json.Marshal(podInfo)
			require.NoError(t, err)
			ncs := ncList(ncID)
			service := &HTTPRestService{
				state: &httpRestServiceState{
					OrchestratorType: cns.Kubernetes,
					ContainerIDByOrchestratorContext: map[string]*ncList{
						podInfo.PodName + podInfo.PodNamespace: &ncs,
					},
					ContainerStatus: map[string]containerstatus{
						ncID: {
							CreateNetworkContainerRequest: cns.CreateNetworkContainerRequest{
								NetworkContainerid: ncID,
								Version:            "1",
								IPConfiguration: cns.IPConfiguration{
									GatewayIPAddress: ncResponseGatewayIP,
								},
							},
							VfpUpdateComplete: tt.vfpUpdateComplete,
						},
					},
				},
				nma: &fakes.NMAgentClientFake{
					GetNCVersionListF: func(context.Context) (nmagent.NCVersionList, error) {
						return nmagent.NCVersionList{
							Containers: []nmagent.NCVersion{{
								NetworkContainerID: ncResponsePrimaryID,
								Version:            tt.nmaVersion,
							}},
						}, tt.nmaErr
					},
				},
			}

			responses, err := service.getAllNetworkContainerResponses(cns.GetNetworkContainerRequest{
				OrchestratorContext: orchestratorContext,
			}, 0)
			require.ErrorIs(t, err, tt.nmaErr)

			require.Equal(t, []cns.GetNetworkContainerResponse{{
				NetworkContainerID: ncID,
				IPConfiguration: cns.IPConfiguration{
					GatewayIPAddress: ncResponseGatewayIP,
				},
				Response: tt.wantResponse,
			}}, responses)
			assert.Equal(t, tt.vfpUpdateComplete, service.state.ContainerStatus[ncID].VfpUpdateComplete)
		})
	}
}

func TestGetAllNetworkContainerResponsesSharesRefresh(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		service := &HTTPRestService{
			store: store.NewMockStore(""),
			state: &httpRestServiceState{
				OrchestratorType:                 cns.Kubernetes,
				ContainerIDByOrchestratorContext: map[string]*ncList{},
				ContainerStatus:                  map[string]containerstatus{},
			},
		}
		ncIDs := []string{ncResponsePrimaryID, ncResponseSecondaryID}
		requests := make([]cns.GetNetworkContainerRequest, len(ncIDs))
		for i, ncID := range ncIDs {
			pod := cns.KubernetesPodInfo{PodName: ncID, PodNamespace: ncResponseNamespace}
			contextJSON, err := json.Marshal(pod)
			require.NoError(t, err)
			requests[i].OrchestratorContext = contextJSON
			ncs := ncList(ncID)
			service.state.ContainerIDByOrchestratorContext[pod.PodName+pod.PodNamespace] = &ncs
			service.state.ContainerStatus[ncID] = containerstatus{
				CreateNetworkContainerRequest: cns.CreateNetworkContainerRequest{
					NetworkContainerid:  ncID,
					Version:             "1",
					OrchestratorContext: contextJSON,
				},
			}
		}

		calls := 0
		service.nma = &fakes.NMAgentClientFake{
			GetNCVersionListF: func(context.Context) (nmagent.NCVersionList, error) {
				calls++
				if calls <= len(requests) {
					return nmagent.NCVersionList{}, nil
				}
				return nmagent.NCVersionList{Containers: []nmagent.NCVersion{
					{NetworkContainerID: ncIDs[0], Version: "1"},
					{NetworkContainerID: ncIDs[1], Version: "0"},
				}}, nil
			},
		}
		for _, req := range requests {
			responses, err := service.getAllNetworkContainerResponses(req, 0)
			require.NoError(t, err)
			require.Len(t, responses, 1)
			require.Equal(t, types.NetworkContainerVfpProgramPending, responses[0].Response.ReturnCode)
		}
		require.Equal(t, len(requests), calls, "first checks must bypass the cache")
		service.ncVersionListAt = time.Now().Add(-vfpPendingRetryInterval)

		type result struct {
			responses []cns.GetNetworkContainerResponse
			err       error
		}
		results := make([]result, len(requests))
		for i, req := range requests {
			go func() {
				responses, err := service.getAllNetworkContainerResponses(req, vfpPendingRetryInterval)
				results[i] = result{responses: responses, err: err}
			}()
		}
		// The clock stays frozen until both callers finish, so the cache can't expire between them.
		synctest.Wait()

		wantCodes := []types.ResponseCode{types.Success, types.NetworkContainerVfpProgramPending}
		for i, got := range results {
			require.NoError(t, got.err)
			require.Len(t, got.responses, 1)
			response := got.responses[0]
			assert.Equal(t, ncIDs[i], response.NetworkContainerID)
			assert.Equal(t, wantCodes[i], response.Response.ReturnCode)
		}
		assert.Equal(t, len(requests)+1, calls, "pending callers must share one successful refresh")
		assert.True(t, service.state.ContainerStatus[ncIDs[0]].VfpUpdateComplete)
		assert.False(t, service.state.ContainerStatus[ncIDs[1]].VfpUpdateComplete)
	})
}

func TestUpdateNCVFPStatusUntransactedMatchesMaster(t *testing.T) {
	const ncID = cns.SwiftPrefix + ncResponsePrimaryID
	for _, completed := range []bool{false, true} {
		for _, goalVersion := range []string{"0", "1", "bad-goal-version", ""} {
			for _, programmedVersion := range []string{"missing", "0", "1", "2", "bad-programmed-version"} {
				t.Run(fmt.Sprintf("completed=%t/goal=%s/programmed=%s", completed, goalVersion, programmedVersion), func(t *testing.T) {
					service := &HTTPRestService{
						store: store.NewMockStore(""),
						state: &httpRestServiceState{
							ContainerStatus: map[string]containerstatus{
								ncID: {
									CreateNetworkContainerRequest: cns.CreateNetworkContainerRequest{
										NetworkContainerid:  ncID,
										Version:             goalVersion,
										OrchestratorContext: json.RawMessage("{}"),
									},
									VfpUpdateComplete: completed,
								},
							},
						},
					}
					programmedVersions := map[string]string{}
					if programmedVersion != "missing" {
						programmedVersions[ncResponsePrimaryID] = programmedVersion
					}
					service.Lock()
					defer service.Unlock()

					waiting, code, _ := service.isNCWaitingForUpdate(goalVersion, ncID, programmedVersions)
					complete := !waiting
					// Keep master's predicate as the equivalence oracle for the update path.
					shouldUpdate := (code == types.NetworkContainerVfpProgramComplete &&
						complete && completed != complete) ||
						(!complete && completed != complete)
					wantComplete := completed
					if shouldUpdate {
						wantComplete = complete
					}

					if !completed {
						evaluatedCode, evalErr := evaluateNCVFPStatus(ncID, goalVersion, programmedVersions)
						assert.Equal(t, code, evaluatedCode)
						assert.Equal(t, shouldUpdate, evaluatedCode == types.NetworkContainerVfpProgramComplete)
						wantParseError := goalVersion == "bad-goal-version" || goalVersion == "" || programmedVersion == "bad-programmed-version"
						if wantParseError {
							var parseErr *strconv.NumError
							require.ErrorAs(t, evalErr, &parseErr)
						} else {
							require.NoError(t, evalErr)
						}
					}

					service.updateNCVFPStatusUntransacted([]string{ncID}, programmedVersions)

					assert.Equal(t, wantComplete, service.state.ContainerStatus[ncID].VfpUpdateComplete)
					assert.Equal(t, shouldUpdate, !service.state.TimeStamp.IsZero(), "persist only when master would")
					if shouldUpdate {
						var persisted httpRestServiceState
						require.NoError(t, service.store.Read(storeKey, &persisted))
						assert.Equal(t, service.state.ContainerStatus, persisted.ContainerStatus)
					}
				})
			}
		}
	}
}

func TestEvaluateNCVFPStatusNormalizesNCID(t *testing.T) {
	for _, ncID := range []string{"NC-VFP-TEST", "Swift_NC-VFP-TEST"} {
		t.Run(ncID, func(t *testing.T) {
			code, err := evaluateNCVFPStatus(ncID, "1", map[string]string{"nc-vfp-test": "1"})

			require.NoError(t, err)
			assert.Equal(t, types.NetworkContainerVfpProgramComplete, code)
		})
	}
}

func TestUpdateNCVFPStatusUntransactedContinuesAfterSaveFailure(t *testing.T) {
	ncIDs := []string{cns.SwiftPrefix + ncResponsePrimaryID, cns.SwiftPrefix + ncResponseSecondaryID}
	service := &HTTPRestService{
		store: keyWriteFailStore{
			KeyValueStore: store.NewMockStore(""),
			failKey:       storeKey,
			err:           errors.New("state write failed"), //nolint:err113 // Injected test failure.
		},
		state: &httpRestServiceState{
			ContainerStatus: map[string]containerstatus{},
		},
	}
	for _, ncID := range ncIDs {
		service.state.ContainerStatus[ncID] = containerstatus{
			CreateNetworkContainerRequest: cns.CreateNetworkContainerRequest{
				NetworkContainerid: ncID,
				Version:            "1",
			},
		}
	}
	service.Lock()
	defer service.Unlock()

	service.updateNCVFPStatusUntransacted(ncIDs, map[string]string{ncResponsePrimaryID: "1", ncResponseSecondaryID: "1"})

	for _, ncID := range ncIDs {
		assert.True(t, service.state.ContainerStatus[ncID].VfpUpdateComplete, ncID)
	}
}

func TestAreNCsPresent(t *testing.T) {
	present := ncList("present")
	tests := []struct {
		name    string
		service HTTPRestService
		want    bool
	}{
		{
			name: "container status present",
			service: HTTPRestService{
				state: &httpRestServiceState{
					ContainerStatus: map[string]containerstatus{
						"nc1": {},
					},
				},
			},
			want: true,
		},
		{
			name: "containerIDByOrchestorContext present",
			service: HTTPRestService{
				state: &httpRestServiceState{
					ContainerIDByOrchestratorContext: map[string]*ncList{
						"nc1": &present,
					},
				},
			},
			want: true,
		},
		{
			name: "neither containerStatus nor containerIDByOrchestratorContext present",
			service: HTTPRestService{
				state: &httpRestServiceState{},
			},
			want: false,
		},
	}
	for _, tt := range tests { //nolint:govet // this mutex copy is to keep a local reference to this variable in the test func closure, and is ok
		tt := tt //nolint:govet // this mutex copy is to keep a local reference to this variable in the test func closure, and is ok
		t.Run(tt.name, func(t *testing.T) {
			got := tt.service.areNCsPresent()
			assert.Equal(t, got, tt.want)
		})
	}
}

// test to add unique nc to ncList for Add() method
func TestAddNCs(t *testing.T) {
	var ncs ncList

	tests := []struct {
		name string
		want ncList
	}{
		{
			name: "test add NCs",
			want: "swift_1abc,swift_2abc,swift_3abc",
		},
		{
			name: "test add duplicated NCs",
			want: "swift_1abc,swift_2abc,swift_3abc",
		},
	}

	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			ncs.Add("swift_1abc")
			ncs.Add("swift_2abc")
			ncs.Add("swift_3abc")
			// test if added nc will be combined to one string with "," separated
			assert.Equal(t, tt.want, ncs)

			// test if duplicated nc("swift_3abc") cannot be added to ncList
			ncs.Add("swift_3abc")
			assert.Equal(t, tt.want, ncs)
		})
	}
}

// test to check if ncList contains specific NC for Containers() method
func TestContainsNC(t *testing.T) {
	var ncs ncList

	tests := []struct {
		name  string
		want1 bool
		want2 bool
	}{
		{
			name:  "test NC is in ncList",
			want1: true,
			want2: false,
		},
	}

	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			ncs.Add("swift_1abc")
			ncs.Add("swift_2abc")
			assert.Equal(t, tt.want1, ncs.Contains("swift_1abc"))
			assert.Equal(t, tt.want2, ncs.Contains("swift_3abc"))
		})
	}
}

func TestRestoreState(t *testing.T) {
	tests := []struct {
		name                 string
		nilMainStore         bool
		writeMainState       bool
		manageEndpointState  bool
		nilEndpointStore     bool
		wantEndpointRestored bool
		wantErr              error
	}{
		{
			name:                 "endpoint state restored when main state read fails",
			manageEndpointState:  true,
			wantEndpointRestored: true,
		},
		{
			name:                 "endpoint state restored when main store is nil",
			nilMainStore:         true,
			manageEndpointState:  true,
			wantEndpointRestored: true,
		},
		{
			name:                 "endpoint state restored when main state succeeds",
			writeMainState:       true,
			manageEndpointState:  true,
			wantEndpointRestored: true,
		},
		{
			name:                 "skips endpoint state when OptManageEndpointState not set",
			wantEndpointRestored: false,
		},
		{
			name:                "fails when endpoint state management has no store",
			manageEndpointState: true,
			nilEndpointStore:    true,
			wantErr:             ErrStoreEmpty,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var mainStore store.KeyValueStore
			if !tt.nilMainStore {
				mainStore = store.NewMockStore("")
			}
			if tt.writeMainState {
				require.NoError(t, mainStore.Write(storeKey, &httpRestServiceState{}))
			}

			var endpointStore store.KeyValueStore
			if !tt.nilEndpointStore {
				endpointStore = store.NewMockStore("")
				require.NoError(t, endpointStore.Write(EndpointStoreKey, map[string]*EndpointInfo{
					"container1": {PodName: "pod1"},
				}))
			}

			options := map[string]interface{}{}
			if tt.manageEndpointState {
				options[acn.OptManageEndpointState] = true
			}

			svc := HTTPRestService{
				Service: &cns.Service{
					Service: &common.Service{Options: options},
				},
				store:              mainStore,
				state:              &httpRestServiceState{},
				EndpointStateStore: endpointStore,
				EndpointState:      make(map[string]*EndpointInfo),
			}

			err := svc.restoreState()
			if tt.wantErr != nil {
				require.ErrorIs(t, err, tt.wantErr)
				return
			}
			require.NoError(t, err)

			if tt.wantEndpointRestored {
				require.Len(t, svc.EndpointState, 1)
				assert.Equal(t, "pod1", svc.EndpointState["container1"].PodName)
			} else {
				assert.Empty(t, svc.EndpointState)
			}
		})
	}
}

func TestRestoreStatePreservesLocalIPConfiguration(t *testing.T) {
	const (
		invalidGatewayNCID = "11111111-2222-3333-4444-555555555555"
		validNCID          = "66666666-7777-8888-9999-aaaaaaaaaaaa"
	)

	mainStore := store.NewMockStore("")
	require.NoError(t, mainStore.Write(storeKey, &httpRestServiceState{
		ContainerStatus: map[string]containerstatus{
			invalidGatewayNCID: {
				ID: invalidGatewayNCID,
				CreateNetworkContainerRequest: cns.CreateNetworkContainerRequest{
					NetworkContainerid: invalidGatewayNCID,
					LocalIPConfiguration: cns.IPConfiguration{
						GatewayIPAddress: "169.254.0.1; calc.exe",
						IPSubnet:         cns.IPSubnet{IPAddress: "169.254.0.2"},
					},
				},
			},
			validNCID: {
				ID: validNCID,
				CreateNetworkContainerRequest: cns.CreateNetworkContainerRequest{
					NetworkContainerid: validNCID,
					LocalIPConfiguration: cns.IPConfiguration{
						GatewayIPAddress: validLocalGatewayIP,
					},
				},
			},
		},
	}))

	svc := HTTPRestService{
		Service: &cns.Service{
			Service: &common.Service{Options: map[string]interface{}{}},
		},
		store: mainStore,
		state: &httpRestServiceState{},
	}

	require.NoError(t, svc.restoreState())

	// restoreState must not mutate restored goal state, even when it fails address validation: zeroing
	// just the invalid gateway would also destroy the sibling, otherwise-valid subnet IP, and an
	// all-empty LocalIPConfiguration would trivially pass ValidateIPConfigurationAddresses. Rejecting
	// use of the invalid value is enforced at each actual consumer instead (see api.go and
	// networkcontainers_windows.go).
	invalidLocal := svc.state.ContainerStatus[invalidGatewayNCID].CreateNetworkContainerRequest.LocalIPConfiguration
	assert.Equal(t, "169.254.0.1; calc.exe", invalidLocal.GatewayIPAddress,
		"restoreState must preserve the original (invalid) gateway rather than silently clearing it")
	assert.Equal(t, "169.254.0.2", invalidLocal.IPSubnet.IPAddress,
		"restoreState must not destroy a valid sibling field alongside an invalid one")
	assert.Equal(t, validLocalGatewayIP, svc.state.ContainerStatus[validNCID].CreateNetworkContainerRequest.LocalIPConfiguration.GatewayIPAddress,
		"restoreState should leave a valid LocalIPConfiguration untouched")
}

func TestBuildNetworkContainerResponsesRejectsInvalidLocalIPConfiguration(t *testing.T) {
	const (
		invalidNCID = "11111111-2222-3333-4444-555555555555"
		validNCID   = "66666666-7777-8888-9999-aaaaaaaaaaaa"
	)

	containerStatus := map[string]containerstatus{
		invalidNCID: {
			ID: invalidNCID,
			CreateNetworkContainerRequest: cns.CreateNetworkContainerRequest{
				NetworkContainerid: invalidNCID,
				LocalIPConfiguration: cns.IPConfiguration{
					GatewayIPAddress: "169.254.128.7/17",
				},
			},
		},
		validNCID: {
			ID: validNCID,
			CreateNetworkContainerRequest: cns.CreateNetworkContainerRequest{
				NetworkContainerid: validNCID,
				LocalIPConfiguration: cns.IPConfiguration{
					GatewayIPAddress: validLocalGatewayIP,
				},
			},
		},
	}

	responses := buildNetworkContainerResponses([]string{invalidNCID, validNCID}, containerStatus, false)
	require.Len(t, responses, 2)

	// A stored LocalIPConfiguration that fails address validation (e.g. restored from an older CNS
	// build, or planted directly in the state file) must not be surfaced as a successful response:
	// every reader of this response (GetNetworkContainer clients, and standalone IPAM's host-NC APIPA
	// allocation path) would otherwise treat the invalid, unusable value as valid goal state.
	assert.Equal(t, types.InvalidRequest, responses[0].Response.ReturnCode,
		"a response for an NC with an invalid stored LocalIPConfiguration must not report success")
	assert.Equal(t, types.Success, responses[1].Response.ReturnCode,
		"a response for an NC with a valid LocalIPConfiguration should report success")
}

func TestRestoreStateWithoutDncPartitionKey(t *testing.T) {
	const nodeName = "node1"

	mainStore := store.NewMockStore("")
	require.NoError(t, mainStore.Write(storeKey, map[string]string{
		"OrchestratorType": cns.ServiceFabric,
		"NodeID":           nodeName,
	}))
	s := &HTTPRestService{
		Service: &cns.Service{Service: &common.Service{}},
		store:   mainStore,
		state:   &httpRestServiceState{},
	}
	require.NoError(t, s.restoreState())
	assert.Empty(t, s.state.DncPartitionKey)
	assert.Equal(t, cns.ServiceFabric, s.state.OrchestratorType)
	assert.Equal(t, nodeName, s.state.NodeID)
}

func TestRestoreStateFailsClosedWhenEndpointStateCannotBeRead(t *testing.T) {
	mainStore := store.NewMockStore("")
	endpointStore := store.NewMockStore("")
	svc := HTTPRestService{
		Service: &cns.Service{
			Service: &common.Service{Options: map[string]interface{}{acn.OptManageEndpointState: true}},
		},
		store: mainStore,
		state: &httpRestServiceState{},
		EndpointStateStore: keyReadFailStore{
			KeyValueStore: endpointStore,
			failKey:       EndpointStoreKey,
			err:           errForcedEndpointStateRead,
		},
		EndpointState: make(map[string]*EndpointInfo),
	}

	require.ErrorIs(t, svc.restoreState(), errForcedEndpointStateRead)
}

func TestRestoreStateReplaysAndPrunesEndpointDeleteIntents(t *testing.T) {
	mainStore := store.NewMockStore("")
	endpointStore := store.NewMockStore("")
	legacyContainerID := "12345678-1234-1234-1234-123456789abc"
	legacyEndpointID := "12345678-eth0"
	require.NoError(t, endpointStore.Write(EndpointStoreKey, map[string]*EndpointInfo{
		"current":         {PodName: "current-pod"},
		expiredEndpointID: {PodName: "expired-pod"},
		"zero":            {PodName: "zero-pod"},
		legacyEndpointID:  {PodName: "legacy-pod"},
		"untouched":       {PodName: "untouched-pod"},
	}))
	require.NoError(t, endpointStore.Write(EndpointDeleteIntentStoreKey, map[string]EndpointDeleteIntent{
		expiredEndpointID: {CreatedAt: time.Now().Add(-endpointDeleteIntentTTL - time.Minute)},
		"current":         {CreatedAt: time.Now()},
		"zero":            {},
		legacyContainerID: {CreatedAt: time.Now().Add(-endpointDeleteIntentTTL - time.Minute)},
	}))

	svc := HTTPRestService{
		Service: &cns.Service{
			Service: &common.Service{Options: map[string]interface{}{acn.OptManageEndpointState: true}},
		},
		store:                 mainStore,
		state:                 &httpRestServiceState{},
		EndpointStateStore:    endpointStore,
		EndpointState:         make(map[string]*EndpointInfo),
		EndpointDeleteIntents: make(map[string]EndpointDeleteIntent),
	}

	require.NoError(t, svc.restoreState())

	require.NotContains(t, svc.EndpointState, "current")
	require.NotContains(t, svc.EndpointState, expiredEndpointID)
	require.NotContains(t, svc.EndpointState, "zero")
	require.NotContains(t, svc.EndpointState, legacyEndpointID)
	require.Contains(t, svc.EndpointState, "untouched")
	require.Contains(t, svc.EndpointDeleteIntents, "current")
	require.NotContains(t, svc.EndpointDeleteIntents, expiredEndpointID)
	require.NotContains(t, svc.EndpointDeleteIntents, "zero")
	require.NotContains(t, svc.EndpointDeleteIntents, legacyContainerID)

	var storedEndpoints map[string]*EndpointInfo
	require.NoError(t, endpointStore.Read(EndpointStoreKey, &storedEndpoints))
	require.NotContains(t, storedEndpoints, "current")
	require.NotContains(t, storedEndpoints, expiredEndpointID)
	require.NotContains(t, storedEndpoints, "zero")
	require.NotContains(t, storedEndpoints, legacyEndpointID)
	require.Contains(t, storedEndpoints, "untouched")
}

func TestRestoreStateRetainsDeleteIntentWhenEndpointDeletionCannotBePersisted(t *testing.T) {
	mainStore := store.NewMockStore("")
	endpointStore := store.NewMockStore("")
	require.NoError(t, endpointStore.Write(EndpointStoreKey, map[string]*EndpointInfo{
		expiredEndpointID: {PodName: "expired-pod"},
	}))
	require.NoError(t, endpointStore.Write(EndpointDeleteIntentStoreKey, map[string]EndpointDeleteIntent{
		expiredEndpointID: {CreatedAt: time.Now().Add(-endpointDeleteIntentTTL - time.Minute)},
	}))

	svc := HTTPRestService{
		Service: &cns.Service{
			Service: &common.Service{Options: map[string]interface{}{acn.OptManageEndpointState: true}},
		},
		store:                 mainStore,
		state:                 &httpRestServiceState{},
		EndpointStateStore:    endpointWriteFailStore{KeyValueStore: endpointStore, err: errForcedEndpointStateWrite},
		EndpointState:         make(map[string]*EndpointInfo),
		EndpointDeleteIntents: make(map[string]EndpointDeleteIntent),
	}

	require.ErrorIs(t, svc.restoreState(), errForcedEndpointStateWrite)
	require.Contains(t, svc.EndpointState, expiredEndpointID)
	require.Contains(t, svc.EndpointDeleteIntents, expiredEndpointID)

	var storedEndpoints map[string]*EndpointInfo
	require.NoError(t, endpointStore.Read(EndpointStoreKey, &storedEndpoints))
	require.Contains(t, storedEndpoints, expiredEndpointID)
	var storedIntents map[string]EndpointDeleteIntent
	require.NoError(t, endpointStore.Read(EndpointDeleteIntentStoreKey, &storedIntents))
	require.Contains(t, storedIntents, expiredEndpointID)
}

func TestRestoreStateToleratesMissingEndpointDeleteIntents(t *testing.T) {
	mainStore := store.NewMockStore("")
	endpointStore := store.NewMockStore("")
	require.NoError(t, endpointStore.Write(EndpointStoreKey, map[string]*EndpointInfo{
		"container1": {PodName: "pod1"},
	}))

	svc := HTTPRestService{
		Service: &cns.Service{
			Service: &common.Service{Options: map[string]interface{}{acn.OptManageEndpointState: true}},
		},
		store:                 mainStore,
		state:                 &httpRestServiceState{},
		EndpointStateStore:    endpointStore,
		EndpointState:         make(map[string]*EndpointInfo),
		EndpointDeleteIntents: make(map[string]EndpointDeleteIntent),
	}

	require.NoError(t, svc.restoreState())
	require.Contains(t, svc.EndpointState, "container1")
	require.Empty(t, svc.EndpointDeleteIntents)
}

func TestRestoreStateFailsClosedWhenDeleteIntentsCannotBeRead(t *testing.T) {
	mainStore := store.NewMockStore("")
	endpointStore := store.NewMockStore("")
	require.NoError(t, endpointStore.Write(EndpointStoreKey, map[string]*EndpointInfo{}))
	svc := HTTPRestService{
		Service: &cns.Service{
			Service: &common.Service{Options: map[string]interface{}{acn.OptManageEndpointState: true}},
		},
		store: mainStore,
		state: &httpRestServiceState{},
		EndpointStateStore: keyReadFailStore{
			KeyValueStore: endpointStore,
			failKey:       EndpointDeleteIntentStoreKey,
			err:           errForcedDeleteIntentRead,
		},
		EndpointState: make(map[string]*EndpointInfo),
	}

	require.ErrorIs(t, svc.restoreState(), errForcedDeleteIntentRead)
}

var (
	errForcedEndpointStateRead = errors.New("forced endpoint state read failure")
	errForcedDeleteIntentRead  = errors.New("forced endpoint delete intent read failure")
)

type keyReadFailStore struct {
	store.KeyValueStore
	failKey string
	err     error
}

func (s keyReadFailStore) Read(key string, value interface{}) error {
	if key == s.failKey {
		return s.err
	}
	if err := s.KeyValueStore.Read(key, value); err != nil {
		return fmt.Errorf("reading key %q: %w", key, err)
	}
	return nil
}

// test to check if nc can be deleted from ncList for Delete() method
func TestDeleteNCs(t *testing.T) {
	var ncs ncList

	tests := []struct {
		name  string
		want1 ncList
		want2 ncList
		want3 ncList
		want4 ncList
	}{
		{
			name:  "test to delete NC from ncList",
			want1: "swift_1abc,swift_3abc,swift_4abc",
			want2: "swift_3abc,swift_4abc",
			want3: "swift_3abc",
			want4: "",
		},
	}

	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			ncs.Add("swift_1abc")
			ncs.Add("swift_2abc")
			ncs.Add("swift_3abc")
			ncs.Add("swift_4abc")

			// remove "swift_2abc" from ncList
			ncs.Delete("swift_2abc")
			assert.Equal(t, tt.want1, ncs)

			// remove "swift_1abc" from ncList
			ncs.Delete("swift_1abc")
			assert.Equal(t, tt.want2, ncs)

			// remove "swift_4abc" from ncList
			ncs.Delete("swift_4abc")
			assert.Equal(t, tt.want3, ncs)

			// remove "swift_3abc" from ncList and check if ncList become ""
			ncs.Delete("swift_3abc")
			assert.Equal(t, tt.want4, ncs)
		})
	}
}

func TestValidateUniqueSecondaryIPs(t *testing.T) {
	const id1, id2, id3 = "id1", "id2", "id3"
	ip := func(address string) cns.IPConfigurationStatus {
		return cns.IPConfigurationStatus{IPAddress: address}
	}
	secondary := func(address string) cns.SecondaryIPConfig {
		return cns.SecondaryIPConfig{IPAddress: address}
	}
	tests := []struct {
		name     string
		current  map[string]cns.IPConfigurationStatus
		existing map[string]cns.SecondaryIPConfig
		incoming map[string]cns.SecondaryIPConfig
		want     types.ResponseCode
	}{
		{
			name:     "unique IPs",
			current:  map[string]cns.IPConfigurationStatus{id2: ip("10.0.0.2")},
			incoming: map[string]cns.SecondaryIPConfig{id1: secondary("10.0.0.1")},
			want:     types.Success,
		},
		{
			name:     "duplicate IPs in the goal",
			incoming: map[string]cns.SecondaryIPConfig{id1: secondary("10.0.0.1"), id2: secondary("10.0.0.1")},
			want:     types.InconsistentIPConfigState,
		},
		{
			name:     "IP used by another IP ID in the pool",
			current:  map[string]cns.IPConfigurationStatus{id2: ip("10.0.0.1")},
			incoming: map[string]cns.SecondaryIPConfig{id1: secondary("10.0.0.1")},
			want:     types.InconsistentIPConfigState,
		},
		{
			name:     "IP ID changes IP",
			current:  map[string]cns.IPConfigurationStatus{id1: ip("10.0.0.1")},
			existing: map[string]cns.SecondaryIPConfig{id1: secondary("10.0.0.1")},
			incoming: map[string]cns.SecondaryIPConfig{id1: secondary("10.0.0.2")},
			want:     types.InconsistentIPConfigState,
		},
		{
			name:     "unchanged IP ID",
			current:  map[string]cns.IPConfigurationStatus{id1: ip("10.0.0.1")},
			existing: map[string]cns.SecondaryIPConfig{id1: secondary("10.0.0.1")},
			incoming: map[string]cns.SecondaryIPConfig{id1: secondary("10.0.0.1")},
			want:     types.Success,
		},
		{
			name:     "IP reused after the goal deletes its IP ID",
			current:  map[string]cns.IPConfigurationStatus{id1: ip("10.0.0.1")},
			existing: map[string]cns.SecondaryIPConfig{id1: secondary("10.0.0.1")},
			incoming: map[string]cns.SecondaryIPConfig{id2: secondary("10.0.0.1")},
			want:     types.Success,
		},
		{
			name:     "conflict only in the current pool",
			current:  map[string]cns.IPConfigurationStatus{id2: ip("10.0.0.1"), id3: ip("10.0.0.1")},
			incoming: map[string]cns.SecondaryIPConfig{id1: secondary("10.0.0.5")},
			want:     types.Success,
		},
		{
			name:     "unchanged IP ID with a conflict only in the current pool",
			current:  map[string]cns.IPConfigurationStatus{id1: ip("10.0.0.1"), id2: ip("10.0.0.1")},
			existing: map[string]cns.SecondaryIPConfig{id1: secondary("10.0.0.1")},
			incoming: map[string]cns.SecondaryIPConfig{id1: secondary("10.0.0.1")},
			want:     types.Success,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, message := validateUniqueSecondaryIPs(tt.current, tt.existing, tt.incoming)
			assert.Equal(t, tt.want, got, message)
		})
	}
}

func TestSaveNetworkContainerGoalStateSecondaryIPUniqueness(t *testing.T) {
	const nc1, nc2, id1, id2 = "nc1", "nc2", "id1", "id2"
	svc := getTestService(cns.KubernetesCRD)
	req1 := generateNetworkContainerRequest(map[string]cns.SecondaryIPConfig{id1: newSecondaryIPConfig("10.0.0.1", -1)}, nc1, "-1")
	require.Equal(t, types.Success, svc.CreateOrUpdateNetworkContainerInternal(req1))

	req2 := generateNetworkContainerRequest(map[string]cns.SecondaryIPConfig{id2: newSecondaryIPConfig("10.0.0.1", -1)}, nc2, "-1")
	require.Equal(t, types.InconsistentIPConfigState, svc.CreateOrUpdateNetworkContainerInternal(req2))
	assert.NotContains(t, svc.state.ContainerStatus, nc2)
	assert.NotContains(t, svc.PodIPConfigState, id2)

	svc.MustEnsureNoStaleNCs([]string{nc2})
	require.Equal(t, types.Success, svc.CreateOrUpdateNetworkContainerInternal(req2))
	assert.Equal(t, nc2, svc.PodIPConfigState[id2].NCID)
	assert.NotContains(t, svc.PodIPConfigState, id1)
}

func TestCreateOrUpdateNetworkContainersInternalIsAtomic(t *testing.T) {
	const nc1, nc2, id1, id2 = "nc1", "nc2", "id1", "id2"
	svc := getTestService(cns.KubernetesCRD)
	require.Equal(t, types.Success, svc.CreateOrUpdateNetworkContainerInternal(generateNetworkContainerRequest(map[string]cns.SecondaryIPConfig{id1: newSecondaryIPConfig("10.0.0.1", 2)}, nc1, "2")))
	require.Equal(t, types.Success, svc.CreateOrUpdateNetworkContainerInternal(generateNetworkContainerRequest(nil, nc2, "2")))

	// The second NC version decreases, so the first NC update must not remain.
	goals := []NetworkContainerGoal{
		{Request: generateNetworkContainerRequest(map[string]cns.SecondaryIPConfig{id1: newSecondaryIPConfig("10.0.0.1", 2), id2: newSecondaryIPConfig("10.0.0.2", 3)}, nc1, "3"), ValidateVersion: true},
		{Request: generateNetworkContainerRequest(nil, nc2, "1"), ValidateVersion: true},
	}
	require.Equal(t, types.UnsupportedNCVersion, svc.CreateOrUpdateNetworkContainersInternal(goals))
	assert.Equal(t, "2", svc.state.ContainerStatus[nc1].CreateNetworkContainerRequest.Version)
	assert.NotContains(t, svc.PodIPConfigState, id2)

	// A goal without NCs does not persist the state.
	svc.store = store.NewMockStore("")
	timeStamp := svc.state.TimeStamp
	require.Equal(t, types.Success, svc.CreateOrUpdateNetworkContainersInternal(nil))
	assert.Equal(t, timeStamp, svc.state.TimeStamp)
}

func TestCreateOrUpdateNetworkContainersInternalMovesIPBetweenNCs(t *testing.T) {
	const nc1, nc2, id1, id2 = "nc1", "nc2", "id1", "id2"
	svc := getTestService(cns.KubernetesCRD)
	require.Equal(t, types.Success, svc.CreateOrUpdateNetworkContainerInternal(generateNetworkContainerRequest(map[string]cns.SecondaryIPConfig{id1: newSecondaryIPConfig("10.0.0.1", -1)}, nc1, "-1")))
	require.Equal(t, types.Success, svc.CreateOrUpdateNetworkContainerInternal(generateNetworkContainerRequest(nil, nc2, "-1")))

	// NC2 is first in the goal and takes the IP that NC1 releases in the same goal.
	goals := []NetworkContainerGoal{
		{Request: generateNetworkContainerRequest(map[string]cns.SecondaryIPConfig{id2: newSecondaryIPConfig("10.0.0.1", -1)}, nc2, "-1")},
		{Request: generateNetworkContainerRequest(nil, nc1, "-1")},
	}
	require.Equal(t, types.Success, svc.CreateOrUpdateNetworkContainersInternal(goals))
	assert.Equal(t, nc2, svc.PodIPConfigState[id2].NCID)
	assert.NotContains(t, svc.PodIPConfigState, id1)

	// A goal that gives the IP to both NCs is rejected.
	goals = []NetworkContainerGoal{
		{Request: generateNetworkContainerRequest(map[string]cns.SecondaryIPConfig{id1: newSecondaryIPConfig("10.0.0.1", -1)}, nc1, "-1")},
		{Request: generateNetworkContainerRequest(map[string]cns.SecondaryIPConfig{id2: newSecondaryIPConfig("10.0.0.1", -1)}, nc2, "-1")},
	}
	require.Equal(t, types.InconsistentIPConfigState, svc.CreateOrUpdateNetworkContainersInternal(goals))
	assert.NotContains(t, svc.PodIPConfigState, id1)

	// A goal that lists one IP ID in two NCs is rejected, so the IP of the first listing cannot skip validation.
	goals = []NetworkContainerGoal{
		{Request: generateNetworkContainerRequest(map[string]cns.SecondaryIPConfig{id1: newSecondaryIPConfig("10.0.0.1", -1)}, nc1, "-1")},
		{Request: generateNetworkContainerRequest(map[string]cns.SecondaryIPConfig{id2: newSecondaryIPConfig("10.0.0.1", -1), id1: newSecondaryIPConfig("10.0.0.2", -1)}, nc2, "-1")},
	}
	require.Equal(t, types.InconsistentIPConfigState, svc.CreateOrUpdateNetworkContainersInternal(goals))
	assert.NotContains(t, svc.PodIPConfigState, id1)
}
