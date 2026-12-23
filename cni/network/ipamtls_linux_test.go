package network

import (
	"crypto/tls"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Azure/azure-container-networking/cns"
	"github.com/Azure/azure-container-networking/cns/ipamtls"
	"github.com/stretchr/testify/require"
)

func TestPluginIPAMMTLS(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("credential ownership requires root")
	}
	dir := t.TempDir()
	creds, err := (ipamtls.Config{}).Prepare(dir, true)
	require.NoError(t, err)
	cfg := nwCfg
	cfg.CNSSocketPath = filepath.Join(dir, "cns-mtls.sock")
	cfg.CNSIPAMMTLS = &creds.Client
	cfg.DisableAsyncDelete = true
	cmd := *args
	cmd.StdinData = cfg.Serialize()

	var lc net.ListenConfig
	listener, err := lc.Listen(t.Context(), "unix", cfg.CNSSocketPath)
	require.NoError(t, err)
	var adds, deletes atomic.Int32
	server := &http.Server{ReadHeaderTimeout: time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case cns.RequestIPConfigs:
			adds.Add(1)
			_, _ = io.WriteString(w, `{"PodIPInfo":[{"PodIPConfig":{"IPAddress":"10.0.2.10","PrefixLength":24},
				"NetworkContainerPrimaryIPConfig":{"IPSubnet":{"IPAddress":"10.0.2.4","PrefixLength":24},"GatewayIPAddress":"10.0.2.1"},
				"HostPrimaryIPInfo":{"Subnet":"10.0.1.0/24","PrimaryIP":"10.0.1.4","Gateway":"10.0.1.1"}}]}`)
		case cns.ReleaseIPConfigs:
			deletes.Add(1)
			_, _ = io.WriteString(w, `{}`)
		default:
			http.NotFound(w, r)
		}
	})}
	go func() { _ = server.Serve(tls.NewListener(listener, creds.Server)) }()
	t.Cleanup(func() { _ = server.Close() })

	plugin := GetTestResources()
	plugin.ipamInvoker = nil
	require.NoError(t, plugin.Add(&cmd))
	// DEL must build its own client from the conflist, as in a separate CNI process.
	plugin.ipamInvoker = nil
	require.NoError(t, plugin.Delete(&cmd))
	require.EqualValues(t, 1, adds.Load())
	require.EqualValues(t, 1, deletes.Load())

	require.NoError(t, server.Close())
	original := watcherPath
	t.Cleanup(func() { watcherPath = original })
	watcherPath = t.TempDir()
	cfg.DisableAsyncDelete = false
	cmd.StdinData = cfg.Serialize()
	plugin.ipamInvoker = nil
	require.NoError(t, plugin.Delete(&cmd))
	pending, err := os.ReadFile(filepath.Join(watcherPath, cmd.ContainerID))
	require.NoError(t, err)
	require.Equal(t, GetEndpointID(&cmd), string(pending))
}
