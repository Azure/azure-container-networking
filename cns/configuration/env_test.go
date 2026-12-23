package configuration

import (
	"encoding/json"
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestIPAMMTLSFlags(t *testing.T) {
	for _, tt := range []struct {
		name, generate, enforce                              string
		socket, conflist, wantGenerate, wantEnforce, wantErr bool
	}{
		{name: "defaults"},
		{name: "prepare without socket", generate: "true", wantGenerate: true},
		{name: "enforce only", enforce: "true", socket: true, conflist: true, wantEnforce: true},
		{name: "both", generate: "true", enforce: "true", socket: true, conflist: true, wantGenerate: true, wantEnforce: true},
		{name: "no socket", enforce: "true", conflist: true, wantErr: true},
		{name: "no conflist", enforce: "true", socket: true, wantErr: true},
		{name: "invalid generation", generate: "bad", wantErr: true},
		{name: "invalid enforcement", enforce: "bad", wantErr: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			for key, value := range map[string]string{EnvIPAMGenerateMTLSCerts: tt.generate, EnvIPAMEnforceMTLS: tt.enforce} {
				t.Setenv(key, value)
				if value == "" {
					require.NoError(t, os.Unsetenv(key))
				}
			}
			generate, enforce, err := IPAMMTLSFlags(tt.socket, tt.conflist)
			if tt.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tt.wantGenerate, generate)
			require.Equal(t, tt.wantEnforce, enforce)
		})
	}
}

func TestIPAMTLSIndependentOfDNC(t *testing.T) {
	var config CNSConfig
	require.NoError(t, json.Unmarshal([]byte(`{
		"UseMTLS":true, "TLSCertificatePath":"/dnc.pem", "KeyVaultSettings":{"CertificateName":"dnc"},
		"IPAMTLS":{"TLSCertificatePath":"/server.pem","TLSClientCertificatePath":"/client.pem","TLSCAFilePath":"/ca.pem"}
	}`), &config))
	require.True(t, config.UseMTLS)
	require.Equal(t, "/dnc.pem", config.TLSCertificatePath)
	require.Equal(t, "dnc", config.KeyVaultSettings.CertificateName)
	require.Equal(t, "/server.pem", config.IPAMTLS.TLSCertificatePath)
	require.Equal(t, "/client.pem", config.IPAMTLS.TLSClientCertificatePath)
	require.Equal(t, "/ca.pem", config.IPAMTLS.TLSCAFilePath)
}

func TestIPAMUnixSocketEnabled(t *testing.T) {
	for _, tt := range []struct {
		name       string
		configured bool
		override   string
		set        bool
		want       bool
		wantErr    bool
	}{
		{name: "disabled in file"},
		{name: "enabled in file", configured: true, want: true},
		{name: "enable for pod", override: "true", set: true, want: true},
		{name: "disable for pod", configured: true, override: "false", set: true},
		{name: "invalid override", override: "invalid", set: true, wantErr: true},
		{name: "empty override", set: true, wantErr: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv(EnvIPAMUnixSocket, tt.override)
			if !tt.set {
				require.NoError(t, os.Unsetenv(EnvIPAMUnixSocket))
			}
			enabled, err := IPAMUnixSocketEnabled(tt.configured)
			if tt.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tt.want, enabled)
		})
	}
}

func TestNodeName(t *testing.T) {
	_, err := NodeName()
	require.Error(t, err)
	require.ErrorIs(t, err, ErrNodeNameUnset)
	os.Setenv(EnvNodeName, "test")
	name, err := NodeName()
	assert.NoError(t, err)
	assert.Equal(t, "test", name)
}

func TestPodCIDRs(t *testing.T) {
	_, err := PodCIDRs()
	require.Error(t, err)
	require.ErrorIs(t, err, ErrPodCIDRsUnset)
	os.Setenv(EnvPodCIDRs, "test")
	cidr, err := PodCIDRs()
	assert.NoError(t, err)
	assert.Equal(t, "test", cidr)
}

func TestServiceCIDRs(t *testing.T) {
	_, err := ServiceCIDRs()
	require.Error(t, err)
	require.ErrorIs(t, err, ErrServiceCIDRsUnset)
	os.Setenv(EnvServiceCIDRs, "test")
	cidr, err := ServiceCIDRs()
	assert.NoError(t, err)
	assert.Equal(t, "test", cidr)
}

func TestInfraVNETCIDRs(t *testing.T) {
	_, err := InfraVNETCIDRs()
	require.Error(t, err)
	require.ErrorIs(t, err, ErrInfraVNETCIDRsUnset)
	os.Setenv(EnvInfraVNETCIDRs, "test")
	cidr, err := InfraVNETCIDRs()
	assert.NoError(t, err)
	assert.Equal(t, "test", cidr)
}
