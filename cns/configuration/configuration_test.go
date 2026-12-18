package configuration

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Azure/azure-container-networking/cns"
	"github.com/Azure/azure-container-networking/common"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPersistentStateManifestDefaultsRemainDark(t *testing.T) {
	repositoryRoot := filepath.Clean(filepath.Join("..", ".."))
	root, err := os.OpenRoot(repositoryRoot)
	require.NoError(t, err)
	t.Cleanup(func() { require.NoError(t, root.Close()) })
	required := []string{
		`"EnableBoltStateStore": false`,
		`"EnablePersistentStateDebug": false`,
		`"StateStoreBackend": "json"`,
		`"StateStoreMode": "normal"`,
	}
	found := 0
	err = filepath.WalkDir(repositoryRoot, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return fmt.Errorf("walking persistent state manifests: %w", walkErr)
		}
		if entry.IsDir() || (filepath.Ext(path) != ".json" && filepath.Ext(path) != ".yaml" && filepath.Ext(path) != ".yml") {
			return nil
		}
		relativePath, relativeErr := filepath.Rel(repositoryRoot, path)
		if relativeErr != nil {
			return fmt.Errorf("resolving persistent state manifest path: %w", relativeErr)
		}
		contents, readErr := root.ReadFile(relativePath)
		if readErr != nil {
			return fmt.Errorf("reading persistent state manifest %q: %w", relativePath, readErr)
		}
		text := string(contents)
		if !strings.Contains(text, `"EnableBoltStateStore"`) {
			return nil
		}
		found++
		for _, value := range required {
			assert.Contains(t, text, value, "%s must explicitly preserve dark persistent-state defaults", path)
		}
		assert.NotContains(t, text, `"EnableBoltStateStore": true`, path)
		assert.NotContains(t, text, `"StateStoreBackend": "bolt"`, path)
		return nil
	})
	require.NoError(t, err)
	require.Equal(t, 18, found)
}

func TestGetConfigFilePath(t *testing.T) {
	execpath, _ := common.GetExecutableDirectory()

	// env unset
	f, err := getConfigFilePath("")
	assert.NoError(t, err)
	assert.Equal(t, filepath.Join(execpath, defaultConfigName), f)

	// env set
	os.Setenv(EnvCNSConfig, "test.cfg")
	f, err = getConfigFilePath("")
	assert.NoError(t, err)
	assert.Equal(t, "test.cfg", f)

	// test with cmdline config path
	f, err = getConfigFilePath("/var/lib/cns_config.json")
	assert.NoError(t, err)
	assert.Equal(t, "/var/lib/cns_config.json", f)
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
				InitializeFromCNI:            true,
				EnableHomeAZ:                 true,
				EnableHomeAZMultitenancy:     true,
				EnableIPv6Multitenancy:       true,
				EnableOverlayBlackholeRoutes: true,
				EnablePprof:                  true,
				EnableSubnetScarcity:         true,
				EnableSwiftV1DualStack:       true,
				StateStoreBackend:            StateStoreBackendJSON,
				StateStoreMode:               StateStoreModeNormal,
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
				ChannelMode:       "Direct",
				StateStoreBackend: StateStoreBackendJSON,
				StateStoreMode:    StateStoreModeNormal,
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
				EnableBoltStateStore:         true,
				EnableOverlayBlackholeRoutes: true,
				StateStoreBackend:            StateStoreBackendBolt,
				StateStoreMode:               StateStoreModeRollbackToJSON,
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
				EnableBoltStateStore:         true,
				EnableOverlayBlackholeRoutes: true,
				StateStoreBackend:            StateStoreBackendBolt,
				StateStoreMode:               StateStoreModeRollbackToJSON,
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

func TestCNSConfigValidateStateStore(t *testing.T) {
	boolValues := []bool{false, true}
	channels := []string{cns.CRD, cns.Direct}
	backends := []StateStoreBackend{StateStoreBackendJSON, StateStoreBackendBolt}
	modes := []StateStoreMode{StateStoreModeNormal, StateStoreModeRollbackToJSON}
	for _, channel := range channels {
		for _, enable := range boolValues {
			for _, backend := range backends {
				for _, mode := range modes {
					for _, manage := range boolValues {
						for _, debug := range boolValues {
							for _, migrate := range boolValues {
								for _, initializeFromCNI := range boolValues {
									config := CNSConfig{
										ChannelMode:                channel,
										EnableBoltStateStore:       enable,
										EnablePersistentStateDebug: debug,
										EnableStateMigration:       migrate,
										InitializeFromCNI:          initializeFromCNI,
										ManageEndpointState:        manage,
										StateStoreBackend:          backend,
										StateStoreMode:             mode,
									}
									name := fmt.Sprintf(
										"channel=%s/enable=%t/backend=%s/mode=%s/manage=%t/debug=%t/migrate=%t/from-cni=%t",
										channel,
										enable,
										backend,
										mode,
										manage,
										debug,
										migrate,
										initializeFromCNI,
									)
									t.Run(name, func(t *testing.T) {
										wantErr := expectedStateStoreValidationError(config)
										err := config.ValidateStateStore()
										if wantErr == nil {
											require.NoError(t, err)
											return
										}
										require.ErrorIs(t, err, wantErr)
									})
								}
							}
						}
					}
				}
			}
		}
	}
}

func expectedStateStoreValidationError(config CNSConfig) error {
	if !config.EnableBoltStateStore {
		if config.StateStoreBackend != StateStoreBackendJSON ||
			config.StateStoreMode != StateStoreModeNormal ||
			config.EnablePersistentStateDebug {
			return ErrInvalidStateStoreConfig
		}
		return nil
	}
	if config.ChannelMode != cns.CRD {
		return ErrInvalidStateStoreConfig
	}
	switch {
	case config.StateStoreBackend == StateStoreBackendBolt && config.StateStoreMode == StateStoreModeNormal:
		if !config.ManageEndpointState || config.InitializeFromCNI || config.EnableStateMigration {
			return ErrInvalidStateStoreConfig
		}
		return ErrStateStoreFeatureUnavailable
	case config.StateStoreBackend == StateStoreBackendJSON && config.StateStoreMode == StateStoreModeRollbackToJSON:
		if !config.ManageEndpointState || config.InitializeFromCNI || config.EnableStateMigration || config.EnablePersistentStateDebug {
			return ErrInvalidStateStoreConfig
		}
		return ErrStateStoreFeatureUnavailable
	case config.StateStoreBackend == StateStoreBackendJSON && config.StateStoreMode == StateStoreModeNormal:
		if config.EnablePersistentStateDebug {
			return ErrInvalidStateStoreConfig
		}
		return ErrStateStoreFeatureUnavailable
	default:
		return ErrInvalidStateStoreConfig
	}
}

func TestCNSConfigValidateStateStoreDefaultsAndInvalidEnums(t *testing.T) {
	tests := []struct {
		name    string
		config  CNSConfig
		wantErr error
	}{
		{
			name:   "zero value uses JSON normal",
			config: CNSConfig{},
		},
		{
			name: "enabled with default backend and mode",
			config: CNSConfig{
				ChannelMode:          cns.CRD,
				EnableBoltStateStore: true,
			},
			wantErr: ErrStateStoreFeatureUnavailable,
		},
		{
			name: "enabled with non-CRD channel mode rejected",
			config: CNSConfig{
				ChannelMode:          cns.Direct,
				EnableBoltStateStore: true,
			},
			wantErr: ErrInvalidStateStoreConfig,
		},
		{
			name: "bolt with default mode",
			config: CNSConfig{
				StateStoreBackend: StateStoreBackendBolt,
			},
			wantErr: ErrInvalidStateStoreConfig,
		},
		{
			name: "rollback with default backend",
			config: CNSConfig{
				StateStoreMode: StateStoreModeRollbackToJSON,
			},
			wantErr: ErrInvalidStateStoreConfig,
		},
		{
			name: "invalid backend",
			config: CNSConfig{
				StateStoreBackend: "sqlite",
				StateStoreMode:    StateStoreModeNormal,
			},
			wantErr: ErrInvalidStateStoreConfig,
		},
		{
			name: "invalid mode",
			config: CNSConfig{
				StateStoreBackend: StateStoreBackendJSON,
				StateStoreMode:    "restore",
			},
			wantErr: ErrInvalidStateStoreConfig,
		},
		{
			name: "invalid backend and mode",
			config: CNSConfig{
				StateStoreBackend: "sqlite",
				StateStoreMode:    "restore",
			},
			wantErr: ErrInvalidStateStoreConfig,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.config.ValidateStateStore()
			if tt.wantErr == nil {
				require.NoError(t, err)
				return
			}
			require.ErrorIs(t, err, tt.wantErr)
		})
	}
}

func TestApplyStateStoreEnvOverrides(t *testing.T) {
	t.Run("no overrides keeps config unchanged", func(t *testing.T) {
		cfg := CNSConfig{
			StateStoreBackend: StateStoreBackendJSON,
			StateStoreMode:    StateStoreModeNormal,
		}
		require.NoError(t, ApplyStateStoreEnvOverrides(&cfg))
		assert.False(t, cfg.EnableBoltStateStore)
		assert.Equal(t, StateStoreBackendJSON, cfg.StateStoreBackend)
		assert.Equal(t, StateStoreModeNormal, cfg.StateStoreMode)
	})

	t.Run("valid pod overrides enable Bolt and debug", func(t *testing.T) {
		t.Setenv(EnvEnableBoltStateStore, "true")
		t.Setenv(EnvStateStoreBackend, "bolt")
		t.Setenv(EnvStateStoreMode, "normal")
		t.Setenv(EnvPersistentStateDebug, "true")
		cfg := CNSConfig{
			ChannelMode:         cns.CRD,
			ManageEndpointState: true,
			StateStoreBackend:   StateStoreBackendJSON,
			StateStoreMode:      StateStoreModeNormal,
		}
		require.NoError(t, ApplyStateStoreEnvOverrides(&cfg))
		require.ErrorIs(t, cfg.ValidateStateStore(), ErrStateStoreFeatureUnavailable)
		assert.True(t, cfg.EnableBoltStateStore)
		assert.True(t, cfg.EnablePersistentStateDebug)
		assert.Equal(t, StateStoreBackendBolt, cfg.StateStoreBackend)
		assert.Equal(t, StateStoreModeNormal, cfg.StateStoreMode)
	})

	t.Run("invalid boolean or empty enum fails closed", func(t *testing.T) {
		for _, tt := range []struct {
			key   string
			value string
		}{
			{key: EnvEnableBoltStateStore, value: "not-a-bool"},
			{key: EnvStateStoreBackend, value: "   "},
			{key: EnvStateStoreMode, value: ""},
			{key: EnvPersistentStateDebug, value: "invalid"},
		} {
			t.Run(tt.key, func(t *testing.T) {
				t.Setenv(tt.key, tt.value)
				cfg := CNSConfig{}
				err := ApplyStateStoreEnvOverrides(&cfg)
				require.ErrorIs(t, err, ErrInvalidStateStoreConfig)
			})
		}
	})
}
