package networkcontainers

import (
	"testing"

	"github.com/Azure/azure-container-networking/cns"
	"github.com/Azure/azure-container-networking/log"
	"github.com/stretchr/testify/require"
)

func TestLoopbackArgs(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct{ name, adapter, operation, gateway string }{
		{"host", "LoopbackAdapterHostNCConnectivity", "CREATE", ""},
		{"WebApps", "Swift_f47ac10b-58cc-0372-8567-0e02b2c3d479", "UPDATE", "10.0.0.1"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			cfg := cns.IPConfiguration{
				IPSubnet:         cns.IPSubnet{IPAddress: "10.0.0.7", PrefixLength: 25},
				GatewayIPAddress: tt.gateway,
			}
			args, err := loopbackArgs(tt.adapter, cfg, tt.operation)
			require.NoError(t, err)
			require.Equal(t, []string{
				"/logpath", log.GetLogDirectory(), "/name", tt.adapter, "/operation", tt.operation,
				"/ip", "10.0.0.7", "/netmask", "255.255.255.128", "/gateway", tt.gateway,
				"/weakhostsend", "true", "/weakhostreceive", "true",
			}, args)
		})
	}
}

func TestLoopbackArgsRejectInvalidIPv4(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name, address, gateway string
		bits                   uint8
	}{
		{"address", "not-an-ip", "10.0.0.1", 24},
		{"family", "2001:db8::1", "", 24},
		{"prefix", "10.0.0.7", "10.0.0.1", 33},
		{"gateway", "10.0.0.7", "not-an-ip", 24},
	} {
		t.Run(tt.name, func(t *testing.T) {
			cfg := cns.IPConfiguration{
				IPSubnet:         cns.IPSubnet{IPAddress: tt.address, PrefixLength: tt.bits},
				GatewayIPAddress: tt.gateway,
			}
			args, err := loopbackArgs("LoopbackAdapterHostNCConnectivity", cfg, "CREATE")
			require.ErrorIs(t, err, cns.ErrInvalidIP)
			require.Nil(t, args)
		})
	}
}
