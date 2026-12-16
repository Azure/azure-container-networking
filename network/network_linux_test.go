package network

import (
	"net"
	"testing"

	"github.com/Azure/azure-container-networking/iptables"
	"github.com/Azure/azure-container-networking/netio"
	"github.com/Azure/azure-container-networking/netlink"
	"github.com/Azure/azure-container-networking/platform"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDNSCommandsUseSeparateArguments(t *testing.T) {
	tests := []struct {
		version string
		binary  string
		want    [][]string
	}{
		{Ubuntu22, "resolvectl", [][]string{
			{"--", "status", "az-br0"},
			{"--", "dns", "az-br0", "192.0.2.1", "192.0.2.2"},
			{"--", "domain", "az-br0", "example.test", "~internal.test"},
		}},
		{"20.04", "systemd-resolve", [][]string{
			{"--status", "--", "az-br0"},
			{"--interface", "az-br0", "--set-dns", "192.0.2.1", "--set-dns", "192.0.2.2"},
			{"--interface", "az-br0", "--set-domain", "example.test", "--set-domain", "~internal.test"},
		}},
	}
	for _, tt := range tests {
		t.Run(tt.version, func(t *testing.T) {
			exec := platform.NewMockExecClient(false)
			exec.SetExecRawCommand(func(cmd string) (string, error) {
				require.Equal(t, "lsb_release -rs", cmd)
				return tt.version, nil
			})
			var calls [][]string
			exec.SetExecCommand(func(cmd string, args ...string) (string, error) {
				require.Equal(t, tt.binary, cmd)
				calls = append(calls, args)
				return "", nil
			})
			nm := &networkManager{plClient: exec}
			_, err := nm.ifNameStatus("az-br0")
			require.NoError(t, err)
			require.NoError(t, nm.applyDNSConfig(&externalInterface{DNSInfo: DNSInfo{
				Servers: []string{"192.0.2.1", "192.0.2.2"},
				Suffix:  "example.test ~internal.test",
			}}, "az-br0"))
			require.Equal(t, tt.want, calls)
		})
	}
}

// mockIPTablesClientWithRunCmd extends mock to track RunCmd calls.
type mockIPTablesClientWithRunCmd struct {
	mockIPTablesClient
	runCmdCalls []string
}

func (c *mockIPTablesClientWithRunCmd) RunCmd(version, params string) error {
	c.runCmdCalls = append(c.runCmdCalls, version+" "+params)
	return nil
}

func TestHandleCommonOptions_AppliesRoutes(t *testing.T) {
	routeCalled := false
	nl := netlink.NewMockNetlink(false, "")
	nl.SetAddRouteValidationFn(func(_ *netlink.Route) error {
		routeCalled = true
		return nil
	})

	nm := &networkManager{
		netlink:        nl,
		netio:          netio.NewMockNetIO(false, 0),
		iptablesClient: &mockIPTablesClient{},
	}

	nwInfo := &EndpointInfo{
		Options: map[string]interface{}{
			RoutesKey: []RouteInfo{
				{
					Dst: net.IPNet{IP: net.ParseIP("10.1.0.0"), Mask: net.CIDRMask(16, 32)},
					Gw:  net.ParseIP("10.0.0.1"),
				},
			},
		},
	}

	err := nm.handleCommonOptions("eth0", nwInfo)
	require.NoError(t, err)
	assert.True(t, routeCalled, "expected route to be added when RoutesKey is present in options")
}

func TestHandleCommonOptions_AppliesIPTables(t *testing.T) {
	iptc := &mockIPTablesClientWithRunCmd{}

	nm := &networkManager{
		netlink:        netlink.NewMockNetlink(false, ""),
		netio:          netio.NewMockNetIO(false, 0),
		iptablesClient: iptc,
	}

	nwInfo := &EndpointInfo{
		Options: map[string]interface{}{
			IPTablesKey: []iptables.IPTableEntry{
				{Version: iptables.V4, Params: "-A FORWARD -j ACCEPT"},
			},
		},
	}

	err := nm.handleCommonOptions("eth0", nwInfo)
	require.NoError(t, err)
	assert.NotEmpty(t, iptc.runCmdCalls, "expected iptables RunCmd to be called when IPTablesKey is present")
}

func TestHandleCommonOptions_NoOptionsNoError(t *testing.T) {
	nm := &networkManager{
		netlink:        netlink.NewMockNetlink(false, ""),
		netio:          netio.NewMockNetIO(false, 0),
		iptablesClient: &mockIPTablesClient{},
	}

	nwInfo := &EndpointInfo{
		Options: map[string]interface{}{},
	}

	err := nm.handleCommonOptions("eth0", nwInfo)
	require.NoError(t, err)
}

func TestHandleCommonOptions_NilOptionsNoError(t *testing.T) {
	nm := &networkManager{
		netlink:        netlink.NewMockNetlink(false, ""),
		netio:          netio.NewMockNetIO(false, 0),
		iptablesClient: &mockIPTablesClient{},
	}

	nwInfo := &EndpointInfo{
		Options: nil,
	}

	err := nm.handleCommonOptions("eth0", nwInfo)
	require.NoError(t, err)
}
