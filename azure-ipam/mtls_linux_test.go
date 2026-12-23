//go:build integration

package main

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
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
	"go.uber.org/zap"
)

func TestDelegatedIPAMMTLS(t *testing.T) {
	dir := t.TempDir()
	credentials := testIPAMCredentials(t, dir)
	socket := filepath.Join(dir, "cns.sock")
	var lc net.ListenConfig
	listener, err := lc.Listen(t.Context(), "unix", socket)
	require.NoError(t, err)
	mock := &MockCNSClient{}
	reply, err := mock.RequestIPs(t.Context(), cns.IPConfigsRequest{InfraContainerID: "happyArgsDual"})
	require.NoError(t, err)
	var adds, deletes atomic.Int32
	server := &http.Server{
		ReadHeaderTimeout: time.Second,
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.TLS == nil || len(r.TLS.VerifiedChains) == 0 {
				t.Error("missing client authentication")
			}
			switch r.URL.Path {
			case cns.RequestIPConfigs:
				adds.Add(1)
				_ = json.NewEncoder(w).Encode(reply)
			case cns.ReleaseIPConfigs:
				deletes.Add(1)
				_ = json.NewEncoder(w).Encode(cns.Response{})
			default:
				http.NotFound(w, r)
			}
		}),
	}
	go func() { _ = server.Serve(tls.NewListener(listener, credentials.Server)) }()
	t.Cleanup(func() { _ = server.Close() })
	plugin, err := NewPlugin(zap.NewNop(), mock, &cniResultsWriter{})
	require.NoError(t, err)
	run := func(name string) (error, error) {
		t.Helper()
		cfg := *credentials.Client
		cfg.ServerName = name
		data, err := json.Marshal(map[string]any{"cniVersion": "1.0.0", "cnsSocketPath": socket, "cnsIPAMMTLS": cfg})
		require.NoError(t, err)
		args := buildArgs("happyArgsDual", happyPodArgs, data)
		return plugin.CmdAdd(args), plugin.CmdDel(args)
	}
	addErr, delErr := run(credentials.Client.ServerName)
	require.NoError(t, addErr)
	require.NoError(t, delErr)
	addErr, delErr = run("wrong.test")
	require.Error(t, addErr)
	require.Error(t, delErr)
	require.EqualValues(t, 1, adds.Load())
	require.EqualValues(t, 1, deletes.Load())
}

func testIPAMCredentials(t *testing.T, dir string) ipamtls.Credentials {
	t.Helper()
	issuer, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	ca := &x509.Certificate{
		Subject: pkix.Name{CommonName: "test CA"},
		IsCA:    true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign,
		NotBefore: time.Now().Add(-time.Minute), NotAfter: time.Now().Add(time.Hour),
	}
	caDER, err := x509.CreateCertificate(rand.Reader, ca, ca, &issuer.PublicKey, issuer)
	require.NoError(t, err)
	path := filepath.Join(dir, "ca.pem")
	require.NoError(t, os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: caDER}), 0o600))
	issue := func(file string, usage x509.ExtKeyUsage) string {
		t.Helper()
		key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		require.NoError(t, err)
		leaf := &x509.Certificate{
			NotBefore: ca.NotBefore, NotAfter: ca.NotAfter,
			ExtKeyUsage: []x509.ExtKeyUsage{usage}, DNSNames: []string{"ipam.test"},
		}
		der, err := x509.CreateCertificate(rand.Reader, leaf, ca, &key.PublicKey, issuer)
		require.NoError(t, err)
		keyDER, err := x509.MarshalPKCS8PrivateKey(key)
		require.NoError(t, err)
		data := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
		data = append(data, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: keyDER})...)
		dest := filepath.Join(dir, file)
		require.NoError(t, os.WriteFile(dest, data, 0o600))
		return dest
	}
	settings := ipamtls.Settings{
		ServerName: "ipam.test", TLSCAFilePath: path,
		TLSCertificatePath:       issue("server.pem", x509.ExtKeyUsageServerAuth),
		TLSClientCertificatePath: issue("client.pem", x509.ExtKeyUsageClientAuth),
	}
	creds, err := settings.Prepare(false)
	require.NoError(t, err)
	return creds
}
