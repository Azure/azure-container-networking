package main

import (
	"crypto/tls"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Azure/azure-container-networking/cns"
	"github.com/Azure/azure-container-networking/cns/ipamtls"
	"github.com/Azure/azure-container-networking/internal/ipamtlstest"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
)

func TestPluginMTLSAddAndDel(t *testing.T) {
	t.Parallel()
	credentials, err := ipamtls.Prepare(ipamtlstest.New(t).Settings, false)
	require.NoError(t, err)
	path := filepath.Join(t.TempDir(), "cns-mtls.sock")
	var lc net.ListenConfig
	listener, err := lc.Listen(t.Context(), "unix", path)
	require.NoError(t, err)
	var adds, deletes atomic.Int32
	server := &http.Server{ReadHeaderTimeout: time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case cns.RequestIPConfigs:
			adds.Add(1)
			_, _ = io.WriteString(w, `{"PodIPInfo":[{"PodIPConfig":{"IPAddress":"10.0.0.9"},"NetworkContainerPrimaryIPConfig":{"IPSubnet":{"PrefixLength":24}}}]}`)
		case cns.ReleaseIPConfigs:
			deletes.Add(1)
			_, _ = io.WriteString(w, `{}`)
		default:
			http.NotFound(w, r)
		}
	})}
	go func() { _ = server.Serve(tls.NewListener(listener, credentials.Server)) }()
	t.Cleanup(func() { _ = server.Close() })
	plugin, err := NewPlugin(zap.NewNop(), &MockCNSClient{}, io.Discard)
	require.NoError(t, err)
	cfg := netConf{CNSSocketPath: path, CNSIPAMMTLS: credentials.Client}
	cfg.CNIVersion = "1.0.0"
	data, err := json.Marshal(cfg)
	require.NoError(t, err)
	args := buildArgs("happyArgsDual", happyPodArgs, data)
	require.NoError(t, plugin.CmdAdd(args))
	require.NoError(t, plugin.CmdDel(args))
	require.EqualValues(t, 1, adds.Load())
	require.EqualValues(t, 1, deletes.Load())

	args.StdinData = []byte(`{"cnsIPAMMTLS":{}}`)
	require.Error(t, plugin.CmdAdd(args))
	require.Error(t, plugin.CmdDel(args))
	args.StdinData = []byte(`{"cnsSocketPath":"/var/run/azure-cns/cns-mtls.sock"}`)
	require.Error(t, plugin.CmdAdd(args))
	require.Error(t, plugin.CmdDel(args))
}
