// Copyright 2017 Microsoft. All rights reserved.
// MIT License

package main

import (
	"fmt"
	"maps"
	"os"
	"slices"

	acn "github.com/Azure/azure-container-networking/common"
	"github.com/Azure/azure-container-networking/internal/cli"
	"github.com/Azure/azure-container-networking/log"
	"github.com/Azure/azure-container-networking/platform"
	"github.com/spf13/cobra"
	"github.com/spf13/viper"
)

const defaultCNINetworkConfigFileName = "10-azure.conflist"

// Version is populated by make during build.
var version string

// Prints description and version information.
func printVersion() {
	fmt.Printf("Azure Container Network Service\n")
	fmt.Printf("Version %v\n", version)
}

var logLevels = map[string]int{
	acn.OptLogLevelInfo:  log.LevelInfo,
	acn.OptLogLevelDebug: log.LevelDebug,
}

var logTargets = map[string]int{
	acn.OptLogTargetSyslog: log.TargetSyslog,
	acn.OptLogTargetStderr: log.TargetStderr,
	acn.OptLogTargetFile:   log.TargetLogfile,
	acn.OptLogStdout:       log.TargetStdout,
	acn.OptLogMultiWrite:   log.TargetStdOutAndLogFile,
}

func newCommand() *cobra.Command {
	cmd := cli.New(printVersion)
	fs := cmd.Flags()
	cli.String(fs, acn.OptEnvironment, acn.OptEnvironmentAlias, acn.OptEnvironmentAzure, "Set the operating environment", acn.OptEnvironmentAzure, acn.OptEnvironmentMAS, acn.OptEnvironmentFileIpam)
	cli.String(fs, acn.OptAPIServerURL, acn.OptAPIServerURLAlias, "", "Set the API server URL")
	cli.String(fs, acn.OptLogLevel, acn.OptLogLevelAlias, acn.OptLogLevelInfo, "Set the logging level", slices.Sorted(maps.Keys(logLevels))...)
	cli.String(fs, acn.OptLogTarget, acn.OptLogTargetAlias, acn.OptLogTargetFile, "Set the logging target", slices.Sorted(maps.Keys(logTargets))...)
	cli.String(fs, acn.OptLogLocation, acn.OptLogLocationAlias, "", "Set the directory location where logs will be saved")
	cli.String(fs, acn.OptIpamQueryUrl, acn.OptIpamQueryUrlAlias, "", "Set the IPAM query URL")
	cli.String(fs, acn.OptIpamQueryInterval, acn.OptIpamQueryIntervalAlias, "", "Set the IPAM plugin query interval")
	cli.String(fs, acn.OptCnsURL, acn.OptCnsURLAlias, "", "Set the URL for CNS to listen on")
	cli.String(fs, acn.OptCnsPort, acn.OptCnsPortAlias, "", "Set the URL port for CNS to listen on")
	cli.Bool(fs, acn.OptVersion, acn.OptVersionAlias, false, "Print version information")
	cli.String(fs, acn.OptStoreFileLocation, acn.OptStoreFileLocationAlias, platform.CNMRuntimePath, "Set store file absolute path")
	cli.String(fs, acn.OptNetPluginPath, acn.OptNetPluginPathAlias, platform.K8SCNIRuntimePath, "Set network plugin binary absolute path to parent (of azure-vnet and azure-vnet-ipam)")
	cli.String(fs, acn.OptNetPluginConfigFile, acn.OptNetPluginConfigFileAlias, platform.K8SNetConfigPath+string(os.PathSeparator)+defaultCNINetworkConfigFileName, "Set network plugin configuration file absolute path") //nolint:gocritic // Preserve the exact default path.
	cli.String(fs, acn.OptCreateDefaultExtNetworkType, acn.OptCreateDefaultExtNetworkTypeAlias, "", "Create default external network for windows platform with the specified type (l2bridge)")
	cli.Bool(fs, acn.OptTelemetry, acn.OptTelemetryAlias, true, "Set to false to disable telemetry. This is deprecated in favor of cns_config.json")
	cli.String(fs, acn.OptHttpConnectionTimeout, acn.OptHttpConnectionTimeoutAlias, "5", "Set HTTP connection timeout in seconds to be used by http client in CNS")
	cli.String(fs, acn.OptHttpResponseHeaderTimeout, acn.OptHttpResponseHeaderTimeoutAlias, "120", "Set HTTP response header timeout in seconds to be used by http client in CNS")
	cli.String(fs, acn.OptPrivateEndpoint, acn.OptPrivateEndpointAlias, "", "Set private endpoint")
	cli.String(fs, acn.OptInfrastructureNetworkID, acn.OptInfrastructureNetworkIDAlias, "", "Set infrastructure network ID")
	cli.String(fs, acn.OptNodeID, acn.OptNodeIDAlias, "", "Set node name/ID")
	cli.Bool(fs, acn.OptManaged, acn.OptManagedAlias, false, "Set to true to enable managed mode. This is deprecated in favor of cns_config.json")
	cli.String(fs, acn.OptDebugCmd, acn.OptDebugCmdAlias, "", "Debug flag to retrieve IPconfigs, available values: assigned, available, all")
	cli.String(fs, acn.OptDebugArg, acn.OptDebugArgAlias, "", "Argument flag to be paired with the 'debugcmd' flag.")
	cli.String(fs, acn.OptCNSConfigPath, acn.OptCNSConfigPathAlias, "", "Path to cns config file")
	cli.Bool(fs, acn.OptTelemetryService, acn.OptTelemetryServiceAlias, false, "Flag to start telemetry service to receive telemetry events from CNI. Default, disabled.")
	cli.String(fs, acn.OptCNIConflistFilepath, acn.OptCNIConflistFilepathAlias, "", "Filepath to write CNI conflist when CNI conflist generation is enabled")
	cli.String(fs, acn.OptCNIConflistScenario, acn.OptCNIConflistScenarioAlias, "", "Scenario to generate CNI conflist for")
	return cmd
}

func bindOptions(cmd *cobra.Command) (*viper.Viper, error) {
	// An empty conflist flag must not override the value from the JSON file.
	for _, name := range []string{acn.OptCNIConflistFilepath, acn.OptCNIConflistScenario} {
		f := cmd.Flags().Lookup(name)
		if f.Value.String() == "" {
			f.Changed = false
		}
	}
	opts := viper.New()
	if err := opts.BindPFlags(cmd.Flags()); err != nil {
		return nil, err
	}
	return opts, nil
}
