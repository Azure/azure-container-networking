// Copyright Microsoft. All rights reserved.
package configuration

import (
	"encoding/json"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/Azure/azure-container-networking/cns"
	"github.com/Azure/azure-container-networking/cns/logger"
	loggerv2 "github.com/Azure/azure-container-networking/cns/logger/v2"
	"github.com/Azure/azure-container-networking/common"
	"github.com/pkg/errors"
)

const (
	// EnvCNSConfig is the CNS_CONFIGURATION_PATH env var key
	EnvCNSConfig      = "CNS_CONFIGURATION_PATH"
	defaultConfigName = "cns_config.json"
)

type StateStoreBackend string

const (
	StateStoreBackendJSON StateStoreBackend = "json"
	StateStoreBackendBolt StateStoreBackend = "bolt"
)

type StateStoreMode string

const (
	StateStoreModeNormal         StateStoreMode = "normal"
	StateStoreModeRollbackToJSON StateStoreMode = "rollback-to-json"
)

var (
	ErrInvalidStateStoreConfig      = errors.New("configuration: invalid state store configuration")
	ErrStateStoreFeatureUnavailable = errors.New("configuration: state store feature selection unavailable")
)

type CNSConfig struct {
	AZRSettings                     AZRSettings
	AsyncPodDeletePath              string
	CNIConflistFilepath             string
	CNIConflistScenario             string
	ChannelMode                     string
	EnableAPIServerHealthPing       bool
	EnableAsyncPodDelete            bool
	EnableBoltStateStore            bool
	EnableCNIConflistGeneration     bool
	EnableCiliumNodePodCIDRs        bool
	EnableHomeAZ                    bool
	EnableHomeAZMultitenancy        bool
	EnableIPAMv2                    bool
	EnableIPv6Multitenancy          bool
	EnableK8sDevicePlugin           bool
	EnableLoggerV2                  bool
	EnableOverlayBlackholeRoutes    bool
	EnablePersistentStateDebug      bool
	EnablePprof                     bool
	EnableStateMigration            bool
	EnableSubnetScarcity            bool
	EnableStaleHNSCleanupOnNCCreate bool
	VFPPendingRetryTimeoutMs        int
	EnableSwiftV1DualStack          bool
	EnableSwiftV2                   bool
	EnableSwiftV2PrefixAllocation   bool
	IPv6PrefixClamp                 int
	InitializeFromCNI               bool
	KeyVaultSettings                KeyVaultSettings
	Logger                          loggerv2.Config
	MSISettings                     MSISettings
	ManageEndpointState             bool
	ManagedSettings                 ManagedSettings
	MellanoxMonitorIntervalSecs     int
	MetricsBindAddress              string
	ProgramSNATIPTables             bool
	StateStoreBackend               StateStoreBackend
	StateStoreMode                  StateStoreMode
	SyncHostNCTimeoutMs             int
	SyncHostNCVersionIntervalMs     int
	TLSCertificatePath              string
	TLSCAFilePath                   string
	TLSEndpoint                     string
	TLSPort                         string
	TLSBindAddress                  string
	TLSSubjectName                  string
	TelemetrySettings               TelemetrySettings
	UseHTTPS                        bool
	UseMTLS                         bool
	WatchPods                       bool `json:"-"`
	WireserverIP                    string
	GRPCSettings                    GRPCSettings
	MinTLSVersion                   string
	MtlsClientCertSubjectName       string
	EnableIPAMUnixSocket            bool
}

func (cnsconfig CNSConfig) ValidateStateStore() error {
	backend := cnsconfig.StateStoreBackend
	if backend == "" {
		backend = StateStoreBackendJSON
	}
	switch backend {
	case StateStoreBackendJSON, StateStoreBackendBolt:
	default:
		return fmt.Errorf("%w: backend %q", ErrInvalidStateStoreConfig, backend)
	}

	mode := cnsconfig.StateStoreMode
	if mode == "" {
		mode = StateStoreModeNormal
	}
	switch mode {
	case StateStoreModeNormal, StateStoreModeRollbackToJSON:
	default:
		return fmt.Errorf("%w: mode %q", ErrInvalidStateStoreConfig, mode)
	}

	if !cnsconfig.EnableBoltStateStore {
		if backend != StateStoreBackendJSON || mode != StateStoreModeNormal || cnsconfig.EnablePersistentStateDebug {
			return fmt.Errorf("%w: Bolt state store master flag is disabled", ErrInvalidStateStoreConfig)
		}
		return nil
	}

	if cnsconfig.ChannelMode != cns.CRD {
		return fmt.Errorf("%w: Bolt state store requires CRD channel mode, got %q", ErrInvalidStateStoreConfig, cnsconfig.ChannelMode)
	}

	switch {
	case backend == StateStoreBackendBolt && mode == StateStoreModeNormal:
		if !cnsconfig.ManageEndpointState {
			return fmt.Errorf("%w: Bolt state store requires CNS-managed endpoint state", ErrInvalidStateStoreConfig)
		}
		if cnsconfig.InitializeFromCNI || cnsconfig.EnableStateMigration {
			return fmt.Errorf("%w: Bolt state store requires CNI ownership migration to complete on JSON first", ErrInvalidStateStoreConfig)
		}
		return fmt.Errorf("%w: backend %q mode %q", ErrStateStoreFeatureUnavailable, backend, mode)
	case backend == StateStoreBackendJSON && mode == StateStoreModeRollbackToJSON:
		if !cnsconfig.ManageEndpointState {
			return fmt.Errorf("%w: Bolt rollback requires CNS-managed endpoint state", ErrInvalidStateStoreConfig)
		}
		if cnsconfig.InitializeFromCNI || cnsconfig.EnableStateMigration {
			return fmt.Errorf("%w: Bolt rollback requires CNI ownership migration to remain disabled", ErrInvalidStateStoreConfig)
		}
		if cnsconfig.EnablePersistentStateDebug {
			return fmt.Errorf("%w: persistent state debug requires normal Bolt mode", ErrInvalidStateStoreConfig)
		}
		return fmt.Errorf("%w: backend %q mode %q", ErrStateStoreFeatureUnavailable, backend, mode)
	case backend == StateStoreBackendJSON && mode == StateStoreModeNormal:
		if cnsconfig.EnablePersistentStateDebug {
			return fmt.Errorf("%w: persistent state debug requires normal Bolt mode", ErrInvalidStateStoreConfig)
		}
		return fmt.Errorf("%w: Bolt state store runtime is not yet wired", ErrStateStoreFeatureUnavailable)
	default:
		return fmt.Errorf("%w: backend %q does not support mode %q", ErrInvalidStateStoreConfig, backend, mode)
	}
}

type TelemetrySettings struct {
	// Flag to disable the telemetry.
	DisableAll bool
	// Flag to Disable sending trace.
	DisableTrace bool
	// Flag to Disable sending metric.
	DisableMetric bool
	// Flag to Disable sending events.
	DisableEvent bool
	// Configure how many bytes can be sent in one call to the data collector
	TelemetryBatchSizeBytes int
	// Configure the maximum delay before sending queued telemetry in milliseconds
	TelemetryBatchIntervalInSecs int
	// Heartbeat interval for sending heartbeat metric
	HeartBeatIntervalInMins int
	// Enable thread for getting metadata from wireserver
	DisableMetadataRefreshThread bool
	// Refresh interval in milliseconds for metadata thread
	RefreshIntervalInSecs int
	// Disable debug logging for telemetry messages
	DebugMode bool
	// Interval for sending snapshot events.
	SnapshotIntervalInMins int
	// Interval for sending config snapshot events.
	ConfigSnapshotIntervalInMins int
	// AppInsightsInstrumentationKey allows the user to override the default appinsights ikey.
	// Used only when AppInsightsConnectionString is empty.
	AppInsightsInstrumentationKey string
	// AppInsightsConnectionString is the connection string for the app insights resource.
	AppInsightsConnectionString string
}

type ManagedSettings struct {
	PrivateEndpoint           string
	InfrastructureNetworkID   string
	NodeID                    string
	NodeSyncIntervalInSeconds int
}

type AZRSettings struct {
	PopulateHomeAzCacheRetryIntervalSecs int
}

type MSISettings struct {
	ResourceID string
}

type KeyVaultSettings struct {
	URL                  string
	CertificateName      string
	RefreshIntervalInHrs int
}

type GRPCSettings struct {
	Enable    bool
	IPAddress string
	Port      uint16
}

func getConfigFilePath(cmdPath string) (string, error) {
	// If config path is set from cmd line, return that.
	if strings.TrimSpace(cmdPath) != "" {
		return cmdPath, nil
	}
	// If config path is set from env, return that.
	if envPath := os.Getenv(EnvCNSConfig); strings.TrimSpace(envPath) != "" {
		return envPath, nil
	}
	// otherwise compose the default config path and return that.
	dir, err := common.GetExecutableDirectory()
	if err != nil {
		return "", errors.Wrap(err, "failed to discover exec dir for config")
	}
	defaultPath := filepath.Join(dir, defaultConfigName)
	return defaultPath, nil
}

// ReadConfig returns a CNS config from file or an error.
func ReadConfig(cmdLineConfigPath string) (*CNSConfig, error) {
	configpath, err := getConfigFilePath(cmdLineConfigPath)
	if err != nil {
		return nil, err
	}
	logger.Printf("[Configuration] Using config path: %s", configpath)
	return readConfigFromFile(configpath)
}

// readConfigFromFile attempts to read the file and unmarshal it in to a CNSConfig.
func readConfigFromFile(f string) (*CNSConfig, error) {
	content, err := os.ReadFile(f)
	if err != nil {
		return nil, errors.Wrapf(err, "failed to read config file %s", f)
	}
	var config CNSConfig
	if err := json.Unmarshal(content, &config); err != nil {
		return nil, errors.Wrap(err, "failed to unmarshal config")
	}
	return &config, nil
}

// set telmetry setting defaults
func setTelemetrySettingDefaults(telemetrySettings *TelemetrySettings) {
	if telemetrySettings.RefreshIntervalInSecs == 0 {
		// set the default refresh interval of metadata thread to 15 seconds
		telemetrySettings.RefreshIntervalInSecs = 15
	}

	if telemetrySettings.TelemetryBatchIntervalInSecs == 0 {
		// set the default AI telemetry batch interval to 30 seconds
		telemetrySettings.TelemetryBatchIntervalInSecs = 30
	}

	if telemetrySettings.TelemetryBatchSizeBytes == 0 {
		// set the default AI telemetry batch size to 32768 bytes
		telemetrySettings.TelemetryBatchSizeBytes = 32768
	}

	if telemetrySettings.HeartBeatIntervalInMins == 0 {
		// set the default Heartbeat interval to 30 minutes
		telemetrySettings.HeartBeatIntervalInMins = 30
	}

	if telemetrySettings.SnapshotIntervalInMins == 0 {
		telemetrySettings.SnapshotIntervalInMins = 60
	}
}

// set managed setting defaults
func setManagedSettingDefaults(managedSettings *ManagedSettings) {
	if managedSettings.NodeSyncIntervalInSeconds == 0 {
		managedSettings.NodeSyncIntervalInSeconds = 30
	}
}

func setAZRSettingsDefaults(azrSettings *AZRSettings) {
	if azrSettings.PopulateHomeAzCacheRetryIntervalSecs == 0 {
		// set the default PopulateHomeAzCache retry interval to 60 seconds
		azrSettings.PopulateHomeAzCacheRetryIntervalSecs = 60
	}
}

func setKeyVaultSettingsDefaults(kvs *KeyVaultSettings) {
	if kvs.RefreshIntervalInHrs == 0 {
		kvs.RefreshIntervalInHrs = 12 //nolint:gomnd // default times
	}
}

// SetCNSConfigDefaults set default values of CNS config if not specified
func SetCNSConfigDefaults(config *CNSConfig) {
	setTelemetrySettingDefaults(&config.TelemetrySettings)
	setManagedSettingDefaults(&config.ManagedSettings)
	setKeyVaultSettingsDefaults(&config.KeyVaultSettings)
	setAZRSettingsDefaults(&config.AZRSettings)

	if config.ChannelMode == "" {
		config.ChannelMode = cns.Direct
	}
	if config.StateStoreBackend == "" {
		config.StateStoreBackend = StateStoreBackendJSON
	}
	if config.StateStoreMode == "" {
		config.StateStoreMode = StateStoreModeNormal
	}
	if config.MetricsBindAddress == "" {
		config.MetricsBindAddress = ":9090"
	}
	if config.SyncHostNCVersionIntervalMs == 0 {
		config.SyncHostNCVersionIntervalMs = 1000 //nolint:gomnd // default times
	}
	if config.SyncHostNCTimeoutMs == 0 {
		config.SyncHostNCTimeoutMs = 500 //nolint:gomnd // default times
	}
	if config.WireserverIP == "" {
		config.WireserverIP = "168.63.129.16"
	}
	if config.AsyncPodDeletePath == "" {
		config.AsyncPodDeletePath = "/var/run/azure-vnet/deleteIDs"
	}
	if config.GRPCSettings.IPAddress == "" {
		config.GRPCSettings.IPAddress = "localhost"
	}
	if config.GRPCSettings.Port == 0 {
		config.GRPCSettings.Port = 8080
	}

	if config.MinTLSVersion == "" {
		config.MinTLSVersion = "TLS 1.2"
	}
	// Validate IPv6PrefixClamp to avoid invalid prefix lengths reaching netip.PrefixFrom.
	// If IPv6PrefixClamp less than 120, large amount of IPs will be generated which could lead to OOM.
	// If IPv6PrefixClamp greater than 128, it's an error in config since max prefix length for IPv6 is 128.
	if config.IPv6PrefixClamp < 120 || config.IPv6PrefixClamp > 128 {
		log.Printf("[configuration] invalid IPv6PrefixClamp value %d; must be between 120 to 128, defaulting to /120", config.IPv6PrefixClamp)
		config.IPv6PrefixClamp = 120 //nolint:gomnd // default IPv6 prefix clamp to /120 (256 IPs)
	}
	config.GRPCSettings.Enable = false
	config.WatchPods = config.EnableIPAMv2 || config.EnableSwiftV2
}

// isStalessCNIMode verify if the CNI is running stateless mode
func (cnsconfig *CNSConfig) IsStalessCNIWindows() bool {
	return !cnsconfig.InitializeFromCNI && cnsconfig.ManageEndpointState && runtime.GOOS == "windows"
}
