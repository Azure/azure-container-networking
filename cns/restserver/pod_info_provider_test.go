// Copyright (c) Microsoft Corporation.
// Licensed under the MIT License.

package restserver

import (
	"net"
	"testing"

	"github.com/Azure/azure-container-networking/cns"
	"github.com/Azure/azure-container-networking/cns/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestUnifiedPodInfoByIPProvider(t *testing.T) {
	service := newAdapterTestService()
	provider := service.UnifiedPodInfoByIPProvider()
	_, err := provider.PodInfoByIP()
	require.Error(t, err)

	assignedPod := cns.NewPodInfo("container-a", "container-a", "pod-a", "ns-a")
	ipStatus := cns.IPConfigurationStatus{
		ID:        unifiedTestIPID1,
		IPAddress: adapterTestIPv4,
		NCID:      unifiedTestNCIPv4,
		PodInfo:   assignedPod,
	}
	ipStatus.SetState(types.Assigned)
	pendingStatus := cns.IPConfigurationStatus{
		ID:        "ip-pending",
		IPAddress: "10.0.0.5",
		NCID:      unifiedTestNCIPv4,
	}
	pendingStatus.SetState(types.PendingRelease)
	service.PodIPConfigState = map[string]cns.IPConfigurationStatus{
		unifiedTestIPID1: ipStatus,
		"ip-pending":     pendingStatus,
	}
	// Nameless PATCH-first endpoint without assignment must not appear in PodInfoByIP.
	service.EndpointState = map[string]*EndpointInfo{
		"nameless-aci": {
			IfnameToIPMap: map[string]*IPInfo{
				InfraInterfaceName: {
					IPv4:    []net.IPNet{{IP: net.IPv4(10, 0, 0, 9), Mask: net.CIDRMask(24, 32)}},
					NICType: cns.InfraNIC,
				},
			},
		},
	}
	service.setUnifiedStateAdapter(&durableStateAdapter{})
	pods, err := provider.PodInfoByIP()
	require.NoError(t, err)
	require.Len(t, pods, 1)
	require.Contains(t, pods, adapterTestIPv4)
	assert.Equal(t, assignedPod, pods[adapterTestIPv4])
}
