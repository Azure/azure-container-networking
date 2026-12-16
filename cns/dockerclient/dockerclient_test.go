package dockerclient

import (
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/Azure/azure-container-networking/cns/logger"
	"github.com/stretchr/testify/require"
)

func TestNetworkNameInRequestPath(t *testing.T) {
	testLogger, err := logger.New("dockerclient", 0, 0, t.TempDir())
	require.NoError(t, err)
	logger.Log = testLogger
	t.Cleanup(func() {
		testLogger.Close()
		logger.Log = nil
	})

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
