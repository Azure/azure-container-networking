// Copyright 2017 Microsoft. All rights reserved.
// MIT License

package main

import (
	"context"
	"fmt"
	"io/fs"
	"net/http"
	"os"
	"os/signal"
	"runtime"
	"strings"
	"syscall"
	"time"

	"github.com/Azure/azure-container-networking/aitelemetry"
	"github.com/Azure/azure-container-networking/cns"
	cnsclient "github.com/Azure/azure-container-networking/cns/client"
	cnscli "github.com/Azure/azure-container-networking/cns/cmd/cli"
	"github.com/Azure/azure-container-networking/cns/common"
	"github.com/Azure/azure-container-networking/cns/configuration"
	"github.com/Azure/azure-container-networking/cns/endpointmanager"
	"github.com/Azure/azure-container-networking/cns/fsnotify"
	"github.com/Azure/azure-container-networking/cns/healthserver"
	"github.com/Azure/azure-container-networking/cns/hnsclient"
	"github.com/Azure/azure-container-networking/cns/imds"
	"github.com/Azure/azure-container-networking/cns/logger"
	loggerv2 "github.com/Azure/azure-container-networking/cns/logger/v2"
	"github.com/Azure/azure-container-networking/cns/metric"
	"github.com/Azure/azure-container-networking/cns/restserver"
	"github.com/Azure/azure-container-networking/cns/wireserver"
	acn "github.com/Azure/azure-container-networking/common"
	"github.com/Azure/azure-container-networking/nmagent"
	"github.com/Azure/azure-container-networking/platform"
	"github.com/Azure/azure-container-networking/processlock"
	localtls "github.com/Azure/azure-container-networking/server/tls"
	"github.com/Azure/azure-container-networking/store"
	"github.com/Azure/azure-container-networking/telemetry"
	"github.com/avast/retry-go/v4"
	"github.com/pkg/errors"
	"go.uber.org/zap"
	"sigs.k8s.io/controller-runtime/pkg/healthz"
)

const (
	// Service name.
	name                         = "azure-cns"
	pluginName                   = "azure-vnet"
	endpointStoreName            = "azure-endpoints"
	endpointStoreLocationLinux   = "/var/run/azure-cns/"
	endpointStoreLocationWindows = "/k/azurecns/"
	initCNSInitalDelay           = 10 * time.Second

	cnsReqTimeout = 15 * time.Second
)

var (
	rootCtx   context.Context
	rootErrCh chan error
)

// endpointStorePath is used to create the path for EdnpointState file.
var endpointStorePath string

// init() is executed before main() whenever this package is imported
// to do pre-run setup of things like exit signal handling and building
// the root context.
func init() {
	var cancel context.CancelFunc
	rootCtx, cancel = context.WithCancel(context.Background())

	rootErrCh = make(chan error, 1)

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)

	// Fill EndpointStatePath based on the platform
	if endpointStorePath = os.Getenv("CNSStoreFilePath"); endpointStorePath == "" {
		if runtime.GOOS == "windows" {
			endpointStorePath = endpointStoreLocationWindows
		} else {
			endpointStorePath = endpointStoreLocationLinux
		}
	}
	go func() {
		// Wait until receiving a signal.
		select {
		case sig := <-sigCh:
			logger.Errorf("caught exit signal %v, exiting", sig)
		case err := <-rootErrCh:
			logger.Errorf("unhandled error %v, exiting", err)
		}
		cancel()
	}()
}

// shouldDisableHostNCApipaEndpointAPIs reports whether the host-NC APIPA endpoint create/delete APIs must be
// disabled for the given channel mode. In CRD mode (AKS), NCs are sourced from the NodeNetworkConfig CRD
// and the NNC->NC conversion never sets AllowHostToNCCommunication/AllowNCToHostCommunication, and the
// AKS SwiftV2 path has no APIPA support either, so no legitimate NC can use these APIs. The only consumers
// (SwiftV1 multitenancy and standalone SwiftV2 ApipaNIC) run in Direct/Managed mode and are unaffected.
func shouldDisableHostNCApipaEndpointAPIs(channelMode string) bool {
	return channelMode == cns.CRD
}

func startTelemetryService(ctx context.Context) {
	var config aitelemetry.AIConfig

	tb := telemetry.NewTelemetryBuffer(nil)
	err := tb.CreateAITelemetryHandle(config, false, false, false)
	if err != nil {
		logger.Errorf("AI telemetry handle creation failed: %v", err)
		return
	}

	tbtemp := telemetry.NewTelemetryBuffer(nil)
	//nolint:errcheck // best effort to cleanup leaked pipe/socket before start
	tbtemp.Cleanup(telemetry.FdName)

	err = tb.StartServer()
	logger.Printf("Telemetry service for CNI started")
	if err != nil {
		logger.Errorf("Telemetry service failed to start: %v", err)
		return
	}
	tb.PushData(ctx)
}

func newReadyChecker(started <-chan any, requireConflist bool, conflistGenerated func() bool) healthz.CheckHandler {
	return healthz.CheckHandler{
		Checker: func(*http.Request) error {
			select {
			default:
				return errors.New("not ready")
			case <-started:
			}
			if requireConflist && !conflistGenerated() {
				return errors.New("cni conflist not ready")
			}
			return nil
		},
	}
}

// Main is the entry point for CNS.
func main() {
	// Initialize and parse command line arguments.
	acn.ParseArgs(&args, printVersion)

	cniPath := acn.GetArg(acn.OptNetPluginPath).(string)
	cniConfigFile := acn.GetArg(acn.OptNetPluginConfigFile).(string)
	cnsURL := acn.GetArg(acn.OptCnsURL).(string)
	cnsPort := acn.GetArg(acn.OptCnsPort).(string)
	logLevel := acn.GetArg(acn.OptLogLevel).(int)
	logTarget := acn.GetArg(acn.OptLogTarget).(int)
	logDirectory := acn.GetArg(acn.OptLogLocation).(string)

	vers := acn.GetArg(acn.OptVersion).(bool)
	createDefaultExtNetworkType := acn.GetArg(acn.OptCreateDefaultExtNetworkType).(string)
	telemetryEnabled := acn.GetArg(acn.OptTelemetry).(bool)
	httpConnectionTimeout := acn.GetArg(acn.OptHttpConnectionTimeout).(int)
	httpResponseHeaderTimeout := acn.GetArg(acn.OptHttpResponseHeaderTimeout).(int)
	storeFileLocation := acn.GetArg(acn.OptStoreFileLocation).(string)
	managedFlags := configuration.ManagedSettings{
		PrivateEndpoint:         acn.GetArg(acn.OptPrivateEndpoint).(string),
		InfrastructureNetworkID: acn.GetArg(acn.OptInfrastructureNetworkID).(string),
		NodeID:                  acn.GetArg(acn.OptNodeID).(string),
	}
	clientDebugCmd := acn.GetArg(acn.OptDebugCmd).(string)
	clientDebugArg := acn.GetArg(acn.OptDebugArg).(string)
	cmdLineConfigPath := acn.GetArg(acn.OptCNSConfigPath).(string)
	telemetryDaemonEnabled := acn.GetArg(acn.OptTelemetryService).(bool)
	cniConflistFilepathArg := acn.GetArg(acn.OptCNIConflistFilepath).(string)
	cniConflistScenarioArg := acn.GetArg(acn.OptCNIConflistScenario).(string)

	if vers {
		printVersion()
		os.Exit(0)
	}

	// Initialize CNS.
	var (
		err                   error
		config                common.ServiceConfig
		endpointStateStore    store.KeyValueStore
		httpRemoteRestService *restserver.HTTPRestService
	)

	config.Version = version
	config.Name = name
	// Create a channel to receive unhandled errors from CNS.
	config.ErrChan = rootErrCh

	// Create logging provider.
	logger.InitLogger(name, logLevel, logTarget, logDirectory)

	if clientDebugCmd != "" {
		err := cnscli.HandleCNSClientCommands(rootCtx, clientDebugCmd, clientDebugArg)
		if err != nil {
			fmt.Println(err)
			os.Exit(1)
		}
		os.Exit(0)
	}

	if !telemetryEnabled {
		logger.Errorf("[Azure CNS] Cannot disable telemetry via cmdline. Update cns_config.json to disable telemetry.")
	}

	cnsconfig, err := configuration.ReadConfig(cmdLineConfigPath)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			logger.Warnf("config file does not exist, using default")
			cnsconfig = &configuration.CNSConfig{}
		} else {
			logger.Errorf("fatal: failed to read cns config: %v", err)
			os.Exit(1)
		}
	}
	configuration.SetCNSConfigDefaults(cnsconfig)
	if err = configuration.ApplyStateStoreEnvOverrides(cnsconfig); err != nil {
		logger.Errorf("fatal: invalid CNS state store environment override: %v", err) //nolint:staticcheck // the structured logger is initialized after configuration
		os.Exit(1)
	}
	if err = cnsconfig.ValidateStateStore(); err != nil {
		if errors.Is(err, configuration.ErrStateStoreFeatureUnavailable) {
			logger.Errorf("fatal: CNS state store feature unavailable: %v", err) //nolint:staticcheck // the structured logger is initialized after configuration
		} else {
			logger.Errorf("fatal: invalid CNS state store configuration: %v", err) //nolint:staticcheck // the structured logger is initialized after configuration
		}
		os.Exit(1)
	}
	cnsconfig.EnableIPAMUnixSocket, err = configuration.IPAMUnixSocketEnabled(cnsconfig.EnableIPAMUnixSocket)
	if err != nil {
		//nolint:staticcheck // the structured logger is initialized after configuration.
		logger.Errorf("fatal: failed to read IPAM Unix socket setting: %v", err)
		os.Exit(1)
	}
	config.IPAMSocket = cnsconfig.EnableIPAMUnixSocket

	disableTelemetry := cnsconfig.TelemetrySettings.DisableAll
	if !disableTelemetry {
		ts := cnsconfig.TelemetrySettings
		aiConfig := aitelemetry.AIConfig{
			AppName:                      name,
			AppVersion:                   version,
			BatchSize:                    ts.TelemetryBatchSizeBytes,
			BatchInterval:                ts.TelemetryBatchIntervalInSecs,
			RefreshTimeout:               ts.RefreshIntervalInSecs,
			DisableMetadataRefreshThread: ts.DisableMetadataRefreshThread,
			DebugMode:                    ts.DebugMode,
		}

		switch selectAIMode(ts) {
		case aiConnectionString:
			//nolint:staticcheck // SA1019 ignore deprecated global logger
			logger.InitAIWithConnectionString(aiConfig, ts.AppInsightsConnectionString, ts.DisableTrace, ts.DisableMetric, ts.DisableEvent)
		case aiInstrumentationKey:
			//nolint:staticcheck // SA1019 ignore deprecated global logger
			logger.InitAIWithIKey(aiConfig, ts.AppInsightsInstrumentationKey, ts.DisableTrace, ts.DisableMetric, ts.DisableEvent)
		case aiDefault:
			logger.InitAI(aiConfig, ts.DisableTrace, ts.DisableMetric, ts.DisableEvent)
		}

		if cnsconfig.TelemetrySettings.ConfigSnapshotIntervalInMins > 0 {
			go metric.SendCNSConfigSnapshot(rootCtx, cnsconfig)
		}
	}
	logger.Printf("[Azure CNS] Using config: %+v", cnsconfig)

	conflistGenerator, err := newConflistGenerator(cnsconfig, cniConflistFilepathArg, cniConflistScenarioArg)
	if err != nil {
		logger.Log.Errorf("%s", err)
		os.Exit(1)
	}

	// Get host metadata and attach it to logger(v2) appinsights config.
	// If this errors, we will not have metadata in the AI logs. Should we exit?
	metadata, _ := acn.GetHostMetadata(aitelemetry.MetadataFile)
	aifields := loggerv2.MetadataToFields(metadata)
	host, _ := os.Hostname()
	hostMetadataFields := []zap.Field{
		zap.String("hostname", host),
		zap.String("version", version),
		zap.String("kubernetes_apiserver", os.Getenv("KUBERNETES_SERVICE_HOST")),
	}

	// Attach IMDS metadata and logger-level fields to the v1 logger's ETW output.
	allFields := append([]zap.Field{}, aifields...)
	allFields = append(allFields, hostMetadataFields...)
	logger.SetZapFields(allFields...) //nolint:staticcheck // ignore new deprecation

	if cnsconfig.Logger.AppInsights != nil {
		cnsconfig.Logger.AppInsights.Fields = append(cnsconfig.Logger.AppInsights.Fields, aifields...)
	}
	cnsconfig.Logger.AppendETWFields(allFields)

	// build the zap logger
	z, c, err := loggerv2.New(&cnsconfig.Logger)
	defer c()
	if err != nil {
		fmt.Printf("failed to create logger: %v", err)
		os.Exit(1)
	}
	z = z.With(hostMetadataFields...)
	config.Logger = z.With(zap.String("module", "cns service"))
	// Set the v2 logger to the global logger if v2 logger enabled.
	if cnsconfig.EnableLoggerV2 {
		logger.Printf("hotswapping logger v2") //nolint:staticcheck // ignore new deprecation
		logger.Log = loggerv2.AsV1(z, c)
	}

	// start the healthz/readyz/metrics server
	readyCh := make(chan any)
	readyChecker := newReadyChecker(readyCh, conflistGenerator != nil, func() bool {
		return httpRemoteRestService.CNIConflistGenerated()
	})

	healthzHandler, err := healthserver.NewHealthzHandlerWithChecks(&healthserver.Config{PingAPIServer: cnsconfig.EnableAPIServerHealthPing})
	if err != nil {
		logger.Errorf("unable to initialize a healthz handler: %v", err)
		return
	}
	go healthserver.Start(z, cnsconfig.MetricsBindAddress, healthzHandler, readyChecker)

	nmaConfig, err := nmagent.NewConfig(cnsconfig.WireserverIP)
	if err != nil {
		logger.Errorf("[Azure CNS] Failed to produce NMAgent config from the supplied wireserver ip: %v", err)
		return
	}

	nmaClient, err := nmagent.NewClient(nmaConfig)
	if err != nil {
		logger.Errorf("[Azure CNS] Failed to start nmagent client due to error: %v", err)
		return
	}

	managed, _ := acn.GetArg(acn.OptManaged).(bool)
	channel := resolveChannel(cnsconfig.ChannelMode, managed, cnsconfig.ManagedSettings, managedFlags)
	config.ChannelMode = channel.mode

	nmagentMonitor := restserver.NewNMAgentMonitor(nmaClient, time.Duration(cnsconfig.AZRSettings.PopulateHomeAzCacheRetryIntervalSecs)*time.Second)
	if channel.direct {
		nmagentMonitor.Start()
		defer nmagentMonitor.Stop()
	}

	if telemetryDaemonEnabled {
		logger.Printf("CNI Telemetry is enabled")
		go startTelemetryService(rootCtx)
	}

	// Log platform information.
	logger.Printf("Running on %v", platform.GetOSInfo())

	err = platform.CreateDirectory(storeFileLocation)
	if err != nil {
		logger.Errorf("Failed to create File Store directory %s, due to Error:%v", storeFileLocation, err.Error())
		return
	}

	lockclient, err := processlock.NewFileLock(platform.CNILockPath + name + store.LockExtension)
	if err != nil {
		logger.Printf("Error initializing file lock:%v", err)
		return
	}

	// Create the key value store.
	storeFileName := storeFileLocation + name + ".json"
	config.Store, err = store.NewJsonFileStore(storeFileName, lockclient, nil)
	if err != nil {
		logger.Errorf("Failed to create store file: %s, due to error %v\n", storeFileName, err)
		return
	}

	// Initialize endpoint state store if cns is managing endpoint state.
	if cnsconfig.ManageEndpointState {
		logger.Printf("[Azure CNS] Configured to manage endpoints state")
		endpointStoreLock, err := processlock.NewFileLock(platform.CNILockPath + endpointStoreName + store.LockExtension) // nolint
		if err != nil {
			logger.Printf("Error initializing endpoint state file lock:%v", err)
			return
		}
		defer endpointStoreLock.Unlock() // nolint

		err = platform.CreateDirectory(endpointStorePath)
		if err != nil {
			logger.Errorf("Failed to create File Store directory %s, due to Error:%v", storeFileLocation, err.Error())
			return
		}
		// Create the key value store.
		storeFileName := endpointStorePath + endpointStoreName + ".json"
		logger.Printf("EndpointStoreState path is %s", storeFileName)
		endpointStateStore, err = store.NewJsonFileStore(storeFileName, endpointStoreLock, nil)
		if err != nil {
			logger.Errorf("Failed to create endpoint state store file: %s, due to error %v\n", storeFileName, err)
			return
		}
	}

	wsProxy := wireserver.Proxy{
		Host:       cnsconfig.WireserverIP,
		HTTPClient: &http.Client{},
	}

	wsclient := &wireserver.Client{
		HostPort:   cnsconfig.WireserverIP,
		HTTPClient: &http.Client{},
		Logger:     logger.Log,
	}

	imdsClient := imds.NewClient()
	httpRemoteRestService, err = restserver.NewHTTPRestService(&config, wsclient, &wsProxy, &restserver.IPtablesProvider{}, nmaClient,
		endpointStateStore, conflistGenerator, nmagentMonitor, imdsClient)
	if err != nil {
		logger.Errorf("Failed to create CNS object, err:%v.\n", err)
		return
	}

	// Set CNS options.
	httpRemoteRestService.SetOption(acn.OptCnsURL, cnsURL)
	httpRemoteRestService.SetOption(acn.OptCnsPort, cnsPort)
	httpRemoteRestService.SetOption(acn.OptNetPluginPath, cniPath)
	httpRemoteRestService.SetOption(acn.OptNetPluginConfigFile, cniConfigFile)
	httpRemoteRestService.SetOption(acn.OptCreateDefaultExtNetworkType, createDefaultExtNetworkType)
	httpRemoteRestService.SetOption(acn.OptHttpConnectionTimeout, httpConnectionTimeout)
	httpRemoteRestService.SetOption(acn.OptHttpResponseHeaderTimeout, httpResponseHeaderTimeout)
	httpRemoteRestService.SetOption(acn.OptProgramSNATIPTables, cnsconfig.ProgramSNATIPTables)
	httpRemoteRestService.SetOption(acn.OptManageEndpointState, cnsconfig.ManageEndpointState)
	httpRemoteRestService.SetOption(acn.OptEnableStaleHNSCleanupOnNCCreate, cnsconfig.EnableStaleHNSCleanupOnNCCreate)
	httpRemoteRestService.SetOption(acn.OptVFPPendingRetryTimeoutMs, cnsconfig.VFPPendingRetryTimeoutMs)
	httpRemoteRestService.SetOption(acn.OptDisableHostNCApipaEndpointAPIs, shouldDisableHostNCApipaEndpointAPIs(config.ChannelMode))

	// Create default ext network if commandline option is set
	if len(strings.TrimSpace(createDefaultExtNetworkType)) > 0 {
		if err := hnsclient.CreateDefaultExtNetwork(createDefaultExtNetworkType); err == nil {
			logger.Printf("[Azure CNS] Successfully created default ext network")
		} else {
			logger.Printf("[Azure CNS] Failed to create default ext network due to error: %v", err)
			return
		}
	}

	logger.Printf("[Azure CNS] Initialize HTTPRemoteRestService")
	if httpRemoteRestService != nil {
		if cnsconfig.UseHTTPS {
			config.TLSSettings = localtls.TlsSettings{
				TLSSubjectName:                     cnsconfig.TLSSubjectName,
				TLSCAFilePath:                      cnsconfig.TLSCAFilePath,
				TLSCertificatePath:                 cnsconfig.TLSCertificatePath,
				TLSPort:                            cnsconfig.TLSPort,
				TLSBindAddress:                     cnsconfig.TLSBindAddress,
				KeyVaultURL:                        cnsconfig.KeyVaultSettings.URL,
				KeyVaultCertificateName:            cnsconfig.KeyVaultSettings.CertificateName,
				MSIResourceID:                      cnsconfig.MSISettings.ResourceID,
				KeyVaultCertificateRefreshInterval: time.Duration(cnsconfig.KeyVaultSettings.RefreshIntervalInHrs) * time.Hour,
				UseMTLS:                            cnsconfig.UseMTLS,
				MinTLSVersion:                      cnsconfig.MinTLSVersion,
				MtlsClientCertSubjectName:          cnsconfig.MtlsClientCertSubjectName,
			}
		}

		err = httpRemoteRestService.Init(&config)
		if err != nil {
			logger.Errorf("Failed to init HTTPService, err:%v.\n", err)
			return
		}
	}

	// Setting the remote ARP MAC address to 12-34-56-78-9a-bc on windows for external traffic if HNS is enabled
	err = platform.SetSdnRemoteArpMacAddress(rootCtx)
	if err != nil {
		logger.Errorf("Failed to set remote ARP MAC address: %v", err)
		return
	}

	// Restore state and install middleware before the listeners accept requests.
	if channel.direct {
		initializeDirect(rootCtx, httpRemoteRestService, cnsconfig.MellanoxMonitorIntervalSecs)
	}
	switch config.ChannelMode {
	case cns.CRD:
		if err = initializeCRD(rootCtx, z, httpRemoteRestService, cnsconfig); err != nil {
			logger.Log.Errorf("%s", err)
			return
		}
	case cns.AzureHost:
		if err = initializeAzureHost(rootCtx, httpRemoteRestService, cnsconfig.ManageEndpointState); err != nil {
			logger.Log.Errorf("%s", err)
			return
		}
	case cns.MultiTenantCRD:
		err = InitializeMultiTenantController(rootCtx, httpRemoteRestService, *cnsconfig)
		if err != nil {
			logger.Errorf("Failed to start multiTenantController, err:%v.\n", err)
			return
		}

		if cnsconfig.EnableHomeAZMultitenancy {
			// Populate the NodeInfo CRD with HomeAZ for multi-tenant nodes
			if err = createOrUpdateNodeInfoCRDForMultiTenant(rootCtx); err != nil {
				z.Error("Failed to create or update NodeInfo CRD for multi-tenant", zap.Error(err))
				return
			}
		}
	}

	// CRD startup can enable SwiftV2 from the node label.
	if cnsconfig.EnableSwiftV2 && cnsconfig.EnableK8sDevicePlugin {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		startDevicePlugins(ctx, z)
	}

	if err = startListeners(rootCtx, z, httpRemoteRestService, &config, cnsconfig.GRPCSettings, cnsconfig.EnablePprof); err != nil {
		logger.Log.Errorf("%s", err)
		return
	}

	if cnsconfig.EnableAsyncPodDelete {
		startPodDeleteWatcher(rootCtx, z, cnsconfig)
	}

	if !disableTelemetry {
		go metric.SendHeartBeat(rootCtx, time.Minute*time.Duration(cnsconfig.TelemetrySettings.HeartBeatIntervalInMins), nmagentMonitor, cnsconfig.ChannelMode)
		go httpRemoteRestService.SendNCSnapShotPeriodically(rootCtx, cnsconfig.TelemetrySettings.SnapshotIntervalInMins)
	}

	switch config.ChannelMode {
	case cns.Managed:
		if err = startManaged(rootCtx, httpRemoteRestService, nmaClient, channel.managed); err != nil {
			logger.Log.Errorf("%s", err)
			return
		}
	case cns.AzureHost:
		// Fetch IPs and publish the conflist only after CNS can serve CNI requests.
		httpRemoteRestService.StartNodeSubnet(rootCtx)
	}

	// mark the service as "ready"
	close(readyCh)
	// block until process exiting
	<-rootCtx.Done()

	if len(strings.TrimSpace(createDefaultExtNetworkType)) > 0 {
		if err := hnsclient.DeleteDefaultExtNetwork(); err == nil {
			logger.Printf("[Azure CNS] Successfully deleted default ext network")
		} else {
			logger.Printf("[Azure CNS] Failed to delete default ext network due to error: %v", err)
		}
	}

	logger.Printf("stop cns service")
	// Cleanup.
	if httpRemoteRestService != nil {
		httpRemoteRestService.Stop()
	}

	if err = lockclient.Unlock(); err != nil {
		logger.Errorf("lockclient cns unlock error:%v", err)
	}

	logger.Printf("CNS exited")
	logger.Close()
}

func startPodDeleteWatcher(ctx context.Context, z *zap.Logger, cnsconfig *configuration.CNSConfig) {
	z.Info("AsyncPodDelete is enabled")
	logger.Log.Printf("AsyncPodDelete is enabled")
	asyncDeleteSocketPath := ""
	if cnsconfig.EnableIPAMUnixSocket {
		asyncDeleteSocketPath = restserver.IPAMUnixSocketPath
	}
	client, err := cnsclient.NewWithUnixSocket("", asyncDeleteSocketPath, cnsReqTimeout)
	if err != nil {
		z.Error("failed to create cnsclient", zap.Error(err))
	}
	go func() {
		_ = retry.Do(func() error {
			z.Info("starting fsnotify watcher to process missed Pod deletes")
			logger.Log.Printf("starting fsnotify watcher to process missed Pod deletes")
			var endpointCleanup fsnotify.ReleaseIPsClient = client
			// Stateless CNI also removes the HNS endpoint when it releases IPs.
			if cnsconfig.IsStalessCNIWindows() {
				endpointCleanup = endpointmanager.WithPlatformReleaseIPsManager(client)
			}
			w, err := fsnotify.New(endpointCleanup, cnsconfig.AsyncPodDeletePath, z)
			if err != nil {
				z.Error("failed to create fsnotify watcher", zap.Error(err))
				return errors.Wrap(err, "failed to create fsnotify watcher, will retry")
			}
			if err := w.Start(ctx); err != nil {
				z.Error("failed to start fsnotify watcher, will retry", zap.Error(err))
				return errors.Wrap(err, "failed to start fsnotify watcher, will retry")
			}
			return nil
		}, retry.DelayType(retry.BackOffDelay), retry.UntilSucceeded(), retry.Context(ctx))
	}()
}
