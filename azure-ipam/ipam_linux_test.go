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
	"go.uber.org/zap"
)

func TestDelegatedIPAMMTLS(t *testing.T) {
	dir := t.TempDir()
	creds := externalCredentials(t, dir)
	socket := filepath.Join(dir, "cns.sock")
	var lc net.ListenConfig
	listener, err := lc.Listen(t.Context(), "unix", socket)
	require.NoError(t, err)
	defer listener.Close()

	var adds, deletes atomic.Int32
	server := &http.Server{ReadHeaderTimeout: time.Second, Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.TLS == nil || len(r.TLS.VerifiedChains) == 0 {
			t.Error("missing verified client certificate")
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case cns.RequestIPConfigs:
			adds.Add(1)
			resp, err := (&MockCNSClient{}).RequestIPs(r.Context(), cns.IPConfigsRequest{InfraContainerID: "happyArgsDual"})
			if err != nil {
				t.Error(err)
				return
			}
			if err := json.NewEncoder(w).Encode(resp); err != nil {
				t.Error(err)
			}
		case cns.ReleaseIPConfigs:
			deletes.Add(1)
			_, _ = io.WriteString(w, `{}`)
		default:
			http.NotFound(w, r)
		}
	})}
	defer server.Close()
	go func() { _ = server.Serve(tls.NewListener(listener, creds.Server)) }()

	data, err := json.Marshal(map[string]any{
		"cniVersion": "1.0.0", "cnsSocketPath": socket, "cnsIPAMMTLS": creds.Client,
	})
	require.NoError(t, err)
	plugin, err := NewPlugin(zap.NewNop(), &MockCNSClient{}, io.Discard)
	require.NoError(t, err)
	args := buildArgs("happyArgsDual", happyPodArgs, data)
	require.NoError(t, plugin.CmdAdd(args))
	require.NoError(t, plugin.CmdDel(args))
	require.EqualValues(t, 1, adds.Load())
	require.EqualValues(t, 1, deletes.Load())
}

// External files let the test run without a root-owned host directory.
func externalCredentials(t *testing.T, dir string) ipamtls.Credentials {
	t.Helper()
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	ca := &x509.Certificate{
		Subject: pkix.Name{CommonName: "IPAM test CA"}, IsCA: true, BasicConstraintsValid: true,
		KeyUsage: x509.KeyUsageCertSign, NotBefore: time.Now().Add(-time.Minute), NotAfter: time.Now().Add(time.Hour),
	}
	der, err := x509.CreateCertificate(rand.Reader, ca, ca, &caKey.PublicKey, caKey)
	require.NoError(t, err)
	settings := ipamtls.Settings{
		TLSCAFilePath: filepath.Join(dir, "ca.pem"), TLSCertificatePath: filepath.Join(dir, "server.pem"),
		TLSClientCertificatePath: filepath.Join(dir, "client.pem"), ServerName: "ipam.example.test",
	}
	require.NoError(t, os.WriteFile(settings.TLSCAFilePath, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), 0o600))
	for path, role := range map[string]x509.ExtKeyUsage{
		settings.TLSCertificatePath:       x509.ExtKeyUsageServerAuth,
		settings.TLSClientCertificatePath: x509.ExtKeyUsageClientAuth,
	} {
		key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
		require.NoError(t, err)
		leaf := &x509.Certificate{
			NotBefore: ca.NotBefore, NotAfter: ca.NotAfter, DNSNames: []string{settings.ServerName},
			KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{role},
		}
		cert, err := x509.CreateCertificate(rand.Reader, leaf, ca, &key.PublicKey, caKey)
		require.NoError(t, err)
		private, err := x509.MarshalPKCS8PrivateKey(key)
		require.NoError(t, err)
		bundle := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: cert})
		bundle = append(bundle, pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: private})...)
		require.NoError(t, os.WriteFile(path, bundle, 0o600))
	}
	creds, err := ipamtls.Prepare(settings, false, "")
	require.NoError(t, err)
	return creds
}
