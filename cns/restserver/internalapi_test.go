// Copyright 2020 Microsoft. All rights reserved.
// MIT License

package restserver

import (
	"context"
	"fmt"
	"math/rand"
	"net"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Azure/azure-container-networking/cns"
	"github.com/Azure/azure-container-networking/cns/common"
	"github.com/Azure/azure-container-networking/cns/configuration"
	"github.com/Azure/azure-container-networking/cns/fakes"
	"github.com/Azure/azure-container-networking/cns/imds"
	"github.com/Azure/azure-container-networking/cns/types"
	rootcommon "github.com/Azure/azure-container-networking/common"
	"github.com/Azure/azure-container-networking/crd/nodenetworkconfig/api/v1alpha"
	nma "github.com/Azure/azure-container-networking/nmagent"
	"github.com/Azure/azure-container-networking/store"
	"github.com/Azure/azure-container-networking/testutils"
	"github.com/google/uuid"
	"github.com/pkg/errors"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"golang.org/x/exp/maps"
)

const (
	primaryIP           = "10.0.0.5"
	SWIFTv2IP           = "192.168.0.1"
	SWIFTv2MAC          = "00:00:00:00:00:00"
	gatewayIP           = "10.0.0.1"
	gatewayIPv6         = "fe80::1"
	subnetPrfixLength   = 24
	dockerContainerType = cns.Docker
	releasePercent      = 50
	requestPercent      = 100
	batchSize           = 10
	initPoolSize        = 10
	ncID                = "6a07155a-32d7-49af-872f-1e70ee366dc0"
	imdsNCID            = "6a07155a-32d7-49af-872f-1e70ee36imds"
)

var dnsservers = []string{"8.8.8.8", "8.8.4.4"}

func TestCreateOrUpdateNetworkContainerInternal(t *testing.T) {
	restartService()

	setEnv(t)
	setOrchestratorTypeInternal(cns.KubernetesCRD)
	// NC version set as -1 which is the same as default host version value.
	validateCreateOrUpdateNCInternal(t, 2, "-1")
}

func TestUpdateNetworkContainerIPv6Configuration(t *testing.T) {
	const secondaryIP, updatedIPv6 = "10.0.0.6", "fd00:1234::5"
	service := getTestService(cns.Kubernetes)
	service.store = store.NewMockStore("")
	req := generateNetworkContainerRequest(map[string]cns.SecondaryIPConfig{
		"secondary": {IPAddress: secondaryIP, NCVersion: 7},
	}, ncID, "7")
	req.OrchestratorContext = []byte(`{"PodName":"pod","PodNamespace":"test"}`)
	req.PrimaryInterfaceIdentifier = "primary-interface"
	req.MultiTenancyInfo = cns.MultiTenancyInfo{EncapType: "Vlan", ID: 42}
	req.Routes = []cns.Route{{IPAddress: "10.1.0.0/16", GatewayIPAddress: gatewayIP}}
	req.IPv6Configuration.DNSServers = []string{"fd00::53"}
	existing := containerstatus{
		ID: ncID, VMVersion: "7", HostVersion: "6", VfpUpdateComplete: true,
		CreateNetworkContainerRequest: *req,
	}
	service.state.ContainerStatus = map[string]containerstatus{ncID: existing, "other-nc": existing}
	require.NoError(t, service.saveState())
	persisted := service.store
	service = getTestService(cns.Kubernetes)
	service.store = persisted
	service.EndpointStateStore = newTestEndpointStore(t)
	require.NoError(t, service.restoreState())
	want := existing

	for _, tt := range []struct {
		name    string
		subnet  cns.IPSubnet
		gateway string
	}{
		{name: "add IPv6 to restored IPv4 NC", subnet: cns.IPSubnet{IPAddress: "fd00:1234::4", PrefixLength: 64}, gateway: gatewayIPv6},
		{name: "change address", subnet: cns.IPSubnet{IPAddress: updatedIPv6, PrefixLength: 64}, gateway: gatewayIPv6},
		{name: "change prefix length", subnet: cns.IPSubnet{IPAddress: updatedIPv6, PrefixLength: 80}, gateway: gatewayIPv6},
		{name: "change gateway", subnet: cns.IPSubnet{IPAddress: updatedIPv6, PrefixLength: 80}, gateway: "fe80::2"},
		{name: "remove IPv6"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			require.NoError(t, service.UpdateNetworkContainerIPv6Configuration(ncID, tt.subnet, tt.gateway))
			want.CreateNetworkContainerRequest.IPv6Configuration.IPSubnet = tt.subnet
			want.CreateNetworkContainerRequest.IPv6Configuration.GatewayIPAddress = tt.gateway
			require.Equal(t, want, service.state.ContainerStatus[ncID])
			require.Equal(t, existing, service.state.ContainerStatus["other-nc"])

			timeStamp := service.state.TimeStamp
			require.NoError(t, service.UpdateNetworkContainerIPv6Configuration(ncID, tt.subnet, tt.gateway))
			require.Equal(t, timeStamp, service.state.TimeStamp, "unchanged configuration must not persist again")

			restored := getTestService(cns.Kubernetes)
			restored.store = service.store
			restored.EndpointStateStore = service.EndpointStateStore
			require.NoError(t, restored.restoreState())
			require.Equal(t, want, restored.state.ContainerStatus[ncID])
			require.Equal(t, existing, restored.state.ContainerStatus["other-nc"])
			service = restored
		})
	}
}

func TestUpdateNetworkContainerIPv6ConfigurationErrors(t *testing.T) {
	service := getTestService(cns.Kubernetes)
	subnet := cns.IPSubnet{IPAddress: "fd00:1234::4", PrefixLength: 64}
	err := service.UpdateNetworkContainerIPv6Configuration(ncID, subnet, gatewayIPv6)
	var cnsErr *CNSRESTError
	require.ErrorAs(t, err, &cnsErr)
	require.Equal(t, types.UnknownContainerID, cnsErr.ResponseCode)
	require.Empty(t, service.state.ContainerStatus)

	existing := containerstatus{ID: ncID, CreateNetworkContainerRequest: *generateNetworkContainerRequest(nil, ncID, "7")}
	service.state.ContainerStatus = map[string]containerstatus{ncID: existing}
	writeErr := os.ErrPermission
	service.store = &testutils.KeyValueStoreMock{WriteError: writeErr}
	require.ErrorIs(t, service.UpdateNetworkContainerIPv6Configuration(ncID, subnet, gatewayIPv6), writeErr)
	require.Equal(t, existing, service.state.ContainerStatus[ncID])

	service.store = store.NewMockStore("")
	require.NoError(t, service.UpdateNetworkContainerIPv6Configuration(ncID, subnet, gatewayIPv6))
	var saved httpRestServiceState
	require.NoError(t, service.store.Read(storeKey, &saved))
	require.Equal(t, subnet, saved.ContainerStatus[ncID].CreateNetworkContainerRequest.IPv6Configuration.IPSubnet)
}

func TestCreateOrUpdateNetworkContainerInternalWithVersionValidation(t *testing.T) {
	const invalidVersion = "invalid"

	tests := []struct {
		name            string
		existingVersion string
		incomingVersion string
		validateVersion bool
		programSNAT     bool
		wantCode        types.ResponseCode
		wantVersion     string
	}{
		{name: "rejects lower version", existingVersion: "10", incomingVersion: "9", validateVersion: true, wantCode: types.UnsupportedNCVersion, wantVersion: "10"},
		{name: "preserves SNAT rejection", existingVersion: "2", incomingVersion: "1", validateVersion: true, programSNAT: true, wantCode: types.UnsupportedNCVersion, wantVersion: "2"},
		{name: "accepts equal version", existingVersion: "2", incomingVersion: "2", validateVersion: true, wantCode: types.Success, wantVersion: "2"},
		{name: "accepts unchanged empty version", validateVersion: true, wantCode: types.Success},
		{name: "accepts higher version", existingVersion: "9", incomingVersion: "10", validateVersion: true, wantCode: types.Success, wantVersion: "10"},
		{name: "allows lower version without validation", existingVersion: "2", incomingVersion: "1", wantCode: types.Success, wantVersion: "1"},
		{name: "replaces invalid existing version", existingVersion: invalidVersion, incomingVersion: "1", validateVersion: true, wantCode: types.Success, wantVersion: "1"},
		{name: "rejects invalid incoming version", existingVersion: "2", incomingVersion: invalidVersion, validateVersion: true, wantCode: types.UnsupportedNCVersion, wantVersion: "2"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			restartService()
			setEnv(t)
			setOrchestratorTypeInternal(cns.KubernetesCRD)

			existing := generateNetworkContainerRequest(map[string]cns.SecondaryIPConfig{}, ncID, tt.existingVersion)
			require.Equal(t, types.Success, svc.CreateOrUpdateNetworkContainerInternal(existing))

			incoming := generateNetworkContainerRequest(map[string]cns.SecondaryIPConfig{}, ncID, tt.incomingVersion)
			svc.Options[rootcommon.OptProgramSNATIPTables] = tt.programSNAT
			got := svc.CreateOrUpdateNetworkContainerInternalWithVersionValidation(incoming, tt.validateVersion)

			assert.Equal(t, tt.wantCode, got)
			assert.Equal(t, tt.wantVersion, svc.state.ContainerStatus[ncID].CreateNetworkContainerRequest.Version)
		})
	}
}

func TestReconcileIPAMStateForSwiftVersionValidation(t *testing.T) {
	tests := []struct {
		name           string
		assignmentMode v1alpha.AssignmentMode
		wantCode       types.ResponseCode
		wantVersion    string
	}{
		{name: "rejects dynamic version regression", assignmentMode: v1alpha.Dynamic, wantCode: types.UnsupportedNCVersion, wantVersion: "2"},
		{name: "skips static version validation", assignmentMode: v1alpha.Static, wantCode: types.Success, wantVersion: "1"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			restartService()
			setEnv(t)
			setOrchestratorTypeInternal(cns.KubernetesCRD)

			existing := generateNetworkContainerRequest(map[string]cns.SecondaryIPConfig{}, ncID, "2")
			require.Equal(t, types.Success, svc.CreateOrUpdateNetworkContainerInternal(existing))
			incoming := generateNetworkContainerRequest(map[string]cns.SecondaryIPConfig{}, ncID, "1")
			nnc := &v1alpha.NodeNetworkConfig{
				Status: v1alpha.NodeNetworkConfigStatus{
					NetworkContainers: []v1alpha.NetworkContainer{{ID: ncID, AssignmentMode: tt.assignmentMode}},
				},
			}

			got := svc.ReconcileIPAMStateForSwift([]*cns.CreateNetworkContainerRequest{incoming}, map[string]cns.PodInfo{}, nnc)

			assert.Equal(t, tt.wantCode, got)
			assert.Equal(t, tt.wantVersion, svc.state.ContainerStatus[ncID].CreateNetworkContainerRequest.Version)
		})
	}
}

// TestReconcileNCStatePrimaryIPChangeShouldFail tests that reconciling NC state with
// a NC whose IP has changed should fail
func TestReconcileNCStatePrimaryIPChangeShouldFail(t *testing.T) {
	restartService()
	setEnv(t)
	setOrchestratorTypeInternal(cns.KubernetesCRD)
	svc.state.ContainerStatus = make(map[string]containerstatus)

	testCases := []struct {
		reqIPAddress         string
		reqPrefixLength      uint8
		existingIPAddress    string
		existingPrefixLength uint8
	}{
		{"10.240.1.0", 16, "10.240.0.0", 16},
		{"10.240.0.0", 64, "2001:db8::", 64},
		{"2001:db8::", 64, "10.240.0.0", 16},
		{"10.0.1.0", 24, "10.0.2.0", 22},
		{"10.0.1.0", 23, "10.0.1.0", 21},
	}

	// Run test cases
	for _, tc := range testCases {
		// start with a NC in state
		ncID := "555ac5c9-89f2-4b5d-b8d0-616894d6d150"
		svc.state.ContainerStatus[ncID] = containerstatus{
			ID:          ncID,
			VMVersion:   "0",
			HostVersion: "0",
			CreateNetworkContainerRequest: cns.CreateNetworkContainerRequest{
				NetworkContainerid: ncID,
				IPConfiguration: cns.IPConfiguration{
					IPSubnet: cns.IPSubnet{
						IPAddress:    tc.existingIPAddress,
						PrefixLength: tc.existingPrefixLength,
					},
				},
			},
		}

		ncReqs := []*cns.CreateNetworkContainerRequest{
			{
				NetworkContainerid: ncID,
				IPConfiguration: cns.IPConfiguration{
					IPSubnet: cns.IPSubnet{
						IPAddress:    tc.reqIPAddress,
						PrefixLength: tc.reqPrefixLength,
					},
				},
			},
		}

		// now try to reconcile the state where the NC primary IP has changed
		resp := svc.ReconcileIPAMStateForSwift(ncReqs, map[string]cns.PodInfo{}, &v1alpha.NodeNetworkConfig{})

		assert.Equal(t, types.PrimaryCANotSame, resp)
	}

}

// TestReconcileNCStatePrimaryIPChangeShouldNotFail tests that reconciling NC state with
// a NC whose IP has changed should not fail if new IP is superset of old IP
func TestReconcileNCStatePrimaryIPChangeShouldNotFail(t *testing.T) {
	restartService()
	setEnv(t)
	setOrchestratorTypeInternal(cns.KubernetesCRD)
	svc.state.ContainerStatus = make(map[string]containerstatus)

	testCases := []struct {
		reqIPAddress         string
		reqPrefixLength      uint8
		existingIPAddress    string
		existingPrefixLength uint8
	}{
		{"10.240.0.0", 20, "10.240.0.0", 24},

		{"10.0.1.0", 22, "10.0.2.0", 24},
		{"10.0.1.0", 18, "10.0.1.0", 20},
		{"10.0.1.0", 15, "10.0.0.0", 19},
		{"10.0.1.0", 18, "10.0.1.0", 18},
	}

	// Run test cases
	for _, tc := range testCases {
		// start with a NC in state
		ncID := "555ac5c9-89f2-4b5d-b8d0-616894d6d150"
		svc.state.ContainerStatus[ncID] = containerstatus{
			ID:          ncID,
			VMVersion:   "0",
			HostVersion: "0",
			CreateNetworkContainerRequest: cns.CreateNetworkContainerRequest{
				NetworkContainerid: ncID,
				IPConfiguration: cns.IPConfiguration{
					IPSubnet: cns.IPSubnet{
						IPAddress:    tc.existingIPAddress,
						PrefixLength: tc.existingPrefixLength,
					},
				},
			},
		}

		ncReqs := []*cns.CreateNetworkContainerRequest{
			{
				NetworkContainerid: ncID,
				IPConfiguration: cns.IPConfiguration{
					IPSubnet: cns.IPSubnet{
						IPAddress:    tc.reqIPAddress,
						PrefixLength: tc.reqPrefixLength,
					},
				},
				NetworkContainerType: cns.Kubernetes,
			},
		}

		// now try to reconcile the state where the NC primary IP has changed
		resp := svc.ReconcileIPAMStateForSwift(ncReqs, map[string]cns.PodInfo{}, &v1alpha.NodeNetworkConfig{})

		assert.Equal(t, types.Success, resp)
	}
}

// TestReconcileNCStateGatewayChange tests that NC state gets updated when reconciled
// if the NC's gateway IP has changed
func TestReconcileNCStateGatewayChange(t *testing.T) {
	restartService()
	setEnv(t)
	setOrchestratorTypeInternal(cns.KubernetesCRD)
	svc.state.ContainerStatus = make(map[string]containerstatus)

	// start with a NC in state
	ncID := "555ac5c9-89f2-4b5d-b8d0-616894d6d151"
	oldGW := "10.0.0.0"
	newGW := "10.0.1.0"
	ncPrimaryIP := cns.IPSubnet{
		IPAddress:    "10.0.1.1",
		PrefixLength: 24,
	}
	svc.state.ContainerStatus[ncID] = containerstatus{
		ID:          ncID,
		VMVersion:   "0",
		HostVersion: "0",
		CreateNetworkContainerRequest: cns.CreateNetworkContainerRequest{
			NetworkContainerid:   ncID,
			NetworkContainerType: cns.Kubernetes,
			IPConfiguration: cns.IPConfiguration{
				IPSubnet:         ncPrimaryIP,
				GatewayIPAddress: oldGW,
			},
		},
	}

	ncReqs := []*cns.CreateNetworkContainerRequest{
		{
			NetworkContainerid:   ncID,
			NetworkContainerType: cns.Kubernetes,
			IPConfiguration: cns.IPConfiguration{
				IPSubnet:         ncPrimaryIP,
				GatewayIPAddress: newGW, // note this IP has changed
			},
		},
	}

	// now try to reconcile the state where the NC gateway has changed
	resp := svc.ReconcileIPAMStateForSwift(ncReqs, map[string]cns.PodInfo{}, &v1alpha.NodeNetworkConfig{})

	assert.Equal(t, types.Success, resp)
	// assert the new state reflects the gateway update
	assert.Equal(t, newGW, svc.state.ContainerStatus[ncID].CreateNetworkContainerRequest.IPConfiguration.GatewayIPAddress)
}

func TestCreateOrUpdateNCWithLargerVersionComparedToNMAgent(t *testing.T) {
	restartService()

	setEnv(t)
	setOrchestratorTypeInternal(cns.KubernetesCRD)
	// NC version set as 1 which is larger than NC version get from mock nmagent.
	validateCreateNCInternal(t, 2, "1")
}

func TestCreateAndUpdateNCWithSecondaryIPNCVersion(t *testing.T) {
	restartService()
	setEnv(t)
	setOrchestratorTypeInternal(cns.KubernetesCRD)
	// NC version set as 0 which is the default initial value.
	ncVersion := 0
	secondaryIPConfigs := make(map[string]cns.SecondaryIPConfig)

	// Build secondaryIPConfig, it will have one item as {IPAddress:"10.0.0.16", NCVersion: 0}
	ipAddress := "10.0.0.16"
	secIPConfig := newSecondaryIPConfig(ipAddress, ncVersion)
	ipId := uuid.New()
	secondaryIPConfigs[ipId.String()] = secIPConfig
	req := createNCReqInternal(t, secondaryIPConfigs, ncID, strconv.Itoa(ncVersion))
	containerStatus := svc.state.ContainerStatus[req.NetworkContainerid]
	// Validate secondary IPs' NC version has been updated by NC request
	receivedSecondaryIPConfigs := containerStatus.CreateNetworkContainerRequest.SecondaryIPConfigs
	if len(receivedSecondaryIPConfigs) != 1 {
		t.Fatalf("receivedSecondaryIPConfigs lenth must be 1, but recieved %d", len(receivedSecondaryIPConfigs))
	}
	for _, secIPConfig := range receivedSecondaryIPConfigs {
		if secIPConfig.IPAddress != "10.0.0.16" || secIPConfig.NCVersion != 0 {
			t.Fatalf("nc request version is %d, secondary ip %s nc version is %d, expected nc version is 0",
				ncVersion, secIPConfig.IPAddress, secIPConfig.NCVersion)
		}
	}

	// now Validate Update, simulate the CRD status where have 2 IP addresses as "10.0.0.16" and "10.0.0.17" with NC version 1
	// The secondaryIPConfigs build from CRD will be {[IPAddress:"10.0.0.16", NCVersion: 1,]; [IPAddress:"10.0.0.17", NCVersion: 1,]}
	// However, when CNS saveNetworkContainerGoalState, since "10.0.0.16" already with NC version 0, it will set it back to 0.
	ncVersion++
	secIPConfig = newSecondaryIPConfig(ipAddress, ncVersion)
	// "10.0.0.16" will be update to NC version 1 in CRD, reuse the same uuid with it.
	secondaryIPConfigs[ipId.String()] = secIPConfig

	// Add {IPAddress:"10.0.0.17", NCVersion: 1} in secondaryIPConfig
	ipAddress = "10.0.0.17"
	secIPConfig = newSecondaryIPConfig(ipAddress, ncVersion)
	ipId = uuid.New()
	secondaryIPConfigs[ipId.String()] = secIPConfig
	req = createNCReqInternal(t, secondaryIPConfigs, ncID, strconv.Itoa(ncVersion))
	// Validate secondary IPs' NC version has been updated by NC request
	containerStatus = svc.state.ContainerStatus[req.NetworkContainerid]
	receivedSecondaryIPConfigs = containerStatus.CreateNetworkContainerRequest.SecondaryIPConfigs
	if len(receivedSecondaryIPConfigs) != 2 {
		t.Fatalf("receivedSecondaryIPConfigs must be 2, but received %d", len(receivedSecondaryIPConfigs))
	}
	for _, secIPConfig := range receivedSecondaryIPConfigs {
		switch secIPConfig.IPAddress {
		case "10.0.0.16":
			// Though "10.0.0.16" IP exists in NC version 1, secodanry IP still keep its original NC version 0
			if secIPConfig.NCVersion != 0 {
				t.Fatalf("nc request version is %d, secondary ip %s nc version is %d, expected nc version is 0",
					ncVersion, secIPConfig.IPAddress, secIPConfig.NCVersion)
			}
		case "10.0.0.17":
			if secIPConfig.NCVersion != 1 {
				t.Fatalf("nc request version is %d, secondary ip %s nc version is %d, expected nc version is 1",
					ncVersion, secIPConfig.IPAddress, secIPConfig.NCVersion)
			}
		default:
			t.Fatalf("nc request version is %d, secondary ip %s nc version is %d should not exist in receivedSecondaryIPConfigs map",
				ncVersion, secIPConfig.IPAddress, secIPConfig.NCVersion)
		}
	}
}

func TestSyncHostNCVersion(t *testing.T) {
	for _, tt := range []struct {
		name      string
		sync      func(*HTTPRestService, context.Context)
		wantState types.IPState
	}{
		{"version only", (*HTTPRestService).SyncHostNCVersionOnly, types.PendingProgramming},
		{"version and IPs", (*HTTPRestService).SyncHostNCVersionAndIPs, types.Available},
		{"multi-tenant compatibility", func(s *HTTPRestService, ctx context.Context) {
			s.SyncHostNCVersion(ctx, cns.MultiTenantCRD)
		}, types.PendingProgramming},
	} {
		t.Run(tt.name, func(t *testing.T) {
			req := createNCReqeustForSyncHostNCVersion(t)
			containerStatus := svc.state.ContainerStatus[req.NetworkContainerid]
			if containerStatus.HostVersion != "-1" {
				t.Errorf("Unexpected containerStatus.HostVersion %s, expected host version should be -1 in string", containerStatus.HostVersion)
			}
			if containerStatus.CreateNetworkContainerRequest.Version != "0" {
				t.Errorf("Unexpected nc version in containerStatus as %s, expected VM version should be 0 in string", containerStatus.CreateNetworkContainerRequest.Version)
			}

			mnma := &fakes.NMAgentClientFake{
				GetNCVersionListF: func(_ context.Context) (nma.NCVersionList, error) {
					return nma.NCVersionList{
						Containers: []nma.NCVersion{
							{
								NetworkContainerID: req.NetworkContainerid,
								Version:            "0",
							},
						},
					}, nil
				},
			}
			cleanup := setMockNMAgent(svc, mnma)
			defer cleanup()

			// Add the IMDS NC to the CNS state
			svc.state.ContainerStatus[imdsNCID] = containerstatus{
				ID:          imdsNCID,
				VMVersion:   "0",
				HostVersion: "-1",
				CreateNetworkContainerRequest: cns.CreateNetworkContainerRequest{
					NetworkContainerid: imdsNCID,
					Version:            "1",
				},
			}

			// Setup IMDS mock with version support
			cleanupIMDS := setupIMDSMockAPIsWithCustomIDs(svc, []string{imdsNCID, "nc2"})
			defer cleanupIMDS()

			tt.sync(svc, t.Context())
			require.NotEmpty(t, req.SecondaryIPConfigs)
			for id := range req.SecondaryIPConfigs {
				ip := svc.PodIPConfigState[id]
				assert.Equal(t, tt.wantState, ip.GetState())
			}
			containerStatus = svc.state.ContainerStatus[req.NetworkContainerid]
			if containerStatus.HostVersion != "0" {
				t.Errorf("Unexpected containerStatus.HostVersion %s, expected host version should be 0 in string", containerStatus.HostVersion)
			}
			if containerStatus.CreateNetworkContainerRequest.Version != "0" {
				t.Errorf("Unexpected nc version in containerStatus as %s, expected VM version should be 0 in string", containerStatus.CreateNetworkContainerRequest.Version)
			}

			// Validate the second NC from IMDS - it should now use the default version since IMDS doesn't returns version
			imdsContainerStatus := svc.state.ContainerStatus[imdsNCID]
			if imdsContainerStatus.HostVersion != "1" { // Changed from "0" to "1" since we use default version for IMDS NCs
				t.Errorf("Unexpected imdsContainerStatus.HostVersion %s, expected host version should be 1 in string", imdsContainerStatus.HostVersion)
			}
			if imdsContainerStatus.CreateNetworkContainerRequest.Version != "1" {
				t.Errorf("Unexpected version %s, expected VM version should remain 1 in string", imdsContainerStatus.CreateNetworkContainerRequest.Version)
			}
		})
	}
}

func TestPendingIPsGotUpdatedWhenSyncHostNCVersion(t *testing.T) {
	req := createNCReqeustForSyncHostNCVersion(t)
	containerStatus := svc.state.ContainerStatus[req.NetworkContainerid]

	receivedSecondaryIPConfigs := containerStatus.CreateNetworkContainerRequest.SecondaryIPConfigs
	if len(receivedSecondaryIPConfigs) != 1 {
		t.Errorf("Unexpected receivedSecondaryIPConfigs length %d, expeted length is 1", len(receivedSecondaryIPConfigs))
	}
	for i := range receivedSecondaryIPConfigs {
		podIPConfigState := svc.PodIPConfigState[i]
		if podIPConfigState.GetState() != types.PendingProgramming {
			t.Errorf("Unexpected State %s, expected State is %s, IP address is %s", podIPConfigState.GetState(), types.PendingProgramming, podIPConfigState.IPAddress)
		}
	}

	mnma := &fakes.NMAgentClientFake{
		GetNCVersionListF: func(_ context.Context) (nma.NCVersionList, error) {
			return nma.NCVersionList{
				Containers: []nma.NCVersion{
					{
						NetworkContainerID: req.NetworkContainerid,
						Version:            "0",
					},
				},
			}, nil
		},
	}
	cleanup := setMockNMAgent(svc, mnma)
	defer cleanup()

	svc.SyncHostNCVersion(context.Background(), cns.CRD)
	containerStatus = svc.state.ContainerStatus[req.NetworkContainerid]

	receivedSecondaryIPConfigs = containerStatus.CreateNetworkContainerRequest.SecondaryIPConfigs
	if len(receivedSecondaryIPConfigs) != 1 {
		t.Errorf("Unexpected receivedSecondaryIPConfigs length %d, expeted length is 1", len(receivedSecondaryIPConfigs))
	}
	for i := range receivedSecondaryIPConfigs {
		podIPConfigState := svc.PodIPConfigState[i]
		if podIPConfigState.GetState() != types.Available {
			t.Errorf("Unexpected State %s, expeted State is %s, IP address is %s", podIPConfigState.GetState(), types.Available, podIPConfigState.IPAddress)
		}
	}
}

func TestSyncHostNCVersionErrorMissingNC(t *testing.T) {
	req := createNCReqeustForSyncHostNCVersion(t)

	svc.Lock()
	ncStatus := svc.state.ContainerStatus[req.NetworkContainerid]
	ncStatus.CreateNetworkContainerRequest.Version = "2"
	ncStatus.HostVersion = "0"
	svc.state.ContainerStatus[req.NetworkContainerid] = ncStatus
	svc.Unlock()

	// Setup IMDS mock with different interface IDs (not matching the outdated NC)
	cleanupIMDS := setupIMDSMockAPIsWithCustomIDs(svc, []string{"different-nc-id-1", "different-nc-id-2"})
	defer cleanupIMDS()

	// NMAgent returns empty
	mnma := &fakes.NMAgentClientFake{
		GetNCVersionListF: func(_ context.Context) (nma.NCVersionList, error) {
			return nma.NCVersionList{
				Containers: []nma.NCVersion{},
			}, nil
		},
	}
	cleanup := setMockNMAgent(svc, mnma)
	defer cleanup()

	_, err := svc.syncHostNCVersion(context.Background(), svc.MarkIpsAsAvailableUntransacted)
	if err == nil {
		t.Errorf("Expected error when NC is missing from both NMAgent and IMDS, but got nil")
	}

	// Check that the error message contains the expected text
	expectedErrorText := "unable to update some NCs"
	if !strings.Contains(err.Error(), expectedErrorText) {
		t.Errorf("Expected error to contain '%s', but got: %v", expectedErrorText, err)
	}

	// Verify that the NC HostVersion was not updated, should still be 0
	containerStatus := svc.state.ContainerStatus[req.NetworkContainerid]
	if containerStatus.HostVersion != "0" {
		t.Errorf("Expected HostVersion to remain 0, but got %s", containerStatus.HostVersion)
	}
}

func TestSyncHostNCVersionLocalVersionHigher(t *testing.T) {
	// Test scenario where local NC version is higher than consolidated NC version from IMDS
	// This should trigger the "NC version from consolidated sources is decreasing" error
	req := createNCReqeustForSyncHostNCVersion(t)

	svc.Lock()
	ncStatus := svc.state.ContainerStatus[req.NetworkContainerid]
	ncStatus.CreateNetworkContainerRequest.Version = "1" // DNC version is 1
	ncStatus.HostVersion = "3"                           // But local host version is 3
	svc.state.ContainerStatus[req.NetworkContainerid] = ncStatus
	svc.Unlock()

	// Create IMDS mock that returns lower version(1) than local host version(3)
	// Setup IMDS mock with version support
	cleanupIMDS := setupIMDSMockAPIsWithCustomIDs(svc, []string{imdsNCID, "nc2"})
	defer cleanupIMDS()

	mnma := &fakes.NMAgentClientFake{
		GetNCVersionListF: func(_ context.Context) (nma.NCVersionList, error) {
			return nma.NCVersionList{
				Containers: []nma.NCVersion{},
			}, nil
		},
	}
	cleanup := setMockNMAgent(svc, mnma)
	defer cleanup()

	_, err := svc.syncHostNCVersion(context.Background(), svc.MarkIpsAsAvailableUntransacted)
	if err != nil {
		t.Errorf("Expected sync to succeed, but got error: %v", err)
	}

	// Verify that the NC HostVersion was NOT updated (should remain "3")
	containerStatus := svc.state.ContainerStatus[req.NetworkContainerid]
	if containerStatus.HostVersion != "3" {
		t.Errorf("Expected HostVersion to remain 3 (unchanged due to decreasing version), got %s", containerStatus.HostVersion)
	}

	t.Logf("Successfully handled decreasing version scenario: local=%s, consolidated=%s",
		containerStatus.HostVersion, "2")
}

func TestSyncHostNCVersionLocalHigherThanDNC(t *testing.T) {
	// Test scenario where localNCVersion > dncNCVersion
	// This should trigger an error log: "NC version from NMAgent is larger than DNC"
	req := createNCReqeustForSyncHostNCVersion(t)

	// Set up the NC state where HostVersion (localNCVersion) > DNC NC Version
	svc.Lock()
	ncStatus := svc.state.ContainerStatus[req.NetworkContainerid]
	ncStatus.CreateNetworkContainerRequest.Version = "1"
	ncStatus.HostVersion = "3"
	svc.state.ContainerStatus[req.NetworkContainerid] = ncStatus
	svc.Unlock()

	cleanupIMDS := setupIMDSMockAPIsWithCustomIDs(svc, []string{imdsNCID, "nc2"})
	defer cleanupIMDS()

	mnma := &fakes.NMAgentClientFake{
		GetNCVersionListF: func(_ context.Context) (nma.NCVersionList, error) {
			return nma.NCVersionList{
				Containers: []nma.NCVersion{}, // Empty
			}, nil
		},
	}
	cleanup := setMockNMAgent(svc, mnma)
	defer cleanup()

	// This should detect that localNCVersion (3) > dncNCVersion (1) and log error
	// but since there are no outdated NCs, it should return successfully
	_, err := svc.syncHostNCVersion(context.Background(), svc.MarkIpsAsAvailableUntransacted)
	if err != nil {
		t.Errorf("Expected no error when localNCVersion > dncNCVersion (no outdated NCs), but got: %v", err)
	}

	containerStatus := svc.state.ContainerStatus[req.NetworkContainerid]
	if containerStatus.HostVersion != "3" {
		t.Errorf("Expected HostVersion to remain 3 (unchanged), got %s", containerStatus.HostVersion)
	}

	// Verify that the DNC version remains unchanged, should still be 1
	if containerStatus.CreateNetworkContainerRequest.Version != "1" {
		t.Errorf("Expected DNC version to remain 1 (unchanged), got %s", containerStatus.CreateNetworkContainerRequest.Version)
	}

	t.Logf("Successfully handled localNCVersion > dncNCVersion scenario: local=%s, dnc=%s",
		containerStatus.HostVersion, containerStatus.CreateNetworkContainerRequest.Version)
}

func TestSyncHostNCVersionIMDSAPIVersionNotSupported(t *testing.T) {
	req := createNCReqeustForSyncHostNCVersion(t)

	// Make the NMA NC up-to-date so it doesn't interfere with the test
	svc.Lock()
	nmaNCStatus := svc.state.ContainerStatus[req.NetworkContainerid]
	nmaNCStatus.HostVersion = "0" // Same as Version "0", so not outdated
	svc.state.ContainerStatus[req.NetworkContainerid] = nmaNCStatus
	svc.Unlock()

	// NMAgent mock - not important for this test, just needs to not interfere
	mnma := &fakes.NMAgentClientFake{
		GetNCVersionListF: func(_ context.Context) (nma.NCVersionList, error) {
			return nma.NCVersionList{Containers: []nma.NCVersion{}}, nil
		},
	}
	cleanup := setMockNMAgent(svc, mnma)
	defer cleanup()

	// Add IMDS NC that is outdated - this is the focus of the test
	svc.state.ContainerStatus[imdsNCID] = containerstatus{
		ID:          imdsNCID,
		VMVersion:   "0",
		HostVersion: "-1", // Outdated
		CreateNetworkContainerRequest: cns.CreateNetworkContainerRequest{
			NetworkContainerid: imdsNCID,
			Version:            "1", // Higher than HostVersion
		},
	}

	// Setup IMDS mock that returns API versions WITHOUT the expected version "2025-07-24"
	mockIMDS := &struct {
		networkInterfaces func(_ context.Context) ([]imds.NetworkInterface, error)
		imdsVersions      func(_ context.Context) (*imds.APIVersionsResponse, error)
	}{
		networkInterfaces: func(_ context.Context) ([]imds.NetworkInterface, error) {
			return []imds.NetworkInterface{
				{InterfaceCompartmentID: imdsNCID},
			}, nil
		},
		imdsVersions: func(_ context.Context) (*imds.APIVersionsResponse, error) {
			return &imds.APIVersionsResponse{
				APIVersions: []string{"2017-03-01", "2021-01-01"}, // Missing "2025-07-24"
			}, nil
		},
	}
	originalIMDS := svc.imdsClient
	svc.imdsClient = &mockIMDSAdapter{mockIMDS}
	defer func() { svc.imdsClient = originalIMDS }()

	// Test should fail because of outdated IMDS NC that can't be updated
	_, err := svc.syncHostNCVersion(t.Context(), func(string, int) {
		t.Error("unexpected update for an unprogrammed NC")
	})
	if err == nil {
		t.Errorf("Expected error when there are outdated IMDS NCs but API version is not supported, but got nil")
	}

	// Verify the error is about being unable to update NCs
	expectedErrorText := "unable to update some NCs"
	if !strings.Contains(err.Error(), expectedErrorText) {
		t.Errorf("Expected error to contain '%s', but got: %v", expectedErrorText, err)
	}

	// Only verify IMDS NC state - this is the focus of the test
	imdsContainerStatus := svc.state.ContainerStatus[imdsNCID]
	if imdsContainerStatus.HostVersion != "-1" {
		t.Errorf("Expected IMDS NC HostVersion to remain -1, got %s", imdsContainerStatus.HostVersion)
	}
}

func createNCReqeustForSyncHostNCVersion(t *testing.T) cns.CreateNetworkContainerRequest {
	restartService()
	setEnv(t)
	setOrchestratorTypeInternal(cns.KubernetesCRD)

	// NC version set as 0 which is the default initial value.
	ncVersion := 0
	secondaryIPConfigs := make(map[string]cns.SecondaryIPConfig)

	// Build secondaryIPConfig, it will have one item as {IPAddress:"10.0.0.16", NCVersion: 0}
	ipAddress := "10.0.0.16"
	secIPConfig := newSecondaryIPConfig(ipAddress, ncVersion)
	ipID := uuid.New()
	secondaryIPConfigs[ipID.String()] = secIPConfig
	req := createNCReqInternal(t, secondaryIPConfigs, ncID, strconv.Itoa(ncVersion))
	return req
}

func TestReconcileNCWithEmptyState(t *testing.T) {
	restartService()
	setEnv(t)
	setOrchestratorTypeInternal(cns.KubernetesCRD)

	expectedNcCount := len(svc.state.ContainerStatus)
	expectedAssignedPods := make(map[string]cns.PodInfo)
	returnCode := svc.ReconcileIPAMStateForSwift(nil, expectedAssignedPods, &v1alpha.NodeNetworkConfig{
		Status: v1alpha.NodeNetworkConfigStatus{
			Scaler: v1alpha.Scaler{
				BatchSize:               batchSize,
				ReleaseThresholdPercent: releasePercent,
				RequestThresholdPercent: requestPercent,
			},
		},
		Spec: v1alpha.NodeNetworkConfigSpec{
			RequestedIPCount: initPoolSize,
		},
	})
	if returnCode != types.Success {
		t.Errorf("Unexpected failure on reconcile with no state %d", returnCode)
	}

	validateNCStateAfterReconcile(t, nil, expectedNcCount, expectedAssignedPods, nil)
}

// TestReconcileNCWithEmptyStateAndPendingRelease tests the case where there is
// no state (node reboot) and there are pending release IPs in the NNC that
// may have been deallocated and should not be made available for assignment
// to pods.
func TestReconcileNCWithEmptyStateAndPendingRelease(t *testing.T) {
	restartService()
	setEnv(t)
	setOrchestratorTypeInternal(cns.KubernetesCRD)

	expectedAssignedPods := make(map[string]cns.PodInfo)

	secondaryIPConfigs := make(map[string]cns.SecondaryIPConfig)
	for i := 6; i < 22; i++ {
		ipaddress := "10.0.0." + strconv.Itoa(i)
		secIPConfig := newSecondaryIPConfig(ipaddress, -1)
		ipID := uuid.New()
		secondaryIPConfigs[ipID.String()] = secIPConfig
	}
	pending := func() []string {
		numPending := rand.Intn(len(secondaryIPConfigs)) + 1 //nolint:gosec // weak rand is sufficient in test
		pendingIPs := []string{}
		for k := range secondaryIPConfigs {
			if numPending == 0 {
				break
			}
			pendingIPs = append(pendingIPs, k)
			numPending--
		}
		return pendingIPs
	}()
	req := generateNetworkContainerRequest(secondaryIPConfigs, "reconcileNc1", "-1")
	returnCode := svc.ReconcileIPAMStateForSwift([]*cns.CreateNetworkContainerRequest{req}, expectedAssignedPods, &v1alpha.NodeNetworkConfig{
		Spec: v1alpha.NodeNetworkConfigSpec{
			IPsNotInUse: pending,
		},
	})
	if returnCode != types.Success {
		t.Errorf("Unexpected failure on reconcile with no state %d", returnCode)
	}
	validateNetworkRequest(t, *req)
	// confirm that the correct number of IPs are now PendingRelease
	assert.EqualValues(t, len(pending), len(svc.GetPendingReleaseIPConfigs()))
}

func TestReconcileNCWithExistingStateAndPendingRelease(t *testing.T) {
	restartService()
	setEnv(t)
	setOrchestratorTypeInternal(cns.KubernetesCRD)

	secondaryIPConfigs := make(map[string]cns.SecondaryIPConfig)
	for i := 6; i < 22; i++ {
		ipaddress := "10.0.0." + strconv.Itoa(i)
		secIPConfig := newSecondaryIPConfig(ipaddress, -1)
		ipID := uuid.New()
		secondaryIPConfigs[ipID.String()] = secIPConfig
	}
	expectedAssignedPods := map[string]cns.PodInfo{
		"10.0.0.6": cns.NewPodInfo("some-guid-1", "58a0b427-eth0", "reconcilePod1", "PodNS1"),
		"10.0.0.7": cns.NewPodInfo("some-guid-2", "45b9b555-eth0", "reconcilePod2", "PodNS1"),
	}
	pendingIPIDs := func() map[string]cns.PodInfo {
		numPending := rand.Intn(len(secondaryIPConfigs)) + 1 //nolint:gosec // weak rand is sufficient in test
		pendingIPs := map[string]cns.PodInfo{}
		for k := range secondaryIPConfigs {
			if numPending == 0 {
				break
			}
			if _, ok := expectedAssignedPods[secondaryIPConfigs[k].IPAddress]; ok {
				continue
			}
			pendingIPs[k] = nil
			numPending--
		}
		return pendingIPs
	}()
	req := generateNetworkContainerRequest(secondaryIPConfigs, "reconcileNc1", "-1")

	expectedNcCount := len(svc.state.ContainerStatus)
	returnCode := svc.ReconcileIPAMStateForSwift([]*cns.CreateNetworkContainerRequest{req}, expectedAssignedPods, &v1alpha.NodeNetworkConfig{
		Spec: v1alpha.NodeNetworkConfigSpec{
			IPsNotInUse: maps.Keys(pendingIPIDs),
		},
	})
	if returnCode != types.Success {
		t.Errorf("Unexpected failure on reconcile with no state %d", returnCode)
	}
	validateNetworkRequest(t, *req)
	// confirm that the correct number of IPs are now PendingRelease
	assert.EqualValues(t, len(pendingIPIDs), len(svc.GetPendingReleaseIPConfigs()))
	validateNCStateAfterReconcile(t, req, expectedNcCount+1, expectedAssignedPods, pendingIPIDs)
}

func TestReconcileNCWithExistingState(t *testing.T) {
	restartService()
	setEnv(t)
	setOrchestratorTypeInternal(cns.KubernetesCRD)

	secondaryIPConfigs := make(map[string]cns.SecondaryIPConfig)

	startingIndex := 6
	for i := 0; i < 4; i++ {
		ipaddress := "10.0.0." + strconv.Itoa(startingIndex)
		secIpConfig := newSecondaryIPConfig(ipaddress, -1)
		ipId := uuid.New()
		secondaryIPConfigs[ipId.String()] = secIpConfig
		startingIndex++
	}
	req := generateNetworkContainerRequest(secondaryIPConfigs, "reconcileNc1", "-1")

	expectedAssignedPods := map[string]cns.PodInfo{
		"10.0.0.6": cns.NewPodInfo("some-guid-1", "abc-eth0", "reconcilePod1", "PodNS1"),
		"10.0.0.7": cns.NewPodInfo("some-guid-2", "def-eth0", "reconcilePod2", "PodNS1"),
	}

	expectedNcCount := len(svc.state.ContainerStatus)
	returnCode := svc.ReconcileIPAMStateForSwift([]*cns.CreateNetworkContainerRequest{req}, expectedAssignedPods, &v1alpha.NodeNetworkConfig{
		Status: v1alpha.NodeNetworkConfigStatus{
			Scaler: v1alpha.Scaler{
				BatchSize:               batchSize,
				ReleaseThresholdPercent: releasePercent,
				RequestThresholdPercent: requestPercent,
			},
		},
		Spec: v1alpha.NodeNetworkConfigSpec{
			RequestedIPCount: initPoolSize,
		},
	})
	if returnCode != types.Success {
		t.Errorf("Unexpected failure on reconcile with no state %d", returnCode)
	}

	validateNCStateAfterReconcile(t, req, expectedNcCount+1, expectedAssignedPods, nil)
}

func TestReconcileCNSIPAMWithDualStackPods(t *testing.T) {
	restartService()
	setEnv(t)
	setOrchestratorTypeInternal(cns.KubernetesCRD)

	secIPv4Configs := make(map[string]cns.SecondaryIPConfig)
	secIPv6Configs := make(map[string]cns.SecondaryIPConfig)

	offset := 6
	for i := 0; i < 4; i++ {
		ipv4 := fmt.Sprintf("10.0.0.%d", offset)
		secIPv4Configs[uuid.New().String()] = newSecondaryIPConfig(ipv4, -1)

		ipv6 := fmt.Sprintf("fe80::%d", offset)
		secIPv6Configs[uuid.New().String()] = newSecondaryIPConfig(ipv6, -1)

		offset++
	}

	ipv4NC := generateNetworkContainerRequest(secIPv4Configs, "reconcileNc1", "-1")
	ipv6NC := generateNetworkContainerRequest(secIPv6Configs, "reconcileNc2", "-1")

	podByIP := map[string]cns.PodInfo{
		"10.0.0.6": cns.NewPodInfo("some-guid-1", "abc-eth0", "reconcilePod1", "PodNS1"),
		"fe80::6":  cns.NewPodInfo("some-guid-1", "abc-eth0", "reconcilePod1", "PodNS1"),

		"10.0.0.7": cns.NewPodInfo("some-guid-2", "def-eth0", "reconcilePod2", "PodNS1"),
		"fe80::7":  cns.NewPodInfo("some-guid-2", "def-eth0", "reconcilePod2", "PodNS1"),
	}

	ncReqs := []*cns.CreateNetworkContainerRequest{ipv4NC, ipv6NC}

	returnCode := svc.ReconcileIPAMStateForSwift(ncReqs, podByIP, &v1alpha.NodeNetworkConfig{
		Status: v1alpha.NodeNetworkConfigStatus{
			Scaler: v1alpha.Scaler{
				BatchSize:               batchSize,
				ReleaseThresholdPercent: releasePercent,
				RequestThresholdPercent: requestPercent,
			},
		},
		Spec: v1alpha.NodeNetworkConfigSpec{
			RequestedIPCount: initPoolSize,
		},
	})

	require.Equal(t, types.Success, returnCode)

	validateIPAMStateAfterReconcile(t, ncReqs, podByIP)
}

func TestReconcileCNSIPAMWithMultipleIPsPerFamilyPerPod(t *testing.T) {
	restartService()
	setEnv(t)
	setOrchestratorTypeInternal(cns.KubernetesCRD)

	secIPv4Configs := make(map[string]cns.SecondaryIPConfig)
	secIPv6Configs := make(map[string]cns.SecondaryIPConfig)

	offset := 6
	for i := 0; i < 4; i++ {
		ipv4 := fmt.Sprintf("10.0.0.%d", offset)
		secIPv4Configs[uuid.New().String()] = newSecondaryIPConfig(ipv4, -1)

		ipv6 := fmt.Sprintf("fe80::%d", offset)
		secIPv6Configs[uuid.New().String()] = newSecondaryIPConfig(ipv6, -1)

		offset++
	}

	ipv4NC := generateNetworkContainerRequest(secIPv4Configs, "reconcileNc1", "-1")
	ipv6NC := generateNetworkContainerRequest(secIPv6Configs, "reconcileNc2", "-1")

	podByIP := map[string]cns.PodInfo{
		"10.0.0.6": cns.NewPodInfo("some-guid-1", "abc-eth0", "reconcilePod1", "PodNS1"),
		"10.0.0.7": cns.NewPodInfo("some-guid-1", "abc-eth0", "reconcilePod1", "PodNS1"),
		"fe80::6":  cns.NewPodInfo("some-guid-1", "abc-eth0", "reconcilePod1", "PodNS1"),
	}

	ncReqs := []*cns.CreateNetworkContainerRequest{ipv4NC, ipv6NC}

	returnCode := svc.ReconcileIPAMStateForSwift(ncReqs, podByIP, &v1alpha.NodeNetworkConfig{
		Status: v1alpha.NodeNetworkConfigStatus{
			Scaler: v1alpha.Scaler{
				BatchSize:               batchSize,
				ReleaseThresholdPercent: releasePercent,
				RequestThresholdPercent: requestPercent,
			},
		},
		Spec: v1alpha.NodeNetworkConfigSpec{
			RequestedIPCount: initPoolSize,
		},
	})

	require.Equal(t, types.UnexpectedError, returnCode)
}

func TestPodIPsIndexedByInfraContainerID(t *testing.T) {
	tests := []struct {
		name           string
		input          map[string]cns.PodInfo
		expectedErr    error
		expectedOutput map[string]podIPs
	}{
		{
			name: "happy path",
			input: map[string]cns.PodInfo{
				"10.0.0.6": cns.NewPodInfo("some-guid-1", "abc-eth0", "reconcilePod1", "PodNS1"),
				"fe80::6":  cns.NewPodInfo("some-guid-1", "abc-eth0", "reconcilePod1", "PodNS1"),
				"10.0.0.7": cns.NewPodInfo("some-guid-2", "def-eth0", "reconcilePod2", "PodNS2"),
				"fe80::7":  cns.NewPodInfo("some-guid-2", "def-eth0", "reconcilePod2", "PodNS2"),
			},
			expectedOutput: map[string]podIPs{
				"some-guid-1": {
					PodInfo: cns.NewPodInfo("some-guid-1", "abc-eth0", "reconcilePod1", "PodNS1"),
					v4IP:    net.IPv4(10, 0, 0, 6),
					v6IP:    []byte{0xfe, 0x80, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0x06},
				},
				"some-guid-2": {
					PodInfo: cns.NewPodInfo("some-guid-2", "def-eth0", "reconcilePod2", "PodNS2"),
					v4IP:    net.IPv4(10, 0, 0, 7),
					v6IP:    []byte{0xfe, 0x80, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0x07},
				},
			},
		},
		{
			name: "multiple ipv4 on single stack pod",
			input: map[string]cns.PodInfo{
				"10.0.0.6": cns.NewPodInfo("some-guid-1", "abc-eth0", "reconcilePod1", "PodNS1"),
				"10.0.0.7": cns.NewPodInfo("some-guid-1", "abc-eth0", "reconcilePod1", "PodNS1"),
			},
			expectedErr: errMultipleIPPerFamily,
		},
		{
			name: "multiple ipv4 on dual stack pod",
			input: map[string]cns.PodInfo{
				"10.0.0.6": cns.NewPodInfo("some-guid-1", "abc-eth0", "reconcilePod1", "PodNS1"),
				"10.0.0.7": cns.NewPodInfo("some-guid-1", "abc-eth0", "reconcilePod1", "PodNS1"),
				"fe80::6":  cns.NewPodInfo("some-guid-1", "abc-eth0", "reconcilePod1", "PodNS1"),
			},
			expectedErr: errMultipleIPPerFamily,
		},
		{
			name: "multiple ipv6 on single stack pod",
			input: map[string]cns.PodInfo{
				"fe80::6": cns.NewPodInfo("some-guid-1", "abc-eth0", "reconcilePod1", "PodNS1"),
				"fe80::7": cns.NewPodInfo("some-guid-1", "abc-eth0", "reconcilePod1", "PodNS1"),
			},
			expectedErr: errMultipleIPPerFamily,
		},
		{
			name: "multiple ipv6 on dual stack pod",
			input: map[string]cns.PodInfo{
				"10.0.0.6": cns.NewPodInfo("some-guid-1", "abc-eth0", "reconcilePod1", "PodNS1"),
				"fe80::6":  cns.NewPodInfo("some-guid-1", "abc-eth0", "reconcilePod1", "PodNS1"),
				"fe80::7":  cns.NewPodInfo("some-guid-1", "abc-eth0", "reconcilePod1", "PodNS1"),
			},
			expectedErr: errMultipleIPPerFamily,
		},
		{
			name: "malformed ip",
			input: map[string]cns.PodInfo{
				"10.0.0.": cns.NewPodInfo("some-guid-1", "abc-eth0", "reconcilePod1", "PodNS1"),
			},
			expectedErr: errIPParse,
		},
	}

	for _, tt := range tests {
		tt := tt

		t.Run(tt.name, func(t *testing.T) {
			out, err := newPodKeyToPodIPsMap(tt.input)
			if tt.expectedErr != nil {
				require.ErrorIs(t, err, tt.expectedErr)
				return
			}

			require.Equal(t, tt.expectedOutput, out)
		})
	}
}

func TestReconcileNCWithExistingStateFromInfraContainerID(t *testing.T) {
	restartService()
	setEnv(t)
	setOrchestratorTypeInternal(cns.KubernetesCRD)

	secondaryIPConfigs := make(map[string]cns.SecondaryIPConfig)

	startingIndex := 6
	for i := 0; i < 4; i++ {
		ipaddress := "10.0.0." + strconv.Itoa(startingIndex)
		secIpConfig := newSecondaryIPConfig(ipaddress, -1)
		ipId := uuid.New()
		secondaryIPConfigs[ipId.String()] = secIpConfig
		startingIndex++
	}
	req := generateNetworkContainerRequest(secondaryIPConfigs, "reconcileNc1", "-1")

	expectedAssignedPods := map[string]cns.PodInfo{
		"10.0.0.6": cns.NewPodInfo("abcdef", "recon1-eth0", "reconcilePod1", "PodNS1"),
		"10.0.0.7": cns.NewPodInfo("abcxyz", "recon2-eth0", "reconcilePod2", "PodNS1"),
	}

	expectedNcCount := len(svc.state.ContainerStatus)
	returnCode := svc.ReconcileIPAMStateForSwift([]*cns.CreateNetworkContainerRequest{req}, expectedAssignedPods, &v1alpha.NodeNetworkConfig{
		Status: v1alpha.NodeNetworkConfigStatus{
			Scaler: v1alpha.Scaler{
				BatchSize:               batchSize,
				ReleaseThresholdPercent: releasePercent,
				RequestThresholdPercent: requestPercent,
			},
		},
		Spec: v1alpha.NodeNetworkConfigSpec{
			RequestedIPCount: initPoolSize,
		},
	})
	if returnCode != types.Success {
		t.Errorf("Unexpected failure on reconcile with no state %d", returnCode)
	}

	validateNCStateAfterReconcile(t, req, expectedNcCount+1, expectedAssignedPods, nil)
}

func setOrchestratorTypeInternal(orchestratorType string) {
	fmt.Println("setOrchestratorTypeInternal")
	svc.state.OrchestratorType = orchestratorType
}

func validateCreateNCInternal(t *testing.T, secondaryIpCount int, ncVersion string) {
	secondaryIPConfigs := make(map[string]cns.SecondaryIPConfig)
	ncVersionInInt, _ := strconv.Atoi(ncVersion)
	startingIndex := 6
	for i := 0; i < secondaryIpCount; i++ {
		ipaddress := "10.0.0." + strconv.Itoa(startingIndex)
		secIpConfig := newSecondaryIPConfig(ipaddress, ncVersionInInt)
		ipId := uuid.New()
		secondaryIPConfigs[ipId.String()] = secIpConfig
		startingIndex++
	}

	createAndValidateNCRequest(t, secondaryIPConfigs, ncID, ncVersion)
}

func validateCreateOrUpdateNCInternal(t *testing.T, secondaryIpCount int, ncVersion string) {
	secondaryIPConfigs := make(map[string]cns.SecondaryIPConfig)
	ncVersionInInt, _ := strconv.Atoi(ncVersion)
	startingIndex := 6
	for i := 0; i < secondaryIpCount; i++ {
		ipaddress := "10.0.0." + strconv.Itoa(startingIndex)
		secIpConfig := newSecondaryIPConfig(ipaddress, ncVersionInInt)
		ipId := uuid.New()
		secondaryIPConfigs[ipId.String()] = secIpConfig
		startingIndex++
	}

	createAndValidateNCRequest(t, secondaryIPConfigs, ncID, ncVersion)

	// now Validate Update, add more secondaryIPConfig and it should handle the update
	fmt.Println("Validate Scaleup")
	for i := 0; i < secondaryIpCount; i++ {
		ipaddress := "10.0.0." + strconv.Itoa(startingIndex)
		secIpConfig := newSecondaryIPConfig(ipaddress, ncVersionInInt)
		ipId := uuid.New()
		secondaryIPConfigs[ipId.String()] = secIpConfig
		startingIndex++
	}

	createAndValidateNCRequest(t, secondaryIPConfigs, ncID, ncVersion)

	// now Scale down, delete 3 ipaddresses from secondaryIPConfig req
	fmt.Println("Validate Scale down")
	count := 0
	for ipid := range secondaryIPConfigs {
		delete(secondaryIPConfigs, ipid)
		count++

		if count > secondaryIpCount {
			break
		}
	}

	createAndValidateNCRequest(t, secondaryIPConfigs, ncID, ncVersion)

	// Cleanup all SecondaryIps
	fmt.Println("Validate no SecondaryIpconfigs")
	for ipid := range secondaryIPConfigs {
		delete(secondaryIPConfigs, ipid)
	}

	createAndValidateNCRequest(t, secondaryIPConfigs, ncID, ncVersion)
}

func createAndValidateNCRequest(t *testing.T, secondaryIPConfigs map[string]cns.SecondaryIPConfig, ncId, ncVersion string) {
	req := generateNetworkContainerRequest(secondaryIPConfigs, ncId, ncVersion)
	returnCode := svc.CreateOrUpdateNetworkContainerInternal(req)
	if returnCode != 0 {
		t.Fatalf("Failed to createNetworkContainerRequest, req: %+v, err: %d", req, returnCode)
	}
	validateNetworkRequest(t, *req)
}

// Validate the networkRequest is persisted.
func validateNetworkRequest(t *testing.T, req cns.CreateNetworkContainerRequest) {
	containerStatus := svc.state.ContainerStatus[req.NetworkContainerid]

	if containerStatus.ID != req.NetworkContainerid {
		t.Fatalf("Failed as NCId is not persisted, expected:%s, actual %s", req.NetworkContainerid, containerStatus.ID)
	}

	actualReq := containerStatus.CreateNetworkContainerRequest
	if actualReq.NetworkContainerType != req.NetworkContainerType {
		t.Fatalf("Failed as ContainerTyper doesnt match, expected:%s, actual %s", req.NetworkContainerType, actualReq.NetworkContainerType)
	}

	if actualReq.IPConfiguration.IPSubnet.IPAddress != req.IPConfiguration.IPSubnet.IPAddress {
		t.Fatalf("Failed as Primary IPAddress doesnt match, expected:%s, actual %s", req.IPConfiguration.IPSubnet.IPAddress, actualReq.IPConfiguration.IPSubnet.IPAddress)
	}

	var expectedIPStatus types.IPState
	// 0 is the default NMAgent version return from fake GetNetworkContainerInfoFromHost
	if containerStatus.CreateNetworkContainerRequest.Version > "0" {
		expectedIPStatus = types.PendingProgramming
	} else {
		expectedIPStatus = types.Available
	}
	t.Logf("NC version in container status is %s, HostVersion is %s", containerStatus.CreateNetworkContainerRequest.Version, containerStatus.HostVersion)
	alreadyValidated := make(map[string]string)
	ncCount := 0
	for ipid, ipStatus := range svc.PodIPConfigState {
		ncCount++
		// ignore any IPs that were added from a previous NC
		if ncCount > (len(svc.state.ContainerStatus) * len(svc.PodIPConfigState)) {
			if ipaddress, found := alreadyValidated[ipid]; !found {
				if secondaryIPConfig, ok := req.SecondaryIPConfigs[ipid]; !ok {
					t.Fatalf("PodIpConfigState has stale ipId: %s, config: %+v", ipid, ipStatus)
				} else {
					if ipStatus.IPAddress != secondaryIPConfig.IPAddress {
						t.Fatalf("IPId: %s IPSubnet doesnt match: expected %+v, actual: %+v", ipid, secondaryIPConfig.IPAddress, ipStatus.IPAddress)
					}

					// Validate IP state
					if ipStatus.PodInfo != nil {
						if _, exists := svc.PodIPIDByPodInterfaceKey[ipStatus.PodInfo.Key()]; exists {
							if ipStatus.GetState() != types.Assigned {
								t.Fatalf("IPId: %s State is not Assigned, ipStatus: %+v", ipid, ipStatus)
							}
						} else {
							t.Fatalf("Failed to find podContext for assigned ip: %+v, podinfo :%+v", ipStatus, ipStatus.PodInfo)
						}
					} else if ipStatus.GetState() != expectedIPStatus {
						// Todo: Validate for pendingRelease as well
						t.Fatalf("IPId: %s State is not as expected, ipStatus is : %+v, expected status is %+v", ipid, ipStatus.GetState(), expectedIPStatus)
					}

					alreadyValidated[ipid] = ipStatus.IPAddress
				}
			} else {
				// if ipaddress is not same, then fail
				if ipaddress != ipStatus.IPAddress {
					t.Fatalf("Added the same IP guid :%s with different ipaddress, expected:%s, actual %s", ipid, ipStatus.IPAddress, ipaddress)
				}
			}
		}
	}
}

func generateNetworkContainerRequest(secondaryIps map[string]cns.SecondaryIPConfig, ncID, ncVersion string) *cns.CreateNetworkContainerRequest {
	var ipConfig cns.IPConfiguration
	ipConfig.DNSServers = dnsservers
	ipConfig.GatewayIPAddress = gatewayIP
	var ipSubnet cns.IPSubnet
	ipSubnet.IPAddress = primaryIP
	ipSubnet.PrefixLength = subnetPrfixLength
	ipConfig.IPSubnet = ipSubnet

	req := cns.CreateNetworkContainerRequest{
		NetworkContainerType: dockerContainerType,
		NetworkContainerid:   ncID,
		IPConfiguration:      ipConfig,
		Version:              ncVersion,
	}

	ncVersionInInt, _ := strconv.Atoi(ncVersion)
	req.SecondaryIPConfigs = make(map[string]cns.SecondaryIPConfig)
	for k, v := range secondaryIps {
		req.SecondaryIPConfigs[k] = v
		ipconfig := req.SecondaryIPConfigs[k]
		ipconfig.NCVersion = ncVersionInInt
	}

	fmt.Printf("NC Request %+v", req)

	return &req
}

func validateNCStateAfterReconcile(t *testing.T, ncRequest *cns.CreateNetworkContainerRequest, expectedNCCount int, expectedAssignedIPs, expectedPendingIPs map[string]cns.PodInfo) {
	if ncRequest == nil {
		// check svc ContainerStatus will be empty
		if len(svc.state.ContainerStatus) != expectedNCCount {
			t.Fatalf("CNS has some stale ContainerStatus, count: %d, state: %+v", len(svc.state.ContainerStatus), svc.state.ContainerStatus)
		}
	} else {
		validateNetworkRequest(t, *ncRequest)
	}

	if len(expectedAssignedIPs) != len(svc.PodIPIDByPodInterfaceKey) {
		t.Fatalf("Unexpected assigned pods, actual: %d, expected: %d", len(svc.PodIPIDByPodInterfaceKey), len(expectedAssignedIPs))
	}

	for ipaddress, podInfo := range expectedAssignedIPs {
		for _, ipID := range svc.PodIPIDByPodInterfaceKey[podInfo.Key()] {
			ipConfigstate := svc.PodIPConfigState[ipID]
			if ipConfigstate.GetState() != types.Assigned {
				t.Fatalf("IpAddress %s is not marked as assigned to Pod: %+v, ipState: %+v", ipaddress, podInfo, ipConfigstate)
			}

			// Validate if IPAddress matches
			if ipConfigstate.IPAddress != ipaddress {
				t.Fatalf("IpAddress %s is not same, for Pod: %+v, actual ipState: %+v", ipaddress, podInfo, ipConfigstate)
			}

			// Validate pod context
			if reflect.DeepEqual(ipConfigstate.PodInfo, podInfo) != true {
				t.Fatalf("OrchestrationContext: is not same, expected: %+v, actual %+v", ipConfigstate.PodInfo, podInfo)
			}

			// Validate this IP belongs to a valid NCRequest
			nc := svc.state.ContainerStatus[ipConfigstate.NCID]
			if _, exists := nc.CreateNetworkContainerRequest.SecondaryIPConfigs[ipConfigstate.ID]; !exists {
				t.Fatalf("Secondary IP config doest exist in NC, ncid: %s, ipId %s", ipConfigstate.NCID, ipConfigstate.ID)
			}
		}
	}

	// validate rest of Secondary IPs in Available state
	if ncRequest != nil {
		for secIPID, secIPConfig := range ncRequest.SecondaryIPConfigs {
			// Validate IP state
			if secIPConfigState, found := svc.PodIPConfigState[secIPID]; found {
				if _, exists := expectedAssignedIPs[secIPConfig.IPAddress]; exists {
					if secIPConfigState.GetState() != types.Assigned {
						t.Fatalf("IPId: %s State is not Assigned, ipStatus: %+v", secIPID, secIPConfigState)
					}
					continue
				}
				if _, exists := expectedPendingIPs[secIPID]; exists {
					if secIPConfigState.GetState() != types.PendingRelease {
						t.Fatalf("IPId: %s State is not PendingRelease, ipStatus: %+v", secIPID, secIPConfigState)
					}
					continue
				}
				if secIPConfigState.GetState() != types.Available {
					t.Fatalf("IPId: %s State is not Available, ipStatus: %+v", secIPID, secIPConfigState)
				}
			} else {
				t.Fatalf("IPId: %s, IpAddress: %+v State doesnt exists in PodIp Map", secIPID, secIPConfig)
			}
		}
	}
}

func validateIPAMStateAfterReconcile(t *testing.T, ncReqs []*cns.CreateNetworkContainerRequest, expectedAssignedIPs map[string]cns.PodInfo) {
	t.Helper()

	interfaceIdx, err := newPodKeyToPodIPsMap(expectedAssignedIPs)
	require.NoError(t, err, "expected IPs contain incorrect state")

	assert.Len(t, svc.PodIPIDByPodInterfaceKey, len(interfaceIdx), "unexepected quantity of interfaces in CNS")

	for ipAddress, podInfo := range expectedAssignedIPs {
		podIPUUIDs, ok := svc.PodIPIDByPodInterfaceKey[podInfo.Key()]
		assert.Truef(t, ok, "no pod uuids for pod info key %s", podInfo.Key())

		for _, ipID := range podIPUUIDs {
			ipConfigstate, ok := svc.PodIPConfigState[ipID]
			assert.Truef(t, ok, "ip id %s not found in CNS pod ip id index", ipID)
			assert.Equalf(t, types.Assigned, ipConfigstate.GetState(), "ip address %s not marked as assigned to pod: %+v, ip config state: %+v", ipAddress, podInfo, ipConfigstate)

			nc, ok := svc.state.ContainerStatus[ipConfigstate.NCID]
			assert.Truef(t, ok, "nc id %s in ip config state %+v not found in CNS container status index", nc, ipConfigstate)

			_, ok = nc.CreateNetworkContainerRequest.SecondaryIPConfigs[ipID]
			assert.Truef(t, ok, "secondary ip id %s not found in nc request", ipID)
		}
	}

	allSecIPsIdx := make(map[string]*cns.CreateNetworkContainerRequest)
	for i := range ncReqs {
		for _, secIPConfig := range ncReqs[i].SecondaryIPConfigs {
			allSecIPsIdx[secIPConfig.IPAddress] = ncReqs[i]
		}
	}

	// validate rest of secondary IPs in available state
	for _, ncReq := range ncReqs {
		for secIPID, secIPConfig := range ncReq.SecondaryIPConfigs {
			secIPConfigState, ok := svc.PodIPConfigState[secIPID]
			assert.True(t, ok)

			if _, isAssigned := expectedAssignedIPs[secIPConfig.IPAddress]; !isAssigned {
				assert.Equal(t, types.Available, secIPConfigState.GetState())
			}
		}
	}
}

func createNCReqInternal(t *testing.T, secondaryIPConfigs map[string]cns.SecondaryIPConfig, ncID, ncVersion string) cns.CreateNetworkContainerRequest {
	req := generateNetworkContainerRequest(secondaryIPConfigs, ncID, ncVersion)
	returnCode := svc.CreateOrUpdateNetworkContainerInternal(req)
	if returnCode != 0 {
		t.Fatalf("Failed to createNetworkContainerRequest, req: %+v, err: %d", req, returnCode)
	}
	return *req
}

func restartService() {
	fmt.Println("Restart Service")

	service.Stop()
	if err := startService(common.ServiceConfig{}, configuration.CNSConfig{}); err != nil {
		fmt.Printf("Failed to restart CNS Service. Error: %v", err)
		os.Exit(1)
	}
}

type mockCNIConflistGenerator struct {
	generatedCount int
	mutex          sync.Mutex
}

func (*mockCNIConflistGenerator) Close() error { return nil }
func (m *mockCNIConflistGenerator) Generate() error {
	m.mutex.Lock()
	defer m.mutex.Unlock()
	m.generatedCount++
	return nil
}

func (m *mockCNIConflistGenerator) getGeneratedCount() int {
	m.mutex.Lock()
	defer m.mutex.Unlock()
	return m.generatedCount
}

// TestCNIConflistGenerationNewNC tests that discovering a new programmed NC in CNS state will trigger CNI conflist generation
func TestCNIConflistGenerationNewNC(t *testing.T) {
	ncID := "some-new-nc" //nolint:goconst // value not shared across tests, can change without issue
	mockgen := &mockCNIConflistGenerator{}
	service := &HTTPRestService{
		cniConflistGenerator: mockgen,
		state: &httpRestServiceState{
			ContainerStatus: map[string]containerstatus{
				ncID: {
					ID:          ncID,
					HostVersion: "-1",
					CreateNetworkContainerRequest: cns.CreateNetworkContainerRequest{
						Version: "0",
					},
				},
			},
		},
		nma: &fakes.NMAgentClientFake{
			GetNCVersionListF: func(_ context.Context) (nma.NCVersionList, error) {
				return nma.NCVersionList{
					Containers: []nma.NCVersion{
						{
							NetworkContainerID: ncID,
							Version:            "0",
						},
					},
				}, nil
			},
			SupportedAPIsF: func(_ context.Context) ([]string, error) {
				return []string{"EnableSwiftV2NCGoalStateSupport", "OtherAPI"}, nil
			},
		},
		imdsClient: fakes.NewMockIMDSClient(),
	}

	service.SyncHostNCVersion(context.Background(), cns.CRD)
	// CNI conflist gen happens in goroutine so sleep for a second to let it run
	time.Sleep(time.Second)
	assert.Equal(t, 1, mockgen.getGeneratedCount())
}

// TestCNIConflistGenerationExistingNC tests that if the CNS starts up with a NC already in its state, it will still generate the conflist
func TestCNIConflistGenerationExistingNC(t *testing.T) {
	ncID := "some-existing-nc" //nolint:goconst // value not shared across tests, can change without issue
	mockgen := &mockCNIConflistGenerator{}
	service := &HTTPRestService{
		cniConflistGenerator: mockgen,
		state: &httpRestServiceState{
			ContainerStatus: map[string]containerstatus{
				ncID: {
					ID:          ncID,
					HostVersion: "0",
					CreateNetworkContainerRequest: cns.CreateNetworkContainerRequest{
						Version: "0",
					},
				},
			},
		},
		nma: &fakes.NMAgentClientFake{
			GetNCVersionListF: func(_ context.Context) (nma.NCVersionList, error) {
				return nma.NCVersionList{
					Containers: []nma.NCVersion{
						{
							NetworkContainerID: ncID,
							Version:            "0",
						},
					},
				}, nil
			},
			SupportedAPIsF: func(_ context.Context) ([]string, error) {
				return []string{}, nil
			},
		},
		imdsClient: fakes.NewMockIMDSClient(),
	}

	service.SyncHostNCVersion(context.Background(), cns.CRD)
	// CNI conflist gen happens in goroutine so sleep for a second to let it run
	time.Sleep(time.Second)
	assert.Equal(t, 1, mockgen.getGeneratedCount())
}

// TestCNIConflistGenerationNewNCTwice tests that discovering a new programmed NC in CNS state will trigger CNI conflist generation, but syncing
// the host NC version a second time does not regenerate the conflist (conflist should only get generated once per binary lifetime)
func TestCNIConflistGenerationNewNCTwice(t *testing.T) {
	ncID := "some-new-nc" //nolint:goconst // value not shared across tests, can change without issue
	mockgen := &mockCNIConflistGenerator{}
	service := &HTTPRestService{
		cniConflistGenerator: mockgen,
		state: &httpRestServiceState{
			ContainerStatus: map[string]containerstatus{
				ncID: {
					ID:          ncID,
					HostVersion: "-1",
					CreateNetworkContainerRequest: cns.CreateNetworkContainerRequest{
						Version: "0",
					},
				},
			},
		},
		nma: &fakes.NMAgentClientFake{
			GetNCVersionListF: func(_ context.Context) (nma.NCVersionList, error) {
				return nma.NCVersionList{
					Containers: []nma.NCVersion{
						{
							NetworkContainerID: ncID,
							Version:            "0",
						},
					},
				}, nil
			},
			SupportedAPIsF: func(_ context.Context) ([]string, error) {
				return []string{}, nil
			},
		},
		imdsClient: fakes.NewMockIMDSClient(),
	}

	service.SyncHostNCVersion(context.Background(), cns.CRD)
	// CNI conflist gen happens in goroutine so sleep for a second to let it run
	time.Sleep(time.Second)
	assert.Equal(t, 1, mockgen.getGeneratedCount())

	service.SyncHostNCVersion(context.Background(), cns.CRD)
	// CNI conflist gen happens in goroutine so sleep for a second to let it run
	time.Sleep(time.Second)
	assert.Equal(t, 1, mockgen.getGeneratedCount()) // should still be one
}

// TestCNIConflistNotGenerated tests that the cni conflist is not generated if no NCs are programmed
func TestCNIConflistNotGenerated(t *testing.T) {
	newNCID := "some-new-nc" //nolint:goconst // value not shared across tests, can change without issue
	mockgen := &mockCNIConflistGenerator{}
	service := &HTTPRestService{
		cniConflistGenerator: mockgen,
		state: &httpRestServiceState{
			ContainerStatus: map[string]containerstatus{
				newNCID: {
					ID:          newNCID,
					HostVersion: "-1",
					CreateNetworkContainerRequest: cns.CreateNetworkContainerRequest{
						Version: "0",
					},
				},
			},
		},
		nma: &fakes.NMAgentClientFake{
			GetNCVersionListF: func(_ context.Context) (nma.NCVersionList, error) {
				return nma.NCVersionList{}, nil
			},
			SupportedAPIsF: func(_ context.Context) ([]string, error) {
				return []string{"EnableSwiftV2NCGoalStateSupport", "OtherAPI"}, nil
			},
		},
		imdsClient: fakes.NewMockIMDSClient(),
	}

	service.SyncHostNCVersion(context.Background(), cns.CRD)
	// CNI conflist gen happens in goroutine so sleep for a second to let it run
	time.Sleep(time.Second)
	assert.Equal(t, 0, mockgen.getGeneratedCount())
}

// TestCNIConflistGenerationOnNMAError tests that the cni conflist is generated as long as we have at least one programmed NC even if
// the call to NMA to list NCs fails
func TestCNIConflistGenerationOnNMAError(t *testing.T) {
	newNCID := "some-new-nc"           //nolint:goconst // value not shared across tests, can change without issue
	existingNCID := "some-existing-nc" //nolint:goconst // value not shared across tests, can change without issue
	mockgen := &mockCNIConflistGenerator{}
	service := &HTTPRestService{
		cniConflistGenerator: mockgen,
		state: &httpRestServiceState{
			ContainerStatus: map[string]containerstatus{
				newNCID: {
					ID:          newNCID,
					HostVersion: "-1",
					CreateNetworkContainerRequest: cns.CreateNetworkContainerRequest{
						Version: "0",
					},
				},
				existingNCID: {
					ID:          existingNCID,
					HostVersion: "0",
					CreateNetworkContainerRequest: cns.CreateNetworkContainerRequest{
						Version: "0",
					},
				},
			},
		},
		nma: &fakes.NMAgentClientFake{
			GetNCVersionListF: func(_ context.Context) (nma.NCVersionList, error) {
				return nma.NCVersionList{}, errors.New("some nma error")
			},
			SupportedAPIsF: func(_ context.Context) ([]string, error) {
				return []string{"EnableSwiftV2NCGoalStateSupport", "OtherAPI"}, nil
			},
		},
		imdsClient: fakes.NewMockIMDSClient(),
	}

	service.SyncHostNCVersion(context.Background(), cns.CRD)
	// CNI conflist gen happens in goroutine so sleep for a second to let it run
	time.Sleep(time.Second)
	assert.Equal(t, 1, mockgen.getGeneratedCount())
}

func TestMustEnsureNoStaleNCs(t *testing.T) {
	tests := []struct {
		name                 string
		storedNCs            map[string]containerstatus
		ipStates             map[string]cns.IPConfigurationStatus
		ipStatesOverrideFunc func(map[string]cns.IPConfigurationStatus) // defaults to available
		ncsFromReconcile     []string
		expectedRemovedNCs   []string
	}{
		{
			name: "normal reconcile, single nc",
			storedNCs: map[string]containerstatus{
				"nc1": {},
			},
			ipStates: map[string]cns.IPConfigurationStatus{
				"aaaa": {IPAddress: "10.0.0.10", NCID: "nc1"},
			},
			ipStatesOverrideFunc: func(ipStates map[string]cns.IPConfigurationStatus) {
				for k, is := range ipStates {
					is.SetState(types.Assigned)
					ipStates[k] = is
				}
			},
			ncsFromReconcile:   []string{"nc1"},
			expectedRemovedNCs: []string{},
		},
		{
			name: "normal reconcile, dual stack ncs",
			storedNCs: map[string]containerstatus{
				"nc1": {},
				"nc2": {},
			},
			ipStates: map[string]cns.IPConfigurationStatus{
				"aaaa": {IPAddress: "10.0.0.10", NCID: "nc1"},
				"aabb": {IPAddress: "fe80::1ff:fe23:4567:890a", NCID: "nc2"},
			},
			ipStatesOverrideFunc: func(ipStates map[string]cns.IPConfigurationStatus) {
				for k, is := range ipStates {
					is.SetState(types.Assigned)
					ipStates[k] = is
				}
			},
			ncsFromReconcile:   []string{"nc1", "nc2"},
			expectedRemovedNCs: []string{},
		},
		{
			name: "stale nc",
			storedNCs: map[string]containerstatus{
				"nc1": {},
			},
			ipStates: map[string]cns.IPConfigurationStatus{
				"aaaa": {IPAddress: "10.0.0.10", NCID: "nc1"},
			},
			ncsFromReconcile:   []string{"nc2"},
			expectedRemovedNCs: []string{"nc1"},
		},
		{
			name: "stale dual stack ncs",
			storedNCs: map[string]containerstatus{
				"nc1": {},
				"nc2": {},
			},
			ipStates: map[string]cns.IPConfigurationStatus{
				"aaaa": {IPAddress: "10.0.0.10", NCID: "nc1"},
				"aabb": {IPAddress: "fe80::1ff:fe23:4567:890a", NCID: "nc2"},
			},
			ncsFromReconcile:   []string{"nc3", "nc4"},
			expectedRemovedNCs: []string{"nc1", "nc2"},
		},
		{
			name: "stale ncs, ips in flight",
			storedNCs: map[string]containerstatus{
				"nc1": {},
				"nc2": {},
			},
			ipStates: map[string]cns.IPConfigurationStatus{
				"aaaa": {IPAddress: "10.0.0.10", NCID: "nc1"},
				"aabb": {IPAddress: "fe80::1ff:fe23:4567:890a", NCID: "nc2"},
			},
			ipStatesOverrideFunc: func(m map[string]cns.IPConfigurationStatus) {
				ip1 := m["aaaa"]
				ip1.SetState(types.PendingRelease)
				m["aaaa"] = ip1

				ip2 := m["aabb"]
				ip2.SetState(types.PendingProgramming)
				m["aabb"] = ip2
			},
			ncsFromReconcile:   []string{"nc3", "nc4"},
			expectedRemovedNCs: []string{"nc1", "nc2"},
		},
	}

	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			if tt.ipStatesOverrideFunc != nil {
				tt.ipStatesOverrideFunc(tt.ipStates)
			} else {
				for k, is := range tt.ipStates {
					is.SetState(types.Available)
					tt.ipStates[k] = is
				}
			}

			svc := HTTPRestService{
				store:            store.NewMockStore("foo"),
				state:            &httpRestServiceState{ContainerStatus: tt.storedNCs},
				PodIPConfigState: tt.ipStates,
			}
			ipNCs := make(map[string]string, len(tt.ipStates))
			for ipID := range tt.ipStates {
				ipNCs[ipID] = tt.ipStates[ipID].NCID
			}

			require.NotPanics(t, func() {
				svc.MustEnsureNoStaleNCs(tt.ncsFromReconcile)
			})

			for _, expectedRemovedNCID := range tt.expectedRemovedNCs {
				assert.NotContains(t, svc.state.ContainerStatus, expectedRemovedNCID)
			}
			for ipID, ncID := range ipNCs {
				_, kept := svc.PodIPConfigState[ipID]
				assert.Equal(t, !slices.Contains(tt.expectedRemovedNCs, ncID), kept, "IP ID %s of NC %s", ipID, ncID)
			}
		})
	}
}

func TestMustEnsureNoStaleNCs_PanicsWhenIPsFromStaleNCAreAssigned(t *testing.T) {
	staleNC1 := "nc1"
	staleNC2 := "nc2"

	ncs := map[string]containerstatus{staleNC1: {}, staleNC2: {}}

	ipStates := map[string]cns.IPConfigurationStatus{
		"aaaa": {IPAddress: "10.0.0.10", NCID: staleNC1},
		"aabb": {IPAddress: "10.0.0.11", NCID: staleNC1},
		"aacc": {IPAddress: "10.0.0.12", NCID: staleNC2},
		"aadd": {IPAddress: "10.0.0.13", NCID: staleNC2},
	}
	for k, is := range ipStates {
		is.SetState(types.Assigned)
		ipStates[k] = is
	}

	svc := HTTPRestService{
		store:            store.NewMockStore("foo"),
		state:            &httpRestServiceState{ContainerStatus: ncs},
		PodIPConfigState: ipStates,
	}

	require.Panics(t, func() {
		svc.MustEnsureNoStaleNCs([]string{"nc3", "nc4"})
	})
}

type mockIMDSAdapter struct {
	mock *struct {
		networkInterfaces func(_ context.Context) ([]imds.NetworkInterface, error)
		imdsVersions      func(_ context.Context) (*imds.APIVersionsResponse, error)
	}
}

func (m *mockIMDSAdapter) GetVMUniqueID(_ context.Context) (string, error) {
	panic("GetVMUniqueID should not be called in syncHostNCVersion tests, adding mockIMDSAdapter  implements the full IMDS interface")
}

func (m *mockIMDSAdapter) GetNetworkInterfaces(ctx context.Context) ([]imds.NetworkInterface, error) {
	return m.mock.networkInterfaces(ctx)
}

func (m *mockIMDSAdapter) GetIMDSVersions(ctx context.Context) (*imds.APIVersionsResponse, error) {
	if m.mock.imdsVersions != nil {
		return m.mock.imdsVersions(ctx)
	}
	// Default implementation that returns supported API versions
	return &imds.APIVersionsResponse{
		APIVersions: []string{"2017-03-01", "2021-01-01", "2025-07-24"},
	}, nil
}

func setupIMDSMockAPIsWithCustomIDs(svc *HTTPRestService, interfaceIDs []string) func() {
	mockIMDS := &struct {
		networkInterfaces func(_ context.Context) ([]imds.NetworkInterface, error)
		imdsVersions      func(_ context.Context) (*imds.APIVersionsResponse, error)
	}{
		networkInterfaces: func(_ context.Context) ([]imds.NetworkInterface, error) {
			var interfaces []imds.NetworkInterface
			for _, id := range interfaceIDs {
				interfaces = append(interfaces, imds.NetworkInterface{
					InterfaceCompartmentID: id,
				})
			}
			return interfaces, nil
		},
		imdsVersions: func(_ context.Context) (*imds.APIVersionsResponse, error) {
			return &imds.APIVersionsResponse{
				APIVersions: []string{
					"2017-03-01",
					"2021-01-01",
					"2025-07-24",
				},
			}, nil
		},
	}

	// Set up the mock
	originalIMDS := svc.imdsClient
	svc.imdsClient = &mockIMDSAdapter{mockIMDS}

	// Return cleanup function
	return func() { svc.imdsClient = originalIMDS }
}
