package restserver

import (
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Azure/azure-container-networking/cns"
	"github.com/Azure/azure-container-networking/cns/common"
	"github.com/Azure/azure-container-networking/cns/fakes"
	acn "github.com/Azure/azure-container-networking/common"
	"github.com/Azure/azure-container-networking/processlock"
	"github.com/Azure/azure-container-networking/store"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func NewHTTPTestService(t *testing.T, config common.ServiceConfig) *HTTPRestService {
	t.Helper()
	endpoints, err := store.NewJsonFileStore(
		filepath.Join(t.TempDir(), "azure-endpoints.json"),
		processlock.NewMockFileLock(false),
		nil,
	)
	require.NoError(t, err)
	s, err := NewHTTPRestService(
		&config,
		&fakes.WireserverClientFake{},
		nil,
		nil,
		nil,
		endpoints,
		nil,
		nil,
		nil,
	)
	require.NoError(t, err)
	s.SetOption(acn.OptCnsURL, "tcp://127.0.0.1:0")
	s.SetOption(acn.OptCnsPort, "")
	require.NoError(t, s.Init(&config))
	t.Cleanup(s.Stop)
	return s
}

func TestRemoteHTTPContract(t *testing.T) {
	s := NewHTTPTestService(t, common.ServiceConfig{ChannelMode: cns.Direct})

	// Compare the wire responses with the same handlers on the original Go mux.
	legacy := http.NewServeMux()
	legacy.HandleFunc(cns.NumberOfCPUCoresPath, s.getNumberOfCPUCores)
	legacy.HandleFunc(cns.V2Prefix+cns.GetRNCSupport, s.getRNCSupport)
	legacy.HandleFunc(cns.RequestIPConfigs, s.RequestIPConfigsHandler)
	legacy.HandleFunc(cns.EndpointPath, s.EndpointHandlerAPI)
	legacy.HandleFunc(cns.V2Prefix+cns.EndpointPath, s.EndpointHandlerAPI)

	for _, tc := range []struct {
		method string
		target string
		body   string
	}{
		{http.MethodGet, "/hostcpucores", ""},
		{http.MethodGet, "/hostcpu%63ores", ""},
		{http.MethodHead, "/hostcpucores", ""},
		{http.MethodOptions, "/v0.2/rncsupport", ""},
		{"CUSTOM", "/v0.2/rncsupport", ""},
		{http.MethodPost, "/network/requestipconfigs", "{"},
		{http.MethodGet, "/network/requestipconfigs", "{}"},
		{http.MethodPost, "/v0.2/network/requestipconfigs", "{"},
		{http.MethodPost, "/network%2Frequestipconfigs", "{"},
		{http.MethodPost, "/network//requestipconfigs?x=1", "{"},
		{http.MethodGet, "/network/endpoints?x=1", ""},
		{http.MethodGet, "/network/endpoints/", ""},
		{http.MethodGet, "/network/endpoints/a%2Fb", ""},
		{http.MethodDelete, "/v0.2/network/endpoints/a/b", ""},
		{http.MethodGet, "/hostcpucores/", ""},
		{http.MethodGet, "/debug/pprof/", ""},
	} {
		t.Run(tc.method+" "+tc.target, func(t *testing.T) {
			serve := func(h http.Handler) *httptest.ResponseRecorder {
				req := httptest.NewRequestWithContext(
					t.Context(),
					tc.method,
					tc.target,
					strings.NewReader(tc.body),
				)
				response := httptest.NewRecorder()
				h.ServeHTTP(response, req)
				return response
			}
			want, got := serve(legacy), serve(s.Listener.GetMux())
			assert.Equal(t, want.Code, got.Code)
			assert.Equal(t, want.Result().Header, got.Result().Header)
			assert.Equal(t, want.Body.String(), got.Body.String())
		})
	}

	s.RegisterPProfEndpoints()
	response := httptest.NewRecorder()
	req := httptest.NewRequestWithContext(
		t.Context(),
		http.MethodGet,
		"/debug/pprof/",
		http.NoBody,
	)
	s.Listener.GetMux().ServeHTTP(response, req)
	assert.Equal(t, http.StatusOK, response.Code)
}

func setMockNMAgent(h *HTTPRestService, m *fakes.NMAgentClientFake) func() {
	// this is a hack that exists because the tests are too DRY, so the setup
	// logic has ossified in TestMain

	// save the previous value of the NMAgent so that it can be restored by the
	// cleanup function
	prev := h.nma

	// set the NMAgent to what was requested
	h.nma = m

	// return a cleanup function that will restore NMAgent back to what it was
	return func() {
		h.nma = prev
	}
}

func setWireserverProxy(h *HTTPRestService, w *fakes.WireserverProxyFake) func() {
	prev := h.wsproxy
	h.wsproxy = w
	return func() {
		h.wsproxy = prev
	}
}
