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
	loggerv2 "github.com/Azure/azure-container-networking/cns/logger/v2"
	"github.com/Azure/azure-container-networking/cns/metric"
	"github.com/Azure/azure-container-networking/cns/restserver"
	"github.com/Azure/azure-container-networking/cns/wireserver"
	acn "github.com/Azure/azure-container-networking/common"
	"github.com/Azure/azure-container-networking/log"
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

var rootErrCh = make(chan error, 1)

// endpointStorePath is used to create the path for EdnpointState file.
var endpointStorePath string

func init() {
	// Fill EndpointStatePath based on the platform
	if endpointStorePath = os.Getenv("CNSStoreFilePath"); endpointStorePath == "" {
		if runtime.GOOS == "windows" {
			endpointStorePath = endpointStoreLocationWindows
		} else {
			endpointStorePath = endpointStoreLocationLinux
		}
	}
}

// shouldDisableHostNCApipaEndpointAPIs reports whether the host-NC APIPA endpoint create/delete APIs must be
// disabled for the given channel mode. In CRD mode (AKS), NCs are sourced from the NodeNetworkConfig CRD
// and the NNC->NC conversion never sets AllowHostToNCCommunication/AllowNCToHostCommunication, and the
// AKS SwiftV2 path has no APIPA support either, so no legitimate NC can use these APIs. The only consumers
// (SwiftV1 multitenancy and standalone SwiftV2 ApipaNIC) run in Direct/Managed mode and are unaffected.
func shouldDisableHostNCApipaEndpointAPIs(channelMode string) bool {
	return channelMode == cns.CRD
}

func startTelemetryService(ctx context.Context, z *zap.Logger) {
	var config aitelemetry.AIConfig

	tb := telemetry.NewTelemetryBuffer(nil)
	err := tb.CreateAITelemetryHandle(config, false, false, false)
	if err != nil {
		z.Error("AI telemetry handle creation failed", zap.Error(err))
		return
	}

	tbtemp := telemetry.NewTelemetryBuffer(nil)
	//nolint:errcheck // best effort to cleanup leaked pipe/socket before start
	tbtemp.Cleanup(telemetry.FdName)

	err = tb.StartServer()
	if err != nil {
		z.Error("Telemetry service failed to start", zap.Error(err))
		return
	}
	z.Info("Telemetry service for CNI started")
	tb.PushData(ctx)
}

// Main is the entry point for CNS.
func main() {
	ctx, cancel := context.WithCancelCause(context.Background())
	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, os.Interrupt, syscall.SIGTERM)
	go func() {
		select {
		case sig := <-sigCh:
			zap.S().Errorf("caught exit signal %v, exiting", sig)
			cancel(nil)
		case err := <-rootErrCh:
			zap.S().Errorf("unhandled error %v, exiting", err)
			cancel(err)
		case <-ctx.Done():
		}
	}()
	code := run(ctx)
	signal.Stop(sigCh)
	cancel(nil)
	os.Exit(code)
}

func run(ctx context.Context) int {
	// Initialize and parse command line arguments.
	acn.ParseArgs(&args, printVersion)

	logLevel := acn.GetArg(acn.OptLogLevel).(int)
	logTarget := acn.GetArg(acn.OptLogTarget).(int)
	logDirectory := acn.GetArg(acn.OptLogLocation).(string)

	vers := acn.GetArg(acn.OptVersion).(bool)
	telemetryEnabled := acn.GetArg(acn.OptTelemetry).(bool)
	clientDebugCmd := acn.GetArg(acn.OptDebugCmd).(string)
	clientDebugArg := acn.GetArg(acn.OptDebugArg).(string)
	cmdLineConfigPath := acn.GetArg(acn.OptCNSConfigPath).(string)

	if vers {
		printVersion()
		return 0
	}

	output := loggerv2.Output{Target: logTarget, Directory: logDirectory, Level: zap.InfoLevel}
	if logLevel == log.LevelDebug {
		output.Level = zap.DebugLevel
	}
	if clientDebugCmd != "" {
		debug, _, closeDebug, err := loggerv2.New(loggerv2.Config{}, output, nil, nil)
		defer closeDebug()
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		defer zap.ReplaceGlobals(debug)()
		err = cnscli.HandleCNSClientCommands(ctx, clientDebugCmd, clientDebugArg)
		if err != nil {
			fmt.Println(err)
			return 1
		}
		return 0
	}

	cnsconfig, path, missing, readErr := loadConfig(cmdLineConfigPath)
	var logConfig loggerv2.Config
	var telemetryCfg *loggerv2.TelemetryConfig
	var metadata func() []zap.Field
	if readErr == nil {
		logConfig = cnsconfig.Logger
		telemetryCfg = telemetryConfig(logConfig.AppInsights, cnsconfig.TelemetrySettings, aiClients{
			connection: aitelemetry.NewWithConnectionString,
			key:        aitelemetry.NewAITelemetry,
		})
		host, _ := os.Hostname()
		output.Fields = []zap.Field{
			zap.String("hostname", host),
			zap.String("version", version),
			zap.String("kubernetes_apiserver", os.Getenv("KUBERNETES_SERVICE_HOST")),
		}
		metadata = func() []zap.Field {
			meta, _ := acn.GetHostMetadata(aitelemetry.MetadataFile)
			return loggerv2.MetadataToFields(meta)
		}
	}
	z, t, closeLogger, err := loggerv2.New(logConfig, output, telemetryCfg, metadata)
	defer closeLogger()
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer zap.ReplaceGlobals(z)()
	if !telemetryEnabled {
		z.Error("[Azure CNS] Cannot disable telemetry via cmdline. Update cns_config.json to disable telemetry.")
	}
	z.Info("CNS configuration path", zap.String("path", path))
	if missing {
		z.Warn("config file does not exist, using default")
	}
	if readErr != nil {
		z.Error("fatal: " + readErr.Error())
		return 1
	}
	ts := cnsconfig.TelemetrySettings
	if t.HasEvents() && ts.ConfigSnapshotIntervalInMins > 0 {
		go metric.SendCNSConfigSnapshot(ctx, cnsconfig, t.TrackEvent, z)
	}
	z.Info("CNS configuration loaded", zap.String("channelMode", cnsconfig.ChannelMode))
	cniConflistFilepathArg := acn.GetArg(acn.OptCNIConflistFilepath).(string)
	cniConflistScenarioArg := acn.GetArg(acn.OptCNIConflistScenario).(string)
	conflistGenerator, err := newConflistGenerator(cnsconfig, cniConflistFilepathArg, cniConflistScenarioArg)
	if err != nil {
		z.Error(err.Error())
		return 1
	}
	return runService(ctx, cnsconfig, z, t, conflistGenerator)
}

func runService(ctx context.Context, cnsconfig *configuration.CNSConfig, z *zap.Logger, t *loggerv2.Telemetry, conflistGenerator restserver.CNIConflistGenerator) (exitCode int) {
	config := common.ServiceConfig{
		Version:    version,
		Name:       name,
		ErrChan:    rootErrCh,
		IPAMSocket: cnsconfig.EnableIPAMUnixSocket,
		Logger:     z.With(zap.String("module", "cns service")),
		Telemetry:  t,
	}
	readyCh, err := startHealthServer(z, cnsconfig.MetricsBindAddress, cnsconfig.EnableAPIServerHealthPing)
	if err != nil {
		z.Error(err.Error())
		return
	}

	nmaConfig, err := nmagent.NewConfig(cnsconfig.WireserverIP)
	if err != nil {
		z.Sugar().Errorf("[Azure CNS] Failed to produce NMAgent config from the supplied wireserver ip: %v", err)
		return
	}

	nmaClient, err := nmagent.NewClient(nmaConfig)
	if err != nil {
		z.Sugar().Errorf("[Azure CNS] Failed to start nmagent client due to error: %v", err)
		return
	}

	managed, _ := acn.GetArg(acn.OptManaged).(bool)
	managedFlags := configuration.ManagedSettings{
		PrivateEndpoint:         acn.GetArg(acn.OptPrivateEndpoint).(string),
		InfrastructureNetworkID: acn.GetArg(acn.OptInfrastructureNetworkID).(string),
		NodeID:                  acn.GetArg(acn.OptNodeID).(string),
	}
	channel := resolveChannel(cnsconfig.ChannelMode, managed, cnsconfig.ManagedSettings, managedFlags)
	config.ChannelMode = channel.mode

	nmagentMonitor := restserver.NewNMAgentMonitor(nmaClient, time.Duration(cnsconfig.AZRSettings.PopulateHomeAzCacheRetryIntervalSecs)*time.Second)
	if channel.direct {
		nmagentMonitor.Start()
		defer nmagentMonitor.Stop()
	}

	if acn.GetArg(acn.OptTelemetryService).(bool) {
		z.Info("CNI Telemetry is enabled")
		go startTelemetryService(ctx, z)
	}

	// Log platform information.
	z.Sugar().Infof("Running on %v", platform.GetOSInfo())

	storeFileLocation := acn.GetArg(acn.OptStoreFileLocation).(string)
	err = platform.CreateDirectory(storeFileLocation)
	if err != nil {
		z.Sugar().Errorf("Failed to create File Store directory %s, due to Error:%v", storeFileLocation, err.Error())
		return
	}

	lockclient, err := processlock.NewFileLock(platform.CNILockPath + name + store.LockExtension)
	if err != nil {
		z.Sugar().Infof("Error initializing file lock:%v", err)
		return
	}

	// Create the key value store.
	storeFileName := storeFileLocation + name + ".json"
	config.Store, err = store.NewJsonFileStore(storeFileName, lockclient, nil)
	if err != nil {
		z.Sugar().Errorf("Failed to create store file: %s, due to error %v\n", storeFileName, err)
		return
	}

	// Initialize endpoint state store if cns is managing endpoint state.
	var endpointStateStore store.KeyValueStore
	if cnsconfig.ManageEndpointState {
		z.Info("[Azure CNS] Configured to manage endpoints state")
		endpointStoreLock, err := processlock.NewFileLock(platform.CNILockPath + endpointStoreName + store.LockExtension) // nolint
		if err != nil {
			z.Sugar().Infof("Error initializing endpoint state file lock:%v", err)
			return
		}
		defer endpointStoreLock.Unlock() // nolint

		err = platform.CreateDirectory(endpointStorePath)
		if err != nil {
			z.Sugar().Errorf("Failed to create File Store directory %s, due to Error:%v", storeFileLocation, err.Error())
			return
		}
		// Create the key value store.
		storeFileName := endpointStorePath + endpointStoreName + ".json"
		z.Sugar().Infof("EndpointStoreState path is %s", storeFileName)
		endpointStateStore, err = store.NewJsonFileStore(storeFileName, endpointStoreLock, nil)
		if err != nil {
			z.Sugar().Errorf("Failed to create endpoint state store file: %s, due to error %v\n", storeFileName, err)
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
		Logger:     zap.NewStdLog(z.Named("wireserver")),
	}

	imdsClient := imds.NewClient()
	httpRemoteRestService, err := restserver.NewHTTPRestService(&config, wsclient, &wsProxy, &restserver.IPtablesProvider{}, nmaClient,
		endpointStateStore, conflistGenerator, nmagentMonitor, imdsClient)
	if err != nil {
		z.Sugar().Errorf("Failed to create CNS object, err:%v.\n", err)
		return
	}

	// Set CNS options.
	createDefaultExtNetworkType := acn.GetArg(acn.OptCreateDefaultExtNetworkType).(string)
	httpRemoteRestService.SetOption(acn.OptCnsURL, acn.GetArg(acn.OptCnsURL))
	httpRemoteRestService.SetOption(acn.OptCnsPort, acn.GetArg(acn.OptCnsPort))
	httpRemoteRestService.SetOption(acn.OptNetPluginPath, acn.GetArg(acn.OptNetPluginPath))
	httpRemoteRestService.SetOption(acn.OptNetPluginConfigFile, acn.GetArg(acn.OptNetPluginConfigFile))
	httpRemoteRestService.SetOption(acn.OptCreateDefaultExtNetworkType, createDefaultExtNetworkType)
	httpRemoteRestService.SetOption(acn.OptHttpConnectionTimeout, acn.GetArg(acn.OptHttpConnectionTimeout))
	httpRemoteRestService.SetOption(acn.OptHttpResponseHeaderTimeout, acn.GetArg(acn.OptHttpResponseHeaderTimeout))
	httpRemoteRestService.SetOption(acn.OptProgramSNATIPTables, cnsconfig.ProgramSNATIPTables)
	httpRemoteRestService.SetOption(acn.OptManageEndpointState, cnsconfig.ManageEndpointState)
	httpRemoteRestService.SetOption(acn.OptEnableStaleHNSCleanupOnNCCreate, cnsconfig.EnableStaleHNSCleanupOnNCCreate)
	httpRemoteRestService.SetOption(acn.OptVFPPendingRetryTimeoutMs, cnsconfig.VFPPendingRetryTimeoutMs)
	httpRemoteRestService.SetOption(acn.OptDisableHostNCApipaEndpointAPIs, shouldDisableHostNCApipaEndpointAPIs(config.ChannelMode))

	// Create default ext network if commandline option is set
	createNetwork := strings.TrimSpace(createDefaultExtNetworkType) != ""
	if createNetwork {
		if err := hnsclient.CreateDefaultExtNetwork(createDefaultExtNetworkType); err == nil {
			z.Info("[Azure CNS] Successfully created default ext network")
		} else {
			z.Sugar().Infof("[Azure CNS] Failed to create default ext network due to error: %v", err)
			return
		}
	}

	z.Info("[Azure CNS] Initialize HTTPRemoteRestService")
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
			z.Sugar().Errorf("Failed to init HTTPService, err:%v.\n", err)
			return
		}
	}

	// Setting the remote ARP MAC address to 12-34-56-78-9a-bc on windows for external traffic if HNS is enabled
	err = platform.SetSdnRemoteArpMacAddress(ctx)
	if err != nil {
		z.Sugar().Errorf("Failed to set remote ARP MAC address: %v", err)
		return
	}

	// Restore state and install middleware before the listeners accept requests.
	if err = initializeChannel(ctx, channel, httpRemoteRestService, cnsconfig, z, t); err != nil {
		if channel.mode == cns.CRD && ctx.Err() != nil {
			return shutdownCode(ctx)
		}
		z.Error(err.Error())
		return exitCode
	}

	// CRD startup can enable SwiftV2 from the node label.
	if cnsconfig.EnableSwiftV2 && cnsconfig.EnableK8sDevicePlugin {
		pluginCtx, cancel := context.WithCancel(ctx)
		defer cancel()
		startDevicePlugins(pluginCtx, z)
	}

	if err = startListeners(ctx, z, httpRemoteRestService, &config, cnsconfig.GRPCSettings, cnsconfig.EnablePprof); err != nil {
		z.Error(err.Error())
		return exitCode
	}

	if cnsconfig.EnableAsyncPodDelete {
		startPodDeleteWatcher(ctx, z, cnsconfig)
	}

	startReports(ctx, t, cnsconfig.TelemetrySettings, channel.direct, nmagentMonitor, httpRemoteRestService)

	switch config.ChannelMode {
	case cns.Managed:
		if err = startManaged(ctx, httpRemoteRestService, nmaClient, channel.managed, z); err != nil {
			z.Error(err.Error())
			return
		}
	case cns.AzureHost:
		// Fetch IPs and publish the conflist only after CNS can serve CNI requests.
		httpRemoteRestService.StartNodeSubnet(ctx)
	}

	// mark the service as "ready"
	close(readyCh)
	// block until process exiting
	<-ctx.Done()

	stopService(z, httpRemoteRestService, createNetwork, lockclient)
	return shutdownCode(ctx)
}

func initializeChannel(ctx context.Context, channel channelConfig, service *restserver.HTTPRestService, cfg *configuration.CNSConfig,
	z *zap.Logger, t *loggerv2.Telemetry,
) error {
	if channel.direct {
		initializeDirect(ctx, service, cfg.MellanoxMonitorIntervalSecs)
	}
	switch channel.mode {
	case cns.CRD:
		t.SetAPIServer(os.Getenv("KUBERNETES_SERVICE_HOST"))
		return initializeCRD(ctx, z, service, cfg)
	case cns.AzureHost:
		return initializeAzureHost(ctx, service, cfg.ManageEndpointState)
	case cns.MultiTenantCRD:
		if err := InitializeMultiTenantController(ctx, service, *cfg); err != nil {
			return errors.Wrap(err, "failed to start multiTenantController")
		}
		if cfg.EnableHomeAZMultitenancy {
			return errors.Wrap(createOrUpdateNodeInfoCRDForMultiTenant(ctx), "failed to create or update NodeInfo CRD for multi-tenant")
		}
	}
	return nil
}

var errNotReady = errors.New("not ready")

func startHealthServer(z *zap.Logger, address string, pingAPIServer bool) (chan<- struct{}, error) {
	handler, err := healthserver.NewHealthzHandlerWithChecks(&healthserver.Config{PingAPIServer: pingAPIServer})
	if err != nil {
		return nil, errors.Wrap(err, "unable to initialize a healthz handler")
	}
	ready := make(chan struct{})
	checker := healthz.CheckHandler{Checker: healthz.Checker(func(*http.Request) error {
		select {
		case <-ready:
			return nil
		default:
			return errNotReady
		}
	})}
	go healthserver.Start(z, address, handler, checker)
	return ready, nil
}

func startReports(ctx context.Context, t *loggerv2.Telemetry, ts configuration.TelemetrySettings, direct bool,
	monitor *restserver.NMAgentMonitor, service *restserver.HTTPRestService,
) {
	if t.HasMetrics() {
		send := func(_ context.Context, m aitelemetry.Metric) { t.TrackMetric(m) }
		if direct {
			send = metric.WithHomeAZ(t.TrackMetric, monitor.GetHomeAz)
		}
		go metric.SendHeartBeat(ctx, time.Minute*time.Duration(ts.HeartBeatIntervalInMins), send)
	}
	if t.HasEvents() {
		go service.SendNCSnapShotPeriodically(ctx, ts.SnapshotIntervalInMins)
	}
}

func stopService(z *zap.Logger, service *restserver.HTTPRestService, createdNetwork bool, lockclient processlock.Interface) {
	if createdNetwork {
		if err := hnsclient.DeleteDefaultExtNetwork(); err == nil {
			z.Info("[Azure CNS] Successfully deleted default ext network")
		} else {
			z.Sugar().Infof("[Azure CNS] Failed to delete default ext network due to error: %v", err)
		}
	}

	z.Info("stop cns service")
	service.Stop()
	if err := lockclient.Unlock(); err != nil {
		z.Sugar().Errorf("lockclient cns unlock error:%v", err)
	}

	z.Info("CNS exited")
}

func shutdownCode(ctx context.Context) int {
	if !errors.Is(context.Cause(ctx), context.Canceled) {
		return 1
	}
	return 0
}

func loadConfig(cmdPath string) (cfg *configuration.CNSConfig, path string, missing bool, err error) {
	cfg, path, err = configuration.ReadConfigWithPath(cmdPath)
	missing = errors.Is(err, fs.ErrNotExist)
	if missing {
		cfg = &configuration.CNSConfig{}
	} else if err != nil {
		return nil, path, false, errors.Wrap(err, "failed to read cns config")
	}
	configuration.SetCNSConfigDefaults(cfg)
	cfg.EnableIPAMUnixSocket, err = configuration.IPAMUnixSocketEnabled(cfg.EnableIPAMUnixSocket)
	return cfg, path, missing, errors.Wrap(err, "failed to read IPAM Unix socket setting")
}

func startPodDeleteWatcher(ctx context.Context, z *zap.Logger, cnsconfig *configuration.CNSConfig) {
	z.Info("AsyncPodDelete is enabled")
	asyncDeleteSocketPath := ""
	if cnsconfig.EnableIPAMUnixSocket {
		asyncDeleteSocketPath = restserver.IPAMUnixSocketPath
	}
	client, err := cnsclient.NewWithUnixSocket("", asyncDeleteSocketPath, cnsReqTimeout)
	if err != nil {
		z.Error("failed to create cnsclient", zap.Error(err))
		return
	}
	var endpointCleanup fsnotify.ReleaseIPsClient = client
	if cnsconfig.IsStalessCNIWindows() {
		endpointCleanup = endpointmanager.WithPlatformReleaseIPsManager(client)
	}
	path := cnsconfig.AsyncPodDeletePath
	go func() {
		_ = retry.Do(func() error {
			z.Info("starting fsnotify watcher to process missed Pod deletes")
			w, err := fsnotify.New(endpointCleanup, path, z)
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
