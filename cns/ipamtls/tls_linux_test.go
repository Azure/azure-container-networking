package ipamtls_test

import (
	"crypto/tls"
	"crypto/x509"
	"os"
	"testing"
	"time"

	"github.com/Azure/azure-container-networking/cns/ipamtls"
	"github.com/Azure/azure-container-networking/internal/ipamtlstest"
	"github.com/stretchr/testify/require"
)

func TestExternalCredentials(t *testing.T) {
	t.Parallel()
	a := ipamtlstest.New(t)
	settings := a.Settings
	original, err := os.ReadFile(settings.TLSClientCertificatePath)
	require.NoError(t, err)
	loaded, err := ipamtls.Prepare(settings, false)
	require.NoError(t, err)
	require.Equal(t, tls.RequireAndVerifyClientCert, loaded.Server.ClientAuth)
	require.Equal(t, "cns-ipam.local", loaded.Client.ServerName)
	_, err = ipamtls.Prepare(settings, true)
	require.Error(t, err)
	after, err := os.ReadFile(settings.TLSClientCertificatePath)
	require.NoError(t, err)
	require.Equal(t, original, after)

	expired := a.Issue(t, time.Now().Add(-time.Minute), x509.ExtKeyUsageClientAuth)
	shared := a.Issue(t, time.Now().Add(time.Minute), x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth)
	otherCA := ipamtlstest.New(t).Settings.TLSCAFilePath
	for _, tt := range []struct {
		name   string
		change func(*ipamtls.Settings)
	}{
		{"incomplete", func(s *ipamtls.Settings) { s.TLSCertificatePath = "" }},
		{"relative", func(s *ipamtls.Settings) { s.TLSClientCertificatePath = "client.pem" }},
		{"server name", func(s *ipamtls.Settings) { s.ServerName = "other.local" }},
		{"role", func(s *ipamtls.Settings) { s.TLSClientCertificatePath = s.TLSCertificatePath }},
		{"key reuse", func(s *ipamtls.Settings) { s.TLSClientCertificatePath, s.TLSCertificatePath = shared, shared }},
		{"expired", func(s *ipamtls.Settings) { s.TLSClientCertificatePath = expired }},
		{"different CA", func(s *ipamtls.Settings) { s.TLSCAFilePath = otherCA }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			s := settings
			tt.change(&s)
			_, err := ipamtls.Prepare(s, false)
			require.Error(t, err)
		})
	}
}
