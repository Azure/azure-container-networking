package configuration

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/Azure/azure-container-networking/common"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestGetConfigFilePath(t *testing.T) {
	execpath, _ := common.GetExecutableDirectory()

	t.Setenv(EnvCNSConfig, "   ")
	f, err := getConfigFilePath("")
	assert.NoError(t, err)
	assert.Equal(t, filepath.Join(execpath, defaultConfigName), f)
	require.NoError(t, os.Unsetenv(EnvCNSConfig))
	f, err = getConfigFilePath("")
	require.NoError(t, err)
	assert.Equal(t, filepath.Join(execpath, defaultConfigName), f)

	// env set
	t.Setenv(EnvCNSConfig, "test.cfg")
	f, err = getConfigFilePath("  ")
	assert.NoError(t, err)
	assert.Equal(t, "test.cfg", f)

	// test with cmdline config path
	f, err = getConfigFilePath(" /var/lib/cns_config.json ")
	assert.NoError(t, err)
	assert.Equal(t, " /var/lib/cns_config.json ", f)
}

func TestReadConfigIgnoresRetiredEndpointSettings(t *testing.T) {
	path := filepath.Join(t.TempDir(), "cns_config.json")
	const oldConfig = `{"ChannelMode":"CRD","ManageEndpointState":false,"InitializeFromCNI":true,"EnableStateMigration":true}`
	require.NoError(t, os.WriteFile(path, []byte(oldConfig), 0o600))
	got, err := readConfigFromFile(path)
	require.NoError(t, err)
	require.Equal(t, &CNSConfig{ChannelMode: "CRD"}, got)
}

func TestReadConfigFromFile(t *testing.T) {
	tests := []struct {
		name    string
		path    string
		want    *CNSConfig
		wantErr bool
	}{
		{
			name:    "not found",
			path:    "/dne",
			want:    nil,
			wantErr: true,
		},
		{
			name:    "malformed json",
			path:    "testdata/bad.txt",
			want:    nil,
			wantErr: true,
		},
		{
			name: "full config",
			path: "testdata/good.json",
			want: &CNSConfig{
				ChannelMode:                  "Direct",
				EnableHomeAZ:                 true,
				EnableHomeAZMultitenancy:     true,
				EnableIPv6Multitenancy:       true,
				EnableOverlayBlackholeRoutes: true,
				EnablePprof:                  true,
				EnableSwiftV1DualStack:       true,
				ManagedSettings: ManagedSettings{
					PrivateEndpoint:           "abc",
					InfrastructureNetworkID:   "abc",
					NodeID:                    "abc",
					NodeSyncIntervalInSeconds: 30,
				},
				MetricsBindAddress:          ":9091",
				SyncHostNCTimeoutMs:         5,
				SyncHostNCVersionIntervalMs: 5,
				TLSCertificatePath:          "/test",
				TLSEndpoint:                 "0.0.0.0",
				TLSPort:                     "10091",
				TLSSubjectName:              "subj",
				TelemetrySettings: TelemetrySettings{
					DebugMode:                    true,
					DisableAll:                   true,
					DisableEvent:                 true,
					DisableMetadataRefreshThread: true,
					DisableMetric:                true,
					DisableTrace:                 true,
					HeartBeatIntervalInMins:      30,
					RefreshIntervalInSecs:        15,
					SnapshotIntervalInMins:       60,
					ConfigSnapshotIntervalInMins: 60,
					TelemetryBatchIntervalInSecs: 15,
					TelemetryBatchSizeBytes:      16384,
					AppInsightsConnectionString:  "",
				},
				AZRSettings: AZRSettings{
					PopulateHomeAzCacheRetryIntervalSecs: 60,
				},
				UseHTTPS:      true,
				UseMTLS:       true,
				WireserverIP:  "168.63.129.16",
				MinTLSVersion: "TLS 1.3",
			},
			wantErr: false,
		},
	}
	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			got, err := readConfigFromFile(tt.path)
			if tt.wantErr {
				require.Error(t, err)
				return
			}
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestReadTLSCAFilePath(t *testing.T) {
	for _, test := range []struct {
		name   string
		config string
		want   string
	}{
		{name: "omitted", config: `{}`},
		{name: "empty", config: `{"TLSCAFilePath": ""}`},
		{name: "configured", config: `{"TLSCAFilePath": "/test/ca.pem"}`, want: "/test/ca.pem"},
	} {
		t.Run(test.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), defaultConfigName)
			require.NoError(t, os.WriteFile(path, []byte(test.config), 0o600))
			config, err := readConfigFromFile(path)
			require.NoError(t, err)
			require.Equal(t, test.want, config.TLSCAFilePath)
			SetCNSConfigDefaults(config)
			require.Equal(t, test.want, config.TLSCAFilePath)
		})
	}
}

func TestReadTLSBindAddress(t *testing.T) {
	for _, test := range []struct {
		name   string
		config string
		want   string
	}{
		{name: "address absent", config: `{}`},
		{name: "address empty", config: `{"TLSBindAddress": ""}`},
		{name: "IPv4 address", config: `{"TLSBindAddress": "10.0.0.4"}`, want: "10.0.0.4"},
		{name: "IPv6 address", config: `{"TLSBindAddress": "::1"}`, want: "::1"},
	} {
		t.Run(test.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), defaultConfigName)
			require.NoError(t, os.WriteFile(path, []byte(test.config), 0o600))
			config, err := readConfigFromFile(path)
			require.NoError(t, err)
			require.Equal(t, test.want, config.TLSBindAddress)
			SetCNSConfigDefaults(config)
			require.Equal(t, test.want, config.TLSBindAddress)
			require.False(t, config.UseHTTPS)
		})
	}
}

func TestReadIPv6MultitenancyFlag(t *testing.T) {
	for _, tt := range []struct {
		name    string
		config  string
		enabled bool
	}{
		{name: "omitted", config: `{}`},
		{name: "disabled", config: `{"EnableIPv6Multitenancy": false}`},
		{name: "enabled", config: `{"EnableIPv6Multitenancy": true}`, enabled: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), defaultConfigName)
			require.NoError(t, os.WriteFile(path, []byte(tt.config), 0o600))
			config, err := readConfigFromFile(path)
			require.NoError(t, err)
			require.Equal(t, tt.enabled, config.EnableIPv6Multitenancy)
			SetCNSConfigDefaults(config)
			require.Equal(t, tt.enabled, config.EnableIPv6Multitenancy)
		})
	}
}

func TestSetTelemetrySettingDefaults(t *testing.T) {
	tests := []struct {
		name string
		in   TelemetrySettings
		want TelemetrySettings
	}{
		{
			name: "set defaults",
			in:   TelemetrySettings{},
			want: TelemetrySettings{
				RefreshIntervalInSecs:        15,
				TelemetryBatchIntervalInSecs: 30,
				TelemetryBatchSizeBytes:      32768,
				HeartBeatIntervalInMins:      30,
				SnapshotIntervalInMins:       60,
			},
		},
		{
			name: "don't override set values",
			in: TelemetrySettings{
				RefreshIntervalInSecs:        3,
				TelemetryBatchIntervalInSecs: 4,
				TelemetryBatchSizeBytes:      5,
				HeartBeatIntervalInMins:      6,
				SnapshotIntervalInMins:       7,
			},
			want: TelemetrySettings{
				RefreshIntervalInSecs:        3,
				TelemetryBatchIntervalInSecs: 4,
				TelemetryBatchSizeBytes:      5,
				HeartBeatIntervalInMins:      6,
				SnapshotIntervalInMins:       7,
			},
		},
	}
	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			setTelemetrySettingDefaults(&tt.in)
			assert.Equal(t, tt.want, tt.in)
		})
	}
}

func Test_setManagedSettingDefaults(t *testing.T) {
	tests := []struct {
		name string
		in   ManagedSettings
		want ManagedSettings
	}{
		{
			name: "set defaults",
			in:   ManagedSettings{},
			want: ManagedSettings{
				NodeSyncIntervalInSeconds: 30,
			},
		},
		{
			name: "don't override set values",
			in: ManagedSettings{
				NodeSyncIntervalInSeconds: 5,
			},
			want: ManagedSettings{
				NodeSyncIntervalInSeconds: 5,
			},
		},
	}
	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			setManagedSettingDefaults(&tt.in)
			assert.Equal(t, tt.want, tt.in)
		})
	}
}

func TestSetCNSConfigDefaults(t *testing.T) {
	tests := []struct {
		name string
		in   CNSConfig
		want CNSConfig
	}{
		{
			name: "unset defaults",
			in:   CNSConfig{},
			want: CNSConfig{
				ChannelMode: "Direct",
				ManagedSettings: ManagedSettings{
					NodeSyncIntervalInSeconds: 30,
				},
				MetricsBindAddress:          ":9090",
				SyncHostNCTimeoutMs:         500,
				SyncHostNCVersionIntervalMs: 1000,
				IPv6PrefixClamp:             120,
				TelemetrySettings: TelemetrySettings{
					TelemetryBatchSizeBytes:      32768,
					TelemetryBatchIntervalInSecs: 30,
					HeartBeatIntervalInMins:      30,
					RefreshIntervalInSecs:        15,
					SnapshotIntervalInMins:       60,
				},
				KeyVaultSettings: KeyVaultSettings{
					RefreshIntervalInHrs: 12,
				},
				AZRSettings: AZRSettings{
					PopulateHomeAzCacheRetryIntervalSecs: 60,
				},
				WireserverIP:       "168.63.129.16",
				AsyncPodDeletePath: "/var/run/azure-vnet/deleteIDs",
				GRPCSettings: GRPCSettings{
					Enable:    false,
					IPAddress: "localhost",
					Port:      8080,
				},
				MinTLSVersion:             "TLS 1.2",
				MtlsClientCertSubjectName: "",
			},
		},
		{
			name: "don't overwrite set values",
			in: CNSConfig{
				ChannelMode:                  "Other",
				EnableOverlayBlackholeRoutes: true,
				ManagedSettings: ManagedSettings{
					NodeSyncIntervalInSeconds: 1,
				},
				MetricsBindAddress:          ":9091",
				SyncHostNCTimeoutMs:         5,
				SyncHostNCVersionIntervalMs: 1,
				IPv6PrefixClamp:             120,
				TelemetrySettings: TelemetrySettings{
					TelemetryBatchSizeBytes:      3,
					TelemetryBatchIntervalInSecs: 3,
					HeartBeatIntervalInMins:      3,
					RefreshIntervalInSecs:        1,
					SnapshotIntervalInMins:       6,
				},
				KeyVaultSettings: KeyVaultSettings{
					RefreshIntervalInHrs: 3,
				},
				AZRSettings: AZRSettings{
					PopulateHomeAzCacheRetryIntervalSecs: 10,
				},
				GRPCSettings: GRPCSettings{
					Enable:    false,
					IPAddress: "192.168.1.1",
					Port:      9090,
				},
				MinTLSVersion:             "TLS 1.3",
				MtlsClientCertSubjectName: "example.com",
			},
			want: CNSConfig{
				ChannelMode:                  "Other",
				EnableOverlayBlackholeRoutes: true,
				ManagedSettings: ManagedSettings{
					NodeSyncIntervalInSeconds: 1,
				},
				MetricsBindAddress:          ":9091",
				SyncHostNCTimeoutMs:         5,
				SyncHostNCVersionIntervalMs: 1,
				IPv6PrefixClamp:             120,
				TelemetrySettings: TelemetrySettings{
					TelemetryBatchSizeBytes:      3,
					TelemetryBatchIntervalInSecs: 3,
					HeartBeatIntervalInMins:      3,
					RefreshIntervalInSecs:        1,
					SnapshotIntervalInMins:       6,
				},
				KeyVaultSettings: KeyVaultSettings{
					RefreshIntervalInHrs: 3,
				},
				AZRSettings: AZRSettings{
					PopulateHomeAzCacheRetryIntervalSecs: 10,
				},
				WireserverIP:       "168.63.129.16",
				AsyncPodDeletePath: "/var/run/azure-vnet/deleteIDs",
				GRPCSettings: GRPCSettings{
					Enable:    false,
					IPAddress: "192.168.1.1",
					Port:      9090,
				},
				MinTLSVersion:             "TLS 1.3",
				MtlsClientCertSubjectName: "example.com",
			},
		},
	}
	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			SetCNSConfigDefaults(&tt.in)
			assert.Equal(t, tt.want, tt.in)
		})
	}
}
