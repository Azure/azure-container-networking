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

const (
	ncResponsePrimaryID   = "nc1"
	ncResponseSecondaryID = "nc2"
	ncResponsePodName     = "pod"
	ncResponseNamespace   = "namespace"
	ncResponseGatewayIP   = "10.0.0.1"
)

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

type keyWriteFailStore struct {
	store.KeyValueStore
	failKey string
	err     error
}

func (s keyWriteFailStore) Write(key string, value interface{}) error {
	if key == s.failKey {
		return s.err
	}
	if err := s.KeyValueStore.Write(key, value); err != nil {
		return fmt.Errorf("writing key %q: %w", key, err)
	}
	return nil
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
		writeMainState       bool
		manageEndpointState  bool
		nilEndpointStore     bool
		wantEndpointRestored bool
	}{
		{
			name:                 "endpoint state restored when main state read fails",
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
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mainStore := store.NewMockStore("")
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

			svc.restoreState()

			if tt.wantEndpointRestored {
				require.Len(t, svc.EndpointState, 1)
				assert.Equal(t, "pod1", svc.EndpointState["container1"].PodName)
			} else {
				assert.Empty(t, svc.EndpointState)
			}
		})
	}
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
