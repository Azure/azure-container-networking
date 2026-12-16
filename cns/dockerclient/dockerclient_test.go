package dockerclient

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/Azure/azure-container-networking/cns/logger"
	"github.com/Azure/azure-container-networking/cns/wireserver"
	"github.com/stretchr/testify/require"
)

func setupLogger(t *testing.T) {
	t.Helper()
	previous := logger.Log
	testLogger, err := logger.New("dockerclient", 0, 0, t.TempDir())
	require.NoError(t, err)
	logger.Log = testLogger
	t.Cleanup(func() {
		testLogger.Close()
		logger.Log = previous
	})
}

func TestNetworkNameInRequestPath(t *testing.T) {
	setupLogger(t)
	var requests atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.URL.Path != "/networks/azure-vnet_1.2" {
			t.Errorf("unexpected network path: %q", r.URL.Path)
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()
	c := &Client{connectionURL: server.URL}

	require.NoError(t, c.NetworkExists("azure-vnet_1.2"))
	for _, name := range []string{"", "one/two", ".", "one%20two", "one?two"} {
		require.ErrorContains(t, c.NetworkExists(name), "invalid Docker network name")
		require.ErrorContains(t, c.DeleteNetwork(t.Context(), name), "invalid Docker network name")
	}
	require.EqualValues(t, 1, requests.Load())
}

func TestCreateNetworkPreservesSubnet(t *testing.T) {
	setupLogger(t)
	const subnet = "2001:0DB8:0001::/64"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var cfg NetworkConfiguration
		if err := json.NewDecoder(r.Body).Decode(&cfg); err != nil {
			t.Error(err)
		}
		if len(cfg.IPAM.Config) != 1 || cfg.IPAM.Config[0].Subnet != subnet {
			t.Errorf("unexpected IPAM configuration: %+v", cfg.IPAM.Config)
		}
		w.WriteHeader(http.StatusCreated)
	}))
	defer server.Close()
	c := &Client{connectionURL: server.URL}
	require.NoError(t, c.CreateNetwork(t.Context(), "azure-vnet", &wireserver.InterfaceInfo{Subnet: subnet}, map[string]any{OptDisableSnat: true}))
}

type cleanupInterfaces struct {
	err error
}

func (f cleanupInterfaces) GetInterfaces(ctx context.Context) (*wireserver.GetInterfacesResult, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return nil, f.err
}

func TestDeleteNetworkFinishesCleanupAfterDisconnect(t *testing.T) {
	setupLogger(t)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cancel()
		w.WriteHeader(http.StatusNoContent)
	}))
	defer server.Close()
	stop := errors.New("reached interface lookup")
	c := &Client{connectionURL: server.URL, wscli: cleanupInterfaces{err: stop}}
	require.ErrorIs(t, c.DeleteNetwork(ctx, "azure-vnet"), stop)
}
