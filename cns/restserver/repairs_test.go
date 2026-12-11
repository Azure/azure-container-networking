// Copyright (c) Microsoft Corporation.
// Licensed under the MIT License.

package restserver

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/Azure/azure-container-networking/cns"
	"github.com/Azure/azure-container-networking/cns/state"
	"github.com/Azure/azure-container-networking/cns/types"
	"github.com/Azure/azure-container-networking/common"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestUnifiedRepairsSaveStatePendingReleaseRollbackGetEndpointAndCNIPayloads(t *testing.T) {
	ctx := context.Background()
	service, _, db, _ := newUnifiedAddFixture(t, map[string][]state.IPRecord{
		unifiedTestNCIPv4: {
			{ID: unifiedTestIPID1, IPAddress: adapterTestIPv4, NCID: unifiedTestNCIPv4, NCVersion: 1},
			{ID: "ip-pending-2", IPAddress: "10.0.0.5", NCID: unifiedTestNCIPv4, NCVersion: 1},
		},
	}, nil)
	service.SetOption(common.OptManageEndpointState, true)

	ipPendingState := func() types.IPState {
		st := service.PodIPConfigState["ip-pending-2"]
		return st.GetState()
	}

	// 1. Mark ip-pending-2 as PendingRelease and verify it survives saveState() and ADD/DEL projections!
	require.NoError(t, service.MarkExistingIPsAsPendingRelease([]string{"ip-pending-2"}))
	assert.Equal(t, types.PendingRelease, ipPendingState())

	service.SetNodeOrchestrator(&cns.SetOrchestratorTypeRequest{
		OrchestratorType: cns.KubernetesCRD,
		NodeID:           "node-repaired",
		DncPartitionKey:  "partition-repaired",
	})
	snap := requireUnifiedSnapshot(t, db)
	assert.Equal(t, "node-repaired", snap.Metadata.NodeID)
	assert.Equal(t, "partition-repaired", snap.Metadata.DncPartitionKey)
	assert.Equal(t, types.PendingRelease, ipPendingState())

	// 2. Empty Ifname on ADD defaults to "eth0" and InfraIDPodInfoScheme allows PodKey == InfraContainerID.
	cns.GlobalPodInfoScheme = cns.InfraIDPodInfoScheme
	t.Cleanup(func() { cns.GlobalPodInfoScheme = cns.InterfaceIDPodInfoScheme })
	containerID := "abcdef1234567890"
	addReq := unifiedAddRequest(containerID, "abcdef12-eth0", "", "pod-a", "ns-a")
	resp, err := service.requestIPConfigHandlerHelper(ctx, addReq)
	require.NoError(t, err)
	require.Equal(t, types.Success, resp.Response.ReturnCode)
	require.Len(t, resp.PodIPInfo, 1)
	assert.Equal(t, adapterTestIPv4, resp.PodIPInfo[0].PodIPConfig.IPAddress)
	assert.Equal(t, types.PendingRelease, ipPendingState())

	// 3. GET /network/endpoints/{8-char-prefix} succeeds from projected EndpointState!
	getReq := httptest.NewRequest(http.MethodGet, cns.EndpointPath+containerID[:8], http.NoBody)
	getRec := httptest.NewRecorder()
	service.EndpointHandlerAPI(getRec, getReq)
	require.Equal(t, http.StatusOK, getRec.Code)
	epInfo, err := service.GetEndpointHelper(containerID[:8])
	require.NoError(t, err)
	assert.Equal(t, "pod-a", epInfo.PodName)
	assert.Contains(t, epInfo.IfnameToIPMap, InfraInterfaceName)

	// 4. PATCH with empty ifname migrates "" -> "eth0", and PATCH can attach a BackendNIC with 0 IPs!
	require.NoError(t, service.updateEndpoint(ctx, containerID[:8], map[string]*IPInfo{
		"":     {HostVethName: "azv-eth0"},
		"eth1": {NICType: cns.BackendNIC, MacAddress: "00:11:22:33:44:99"},
	}, service.selectedUnifiedStateAdapter()))
	snap = requireUnifiedSnapshot(t, db)
	assert.Equal(t, "azv-eth0", snap.Endpoints[containerID].IfnameToIPMap[InfraInterfaceName].HostVethName)
	assert.Equal(t, cns.BackendNIC, snap.Endpoints[containerID].IfnameToIPMap["eth1"].NICType)

	// 5. rollbackIPConfigHandlerHelper removes endpoint + assignment WITHOUT leaving a delete tombstone!
	rollbackResp, err := service.rollbackIPConfigHandlerHelper(ctx, addReq)
	require.NoError(t, err)
	assert.Equal(t, types.Success, rollbackResp.Response.ReturnCode)
	snap = requireUnifiedSnapshot(t, db)
	assert.Empty(t, snap.Endpoints)
	assert.Empty(t, snap.Assignments)
	assert.Empty(t, snap.DeleteIntents)

	// Immediate re-ADD succeeds because rollback left no tombstone!
	resp, err = service.requestIPConfigHandlerHelper(ctx, addReq)
	require.NoError(t, err)
	require.Equal(t, types.Success, resp.Response.ReturnCode)

	// 6. fsnotify missed delete (empty PodName/PodNamespace, 1-IP subset) releases cleanly and writes tombstone.
	fsnotifyReq := cns.IPConfigsRequest{
		InfraContainerID:    containerID,
		PodInterfaceID:      "abcdef12-eth0",
		OrchestratorContext: []byte("{}"),
		DesiredIPAddresses:  []string{adapterTestIPv4},
	}
	delResp, err := service.ReleaseIPConfigHandlerHelper(ctx, fsnotifyReq)
	require.NoError(t, err)
	assert.Equal(t, types.Success, delResp.Response.ReturnCode)
	snap = requireUnifiedSnapshot(t, db)
	assert.Empty(t, snap.Endpoints)
	assert.Empty(t, snap.Assignments)
	assert.Contains(t, snap.DeleteIntents, containerID)
	assert.Equal(t, types.PendingRelease, ipPendingState())

	// 7. saveNetworkContainerGoalStates persists new NCs into Bolt!
	newNCID := "33333333-3333-3333-3333-333333333333"
	ncReq := r18NetworkContainer(newNCID).Request
	ncReq.NetworkContainerType = cns.Docker
	ncReq.Version = "1"
	ncReq.SecondaryIPConfigs = map[string]cns.SecondaryIPConfig{
		"44444444-4444-4444-4444-444444444444": {IPAddress: "10.0.0.88", NCVersion: 1},
	}
	code, msg := service.saveNetworkContainerGoalStates([]NetworkContainerGoal{{
		Request:         &ncReq,
		ValidateVersion: true,
	}})
	require.Equal(t, types.Success, code, msg)
	snap = requireUnifiedSnapshot(t, db)
	assert.Contains(t, snap.NetworkContainers, newNCID)
	assert.Contains(t, snap.IPs, "44444444-4444-4444-4444-444444444444")

	// Also verify non-infra NIC with delegated IP on PATCH.
	service.unifiedStateAdapter.now = func() time.Time { return time.Now().Add(20 * time.Minute) }
	resp, err = service.requestIPConfigHandlerHelper(ctx, addReq)
	require.NoError(t, err)
	require.Equal(t, types.Success, resp.Response.ReturnCode)
	require.NoError(t, service.updateEndpoint(ctx, containerID, map[string]*IPInfo{
		"eth2": {
			NICType:    cns.DelegatedVMNIC,
			MacAddress: "00:11:22:33:44:88",
			IPv4:       []net.IPNet{{IP: net.IPv4(169, 254, 1, 2), Mask: net.CIDRMask(24, 32)}},
		},
	}, service.selectedUnifiedStateAdapter()))
	assert.Contains(t, requireUnifiedSnapshot(t, db).Endpoints[containerID].IfnameToIPMap, "eth2")
}
