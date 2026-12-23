package network

import (
	"testing"

	"github.com/Azure/azure-container-networking/platform"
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
			var calls [][]string
			exec.SetExecCommand(func(cmd string, args ...string) (string, error) {
				if cmd == "lsb_release" {
					require.Equal(t, []string{"-rs"}, args)
					return tt.version, nil
				}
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
