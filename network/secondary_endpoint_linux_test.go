//go:build linux
// +build linux

package network

import (
	"context"
	"net"
	"testing"

	"github.com/Azure/azure-container-networking/cns"
	"github.com/Azure/azure-container-networking/netio"
	"github.com/Azure/azure-container-networking/netlink"
	"github.com/Azure/azure-container-networking/network/networkutils"
	"github.com/Azure/azure-container-networking/platform"
	"github.com/pkg/errors"
	"github.com/stretchr/testify/require"
)

// mockDHCPFail is a mock DHCP client that always returns an error
type mockDHCPFail struct{}

func (m *mockDHCPFail) DiscoverRequest(context.Context, net.HardwareAddr, string) error {
	return errors.New("mock DHCP discover request failed")
}

// mockDHCPFailThenSucceed fails failures times before succeeding, emulating a MANA
// interface that gains carrier after a couple of Discover attempts.
type mockDHCPFailThenSucceed struct {
	failures int
	calls    int
}

func (m *mockDHCPFailThenSucceed) DiscoverRequest(context.Context, net.HardwareAddr, string) error {
	m.calls++
	if m.calls <= m.failures {
		return errors.New("mock DHCP discover request transient failure")
	}
	return nil
}

func TestSecondaryAddEndpoints(t *testing.T) {
	nl := netlink.NewMockNetlink(false, "")
	plc := platform.NewMockExecClient(false)
	mac, _ := net.ParseMAC("ab:cd:ef:12:34:56")
	invalidMac, _ := net.ParseMAC("12:34:56:ab:cd:ef")

	tests := []struct {
		name       string
		client     *SecondaryEndpointClient
		epInfo     *EndpointInfo
		wantErr    bool
		wantErrMsg string
	}{
		{
			name: "Add endpoints",
			client: &SecondaryEndpointClient{
				netlink:        netlink.NewMockNetlink(false, ""),
				plClient:       platform.NewMockExecClient(false),
				netUtilsClient: networkutils.NewNetworkUtils(nl, plc),
				netioshim:      netio.NewMockNetIO(false, 0),
				ep:             &endpoint{SecondaryInterfaces: make(map[string]*InterfaceInfo)},
				dhcpClient:     &mockDHCP{},
			},
			epInfo:  &EndpointInfo{MacAddress: mac},
			wantErr: false,
		},
		{
			name: "Add endpoints invalid mac",
			client: &SecondaryEndpointClient{
				netlink:        netlink.NewMockNetlink(false, ""),
				plClient:       platform.NewMockExecClient(false),
				netUtilsClient: networkutils.NewNetworkUtils(nl, plc),
				netioshim:      netio.NewMockNetIO(false, 0),
				ep:             &endpoint{SecondaryInterfaces: make(map[string]*InterfaceInfo)},
			},
			epInfo:     &EndpointInfo{MacAddress: invalidMac},
			wantErr:    true,
			wantErrMsg: "SecondaryEndpointClient Error: " + netio.ErrMockNetIOFail.Error() + ": " + invalidMac.String(),
		},
		{
			name: "Add endpoints interface already added",
			client: &SecondaryEndpointClient{
				netlink:        netlink.NewMockNetlink(false, ""),
				plClient:       platform.NewMockExecClient(false),
				netUtilsClient: networkutils.NewNetworkUtils(nl, plc),
				netioshim:      netio.NewMockNetIO(false, 0),
				ep:             &endpoint{SecondaryInterfaces: map[string]*InterfaceInfo{"eth1": {Name: "eth1"}}},
			},
			epInfo:     &EndpointInfo{MacAddress: mac},
			wantErr:    true,
			wantErrMsg: "SecondaryEndpointClient Error: eth1 already exists",
		},
	}

	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			err := tt.client.AddEndpoints(tt.epInfo)
			if tt.wantErr {
				require.Error(t, err)
				require.Contains(t, tt.wantErrMsg, err.Error(), "Expected:%v actual:%v", tt.wantErrMsg, err.Error())
			} else {
				require.NoError(t, err)
				require.Equal(t, tt.client.ep.SecondaryInterfaces["eth1"].MacAddress, tt.epInfo.MacAddress)
				require.Equal(t, "eth1", tt.epInfo.IfName, "interface name should update based on mac address here before being referenced later")
			}
		})
	}
}

// TestSecondaryMoveEndpointsUsesMasterIfIndex checks that AddEndpoints records the
// resolved master ifindex and that MoveEndpointsToContainerNS moves the device by
// that index rather than by name.
func TestSecondaryMoveEndpointsUsesMasterIfIndex(t *testing.T) {
	nl := netlink.NewMockNetlink(false, "")
	plc := platform.NewMockExecClient(false)

	// The MAC-matched VF has ifindex 2 (see MockNetIO). Resolve it to a distinct
	// master ifindex so the test proves the endpoint records the master index, not
	// the matched one.
	const masterIndex = 7
	nioc := netio.NewMockNetIO(false, 0)
	nioc.SetResolveMasterInterfaceFn(func(iface *net.Interface) (*net.Interface, error) {
		return &net.Interface{Name: iface.Name, Index: masterIndex}, nil
	})

	var gotIndex int
	nl.SetLinkNetNsByIndexFn = func(index int, _ uintptr) error {
		gotIndex = index
		return nil
	}

	mac, _ := net.ParseMAC("ab:cd:ef:12:34:56")
	client := &SecondaryEndpointClient{
		netlink:        nl,
		plClient:       plc,
		netUtilsClient: networkutils.NewNetworkUtils(nl, plc),
		netioshim:      nioc,
		ep:             &endpoint{SecondaryInterfaces: make(map[string]*InterfaceInfo)},
	}

	epInfo := &EndpointInfo{MacAddress: mac}
	require.NoError(t, client.AddEndpoints(epInfo))
	require.Equal(t, masterIndex, client.ifIndex, "AddEndpoints should record the resolved master ifindex")

	require.NoError(t, client.MoveEndpointsToContainerNS(epInfo, 0))
	require.Equal(t, masterIndex, gotIndex, "move should dispatch by the recorded master ifindex")
}

func TestSecondaryDeleteEndpoints(t *testing.T) {
	nl := netlink.NewMockNetlink(false, "")
	plc := platform.NewMockExecClient(false)

	tests := []struct {
		name    string
		client  *SecondaryEndpointClient
		ep      *endpoint
		wantErr bool
	}{
		{
			name: "Delete endpoint happy path",
			client: &SecondaryEndpointClient{
				netlink:        netlink.NewMockNetlink(false, ""),
				plClient:       platform.NewMockExecClient(false),
				netUtilsClient: networkutils.NewNetworkUtils(nl, plc),
				netioshim:      netio.NewMockNetIO(false, 0),
				nsClient:       NewMockNamespaceClient(),
			},
			ep: &endpoint{
				NetworkNameSpace: "testns",
				SecondaryInterfaces: map[string]*InterfaceInfo{
					"eth1": {
						Name: "eth1",
						Routes: []RouteInfo{
							{
								Dst: net.IPNet{IP: net.ParseIP("192.168.0.4"), Mask: net.CIDRMask(ipv4FullMask, ipv4Bits)},
							},
						},
					},
				},
			},
		},
		{
			name: "Delete endpoint happy path namespace not found",
			client: &SecondaryEndpointClient{
				netlink:        netlink.NewMockNetlink(false, ""),
				plClient:       platform.NewMockExecClient(false),
				netUtilsClient: networkutils.NewNetworkUtils(nl, plc),
				netioshim:      netio.NewMockNetIO(false, 0),
				nsClient:       NewMockNamespaceClient(),
			},
			ep: &endpoint{
				SecondaryInterfaces: map[string]*InterfaceInfo{
					"eth1": {
						Name: "eth1",
						Routes: []RouteInfo{
							{
								Dst: net.IPNet{IP: net.ParseIP("192.168.0.4"), Mask: net.CIDRMask(ipv4FullMask, ipv4Bits)},
							},
						},
					},
				},
			},
		},
		{
			name: "Delete endpoint enter namespace failure",
			client: &SecondaryEndpointClient{
				netlink:        netlink.NewMockNetlink(false, ""),
				plClient:       platform.NewMockExecClient(false),
				netUtilsClient: networkutils.NewNetworkUtils(nl, plc),
				netioshim:      netio.NewMockNetIO(false, 0),
				nsClient:       NewMockNamespaceClient(),
			},
			ep: &endpoint{
				NetworkNameSpace: failToEnterNamespaceName,
				SecondaryInterfaces: map[string]*InterfaceInfo{
					"eth1": {
						Name: "eth1",
						Routes: []RouteInfo{
							{
								Dst: net.IPNet{IP: net.ParseIP("192.168.0.4"), Mask: net.CIDRMask(ipv4FullMask, ipv4Bits)},
							},
						},
					},
				},
			},
			wantErr: true,
		},
		{
			name: "Delete endpoint netlink failure",
			client: &SecondaryEndpointClient{
				netlink:        netlink.NewMockNetlink(true, "netlink failure"),
				plClient:       platform.NewMockExecClient(false),
				netUtilsClient: networkutils.NewNetworkUtils(nl, plc),
				netioshim:      netio.NewMockNetIO(false, 0),
				nsClient:       NewMockNamespaceClient(),
			},
			ep: &endpoint{
				NetworkNameSpace: failToEnterNamespaceName,
				SecondaryInterfaces: map[string]*InterfaceInfo{
					"eth1": {
						Name: "eth1",
						Routes: []RouteInfo{
							{
								Dst: net.IPNet{IP: net.ParseIP("192.168.0.4"), Mask: net.CIDRMask(ipv4FullMask, ipv4Bits)},
							},
						},
					},
				},
			},
			wantErr: true,
		},
		{
			// new way to handle delegated nics
			// if the nictype is delegated, the data is on the endpoint itself, not the secondary interfaces field
			name: "Delete endpoint with nic type delegated",
			client: &SecondaryEndpointClient{
				netlink:        netlink.NewMockNetlink(false, ""),
				plClient:       platform.NewMockExecClient(false),
				netUtilsClient: networkutils.NewNetworkUtils(nl, plc),
				netioshim:      netio.NewMockNetIO(false, 0),
				nsClient:       NewMockNamespaceClient(),
			},
			// revisit in future, but currently the struct looks like this (with duplicated fields)
			ep: &endpoint{
				NetworkNameSpace: "testns",
				IfName:           "eth1",
				Routes: []RouteInfo{
					{
						Dst: net.IPNet{IP: net.ParseIP("192.168.0.4"), Mask: net.CIDRMask(ipv4FullMask, ipv4Bits)},
					},
				},
				NICType: cns.NodeNetworkInterfaceFrontendNIC,
				SecondaryInterfaces: map[string]*InterfaceInfo{
					"eth1": {
						Name: "eth1",
						Routes: []RouteInfo{
							{
								Dst: net.IPNet{IP: net.ParseIP("192.168.0.4"), Mask: net.CIDRMask(ipv4FullMask, ipv4Bits)},
							},
						},
					},
				},
			},
			wantErr: false,
		},
	}

	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			require.Len(t, tt.ep.SecondaryInterfaces, 1)
			if tt.wantErr {
				require.Error(t, tt.client.DeleteEndpoints(tt.ep))
				require.Len(t, tt.ep.SecondaryInterfaces, 1)
			} else {
				require.Nil(t, tt.client.DeleteEndpoints(tt.ep))
				require.Len(t, tt.ep.SecondaryInterfaces, 0)
			}
		})
	}
}

func TestSecondaryConfigureContainerInterfacesAndRoutes(t *testing.T) {
	nl := netlink.NewMockNetlink(false, "")
	plc := platform.NewMockExecClient(false)

	tests := []struct {
		name       string
		client     *SecondaryEndpointClient
		epInfo     *EndpointInfo
		wantErr    bool
		wantErrMsg string
	}{
		{
			name: "Configure Interface and routes happy path",
			client: &SecondaryEndpointClient{
				netlink:        netlink.NewMockNetlink(false, ""),
				plClient:       platform.NewMockExecClient(false),
				netUtilsClient: networkutils.NewNetworkUtils(nl, plc),
				netioshim:      netio.NewMockNetIO(false, 0),
				dhcpClient:     &mockDHCP{},
				ep:             &endpoint{SecondaryInterfaces: map[string]*InterfaceInfo{"eth1": {Name: "eth1"}}},
			},
			epInfo: &EndpointInfo{
				IfName: "eth1",
				IPAddresses: []net.IPNet{
					{
						IP:   net.ParseIP("192.168.0.4"),
						Mask: net.CIDRMask(subnetv4Mask, ipv4Bits),
					},
				},
				Routes: []RouteInfo{
					{
						Dst: net.IPNet{IP: net.ParseIP("192.168.0.4"), Mask: net.CIDRMask(ipv4FullMask, ipv4Bits)},
					},
				},
			},
			wantErr: false,
		},
		{
			name: "Configure Interface and routes assign ip fail",
			client: &SecondaryEndpointClient{
				netlink:        netlink.NewMockNetlink(false, ""),
				plClient:       platform.NewMockExecClient(false),
				netUtilsClient: networkutils.NewNetworkUtils(netlink.NewMockNetlink(true, ""), plc),
				netioshim:      netio.NewMockNetIO(false, 0),
				dhcpClient:     &mockDHCP{},
				ep:             &endpoint{SecondaryInterfaces: map[string]*InterfaceInfo{"eth1": {Name: "eth1"}}},
			},
			epInfo: &EndpointInfo{
				IfName: "eth1",
				IPAddresses: []net.IPNet{
					{
						IP:   net.ParseIP("192.168.0.4"),
						Mask: net.CIDRMask(subnetv4Mask, ipv4Bits),
					},
				},
			},
			wantErr:    true,
			wantErrMsg: "",
		},
		{
			name: "Configure Interface and routes add routes fail",
			client: &SecondaryEndpointClient{
				netlink:        netlink.NewMockNetlink(false, ""),
				plClient:       platform.NewMockExecClient(false),
				netUtilsClient: networkutils.NewNetworkUtils(nl, plc),
				netioshim:      netio.NewMockNetIO(true, 1),
				dhcpClient:     &mockDHCP{},
				ep:             &endpoint{SecondaryInterfaces: map[string]*InterfaceInfo{"eth1": {Name: "eth1"}}},
			},
			epInfo: &EndpointInfo{
				IfName: "eth1",
				IPAddresses: []net.IPNet{
					{
						IP:   net.ParseIP("192.168.0.4"),
						Mask: net.CIDRMask(subnetv4Mask, ipv4Bits),
					},
				},
				Routes: []RouteInfo{
					{
						Dst: net.IPNet{IP: net.ParseIP("192.168.0.4"), Mask: net.CIDRMask(ipv4FullMask, ipv4Bits)},
					},
				},
			},
			wantErr:    true,
			wantErrMsg: netio.ErrMockNetIOFail.Error(),
		},
		{
			name: "Configure Interface and routes add routes invalid interface name",
			client: &SecondaryEndpointClient{
				netlink:        netlink.NewMockNetlink(false, ""),
				plClient:       platform.NewMockExecClient(false),
				netUtilsClient: networkutils.NewNetworkUtils(nl, plc),
				netioshim:      netio.NewMockNetIO(false, 0),
				dhcpClient:     &mockDHCP{},
				ep:             &endpoint{SecondaryInterfaces: map[string]*InterfaceInfo{"eth1": {Name: "eth1"}}},
			},
			epInfo: &EndpointInfo{
				IfName: "eth2",
				IPAddresses: []net.IPNet{
					{
						IP:   net.ParseIP("192.168.0.4"),
						Mask: net.CIDRMask(subnetv4Mask, ipv4Bits),
					},
				},
			},
			wantErr:    true,
			wantErrMsg: "SecondaryEndpointClient Error: eth2 does not exist",
		},
		{
			name: "Configure Interface and routes add routes fail when no routes are provided",
			client: &SecondaryEndpointClient{
				netlink:        netlink.NewMockNetlink(false, ""),
				plClient:       platform.NewMockExecClient(false),
				netUtilsClient: networkutils.NewNetworkUtils(nl, plc),
				netioshim:      netio.NewMockNetIO(false, 0),
				dhcpClient:     &mockDHCP{},
				ep:             &endpoint{SecondaryInterfaces: map[string]*InterfaceInfo{"eth1": {Name: "eth1"}}},
			},
			epInfo: &EndpointInfo{
				IfName: "eth1",
			},
			wantErr:    true,
			wantErrMsg: "SecondaryEndpointClient Error: routes expected for eth1",
		},
		{
			name: "Configure Interface and routes DHCP discover fail",
			client: &SecondaryEndpointClient{
				netlink:        netlink.NewMockNetlink(false, ""),
				plClient:       platform.NewMockExecClient(false),
				netUtilsClient: networkutils.NewNetworkUtils(nl, plc),
				netioshim:      netio.NewMockNetIO(false, 0),
				dhcpClient:     &mockDHCPFail{},
				ep:             &endpoint{SecondaryInterfaces: map[string]*InterfaceInfo{"eth1": {Name: "eth1"}}},
			},
			epInfo: &EndpointInfo{
				IfName: "eth1",
				IPAddresses: []net.IPNet{
					{
						IP:   net.ParseIP("192.168.0.4"),
						Mask: net.CIDRMask(subnetv4Mask, ipv4Bits),
					},
				},
				Routes: []RouteInfo{
					{
						Dst: net.IPNet{IP: net.ParseIP("192.168.0.4"), Mask: net.CIDRMask(ipv4FullMask, ipv4Bits)},
					},
				},
			},
			wantErr:    true,
			wantErrMsg: NetworkNotReadyErrorMsg,
		},
		{
			name: "Configure Interface and routes DHCP discover recovers after transient failures",
			client: &SecondaryEndpointClient{
				netlink:        netlink.NewMockNetlink(false, ""),
				plClient:       platform.NewMockExecClient(false),
				netUtilsClient: networkutils.NewNetworkUtils(nl, plc),
				netioshim:      netio.NewMockNetIO(false, 0),
				dhcpClient:     &mockDHCPFailThenSucceed{failures: dhcpDiscoverAttempts - 1},
				ep:             &endpoint{SecondaryInterfaces: map[string]*InterfaceInfo{"eth1": {Name: "eth1"}}},
			},
			epInfo: &EndpointInfo{
				IfName: "eth1",
				IPAddresses: []net.IPNet{
					{
						IP:   net.ParseIP("192.168.0.4"),
						Mask: net.CIDRMask(subnetv4Mask, ipv4Bits),
					},
				},
				Routes: []RouteInfo{
					{
						Dst: net.IPNet{IP: net.ParseIP("192.168.0.4"), Mask: net.CIDRMask(ipv4FullMask, ipv4Bits)},
					},
				},
			},
			wantErr: false,
		},
	}

	// shorten retry backoff so the failure/recovery cases don't slow the suite
	oldDelay := dhcpDiscoverRetryDelay
	dhcpDiscoverRetryDelay = 0
	defer func() { dhcpDiscoverRetryDelay = oldDelay }()

	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			err := tt.client.ConfigureContainerInterfacesAndRoutes(tt.epInfo)
			if tt.wantErr {
				require.Error(t, err)
				require.Contains(t, err.Error(), tt.wantErrMsg, "Expected:%v actual:%v", tt.wantErrMsg, err.Error())
			} else {
				require.NoError(t, err)
			}
		})
	}
}
