package main

import (
	"bytes"
	"testing"

	acn "github.com/Azure/azure-container-networking/common"
	"github.com/Azure/azure-container-networking/internal/cli"
	"github.com/Azure/azure-container-networking/log"
	"github.com/Azure/azure-container-networking/platform"
	"github.com/spf13/pflag"
	"github.com/stretchr/testify/require"
)

func TestDeploymentFlags(t *testing.T) {
	t.Setenv("LOG_LEVEL", "debug")
	for _, tt := range []struct {
		name, store, path string
		args              []string
	}{
		{name: "Linux", store: platform.CNMRuntimePath},
		{
			name: "Windows", store: "/k/", path: `C:\etc\azure-cns\cns_config.json`,
			args: []string{"-o", "/k", "-storefilepath", "/k/", "-config-path", `C:\etc\azure-cns\cns_config.json`},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			cmd := newCommand()
			args := append([]string{"-c", "tcp://127.0.0.1:10090", "-t", "stdoutfile"}, tt.args...)
			require.NoError(t, cli.Parse(cmd, args))
			opts, err := bindOptions(cmd)
			require.NoError(t, err)
			require.Equal(t, tt.path, opts.GetString(acn.OptCNSConfigPath))
			require.Equal(t, tt.store, opts.GetString(acn.OptStoreFileLocation))
			require.Equal(t, "tcp://127.0.0.1:10090", opts.GetString(acn.OptCnsURL))
			require.Equal(t, log.TargetStdOutAndLogFile, logTargets[opts.GetString(acn.OptLogTarget)])
			require.Equal(t, log.LevelInfo, logLevels[opts.GetString(acn.OptLogLevel)])
			require.True(t, opts.GetBool(acn.OptTelemetry))
		})
	}
}

func TestFlagPrecedence(t *testing.T) {
	cmd := newCommand()
	args := []string{
		"--log-level=bad", "-l", "DEBUG", "--httpcontimeout", "-10",
		"-debugarg", "--help", "-cniconflist", "path", "--cni-conflist-filepath=",
		"--cniconflistscenario=dualStackOverlay", "-managed", "--m=F", "-dt", "false", "-unknown",
	}
	require.NoError(t, cli.Parse(cmd, args))
	opts, err := bindOptions(cmd)
	require.NoError(t, err)
	opts.SetDefault(acn.OptCNIConflistFilepath, "from-file")
	opts.SetDefault(acn.OptCNIConflistScenario, "overlay")
	require.Equal(t, "from-file", opts.GetString(acn.OptCNIConflistFilepath))
	require.Equal(t, "dualStackOverlay", opts.GetString(acn.OptCNIConflistScenario))
	require.Equal(t, log.LevelDebug, logLevels[opts.GetString(acn.OptLogLevel)])
	require.Equal(t, "-10", opts.GetString(acn.OptHttpConnectionTimeout))
	require.Equal(t, "--help", opts.GetString(acn.OptDebugArg))
	require.False(t, opts.GetBool(acn.OptManaged))
	require.True(t, opts.GetBool(acn.OptTelemetry))
	require.Equal(t, []string{"false", "-unknown"}, cmd.Flags().Args())
}

func TestFlagErrors(t *testing.T) {
	for _, tt := range []struct {
		name string
		args []string
		want string
	}{
		{"unknown", []string{"-vv"}, "flag provided but not defined: -vv"},
		{"missing", []string{"--cp"}, "flag needs an argument: -cp"},
		{"bad syntax", []string{"-=x"}, "bad flag syntax: -=x"},
		{"bad boolean", []string{"--ts=no"}, `invalid boolean value "no" for -ts: parse error`},
		{"help stops parsing", []string{"-l", "bad", "-h=false", "-bad"}, pflag.ErrHelp.Error()},
	} {
		t.Run(tt.name, func(t *testing.T) {
			require.EqualError(t, cli.Parse(newCommand(), tt.args), tt.want)
		})
	}

	var stdout bytes.Buffer
	cmd := newCommand()
	cmd.SetOut(&stdout)
	require.Error(t, cli.Parse(cmd, []string{"-e", "fileIpam", "-v"}))
	require.Equal(t, "Invalid value 'fileipam' for argument 'environment'.\n\n", stdout.String())
}
