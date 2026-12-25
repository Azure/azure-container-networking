package restserver

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/Azure/azure-container-networking/cns"
	"github.com/Azure/azure-container-networking/cns/common"
	"github.com/Azure/azure-container-networking/cns/fakes"
	"github.com/Azure/azure-container-networking/cns/types"
	acn "github.com/Azure/azure-container-networking/common"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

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

const ephemeralCnsURL = "tcp://127.0.0.1:0"

func TestNCLifecycleAPIsRejectedInCRDMode(t *testing.T) {
	config := common.ServiceConfig{ChannelMode: cns.CRD}
	service, err := NewHTTPRestService(&config, &fakes.WireserverClientFake{},
		&fakes.WireserverProxyFake{}, &IPtablesProvider{}, &fakes.NMAgentClientFake{},
		nil, nil, nil, fakes.NewMockIMDSClient())
	require.NoError(t, err)
	service.Options[acn.OptCnsURL] = ephemeralCnsURL
	service.Options[acn.OptCnsPort] = "0"
	require.NoError(t, service.Init(&config))
	mux := service.Listener.GetMux()

	// Each rejection is decoded with the response type the route's handler returns, which is what callers decode.
	createNC := func(out *cns.CreateNetworkContainerResponse) cns.Response { return out.Response }
	tests := []struct {
		path   string
		decode func(*testing.T, *httptest.ResponseRecorder) cns.Response
	}{
		{cns.CreateOrUpdateNetworkContainer, decodeAs(createNC)},
		{cns.V2Prefix + cns.CreateOrUpdateNetworkContainer, decodeAs(createNC)},
		{cns.DeleteNetworkContainer, decodeAs(func(out *cns.DeleteNetworkContainerResponse) cns.Response { return out.Response })},
		{cns.V2Prefix + cns.DeleteNetworkContainer, decodeAs(func(out *cns.DeleteNetworkContainerResponse) cns.Response { return out.Response })},
		{cns.SetOrchestratorType, decodeAs(func(out *cns.Response) cns.Response { return *out })},
		{cns.V2Prefix + cns.SetOrchestratorType, decodeAs(func(out *cns.Response) cns.Response { return *out })},
		{cns.PublishNetworkContainer, decodeAs(func(out *cns.PublishNetworkContainerResponse) cns.Response { return out.Response })},
		{cns.UnpublishNetworkContainer, decodeAs(func(out *cns.UnpublishNetworkContainerResponse) cns.Response { return out.Response })},
		{cns.NetworkContainersURLPath, decodeAs(func(out *cns.PostNetworkContainersResponse) cns.Response { return out.Response })},
	}
	for _, tt := range tests {
		t.Run(tt.path, func(t *testing.T) {
			w := httptest.NewRecorder()
			mux.ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), http.MethodPost, tt.path, strings.NewReader("{}")))
			require.Equal(t, http.StatusForbidden, w.Code)
			resp := tt.decode(t, w)
			assert.Equal(t, types.InvalidRequest, resp.ReturnCode)
			assert.Contains(t, resp.Message, "disabled")
		})
	}

	t.Run("GET networkcontainers is allowed", func(t *testing.T) {
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequestWithContext(t.Context(), http.MethodGet, cns.NetworkContainersURLPath, http.NoBody))
		require.Equal(t, http.StatusOK, w.Code)
		var out cns.GetAllNetworkContainersResponse
		require.NoError(t, json.NewDecoder(w.Body).Decode(&out)) //nolint:musttag // response types use their existing Go field names as JSON keys
		assert.Equal(t, types.Success, out.Response.ReturnCode)
	})

	t.Run("internal SetNodeOrchestrator is allowed", func(t *testing.T) {
		service.SetNodeOrchestrator(&cns.SetOrchestratorTypeRequest{OrchestratorType: cns.KubernetesCRD, NodeID: "node"})
		assert.Equal(t, cns.KubernetesCRD, service.state.OrchestratorType)
		assert.Equal(t, "node", service.state.NodeID)
	})
}

func decodeAs[T any](get func(*T) cns.Response) func(*testing.T, *httptest.ResponseRecorder) cns.Response {
	return func(t *testing.T, w *httptest.ResponseRecorder) cns.Response {
		t.Helper()
		var out T
		require.NoError(t, json.NewDecoder(w.Body).Decode(&out))
		return get(&out)
	}
}

func TestRejectInCRDModePassThrough(t *testing.T) {
	tests := []struct {
		name        string
		channelMode string
		methods     []string
		method      string
	}{
		{name: "crd unlisted method", channelMode: cns.CRD, methods: []string{http.MethodPost}, method: http.MethodGet},
		{name: "direct", channelMode: cns.Direct, method: http.MethodPost},
		{name: "managed", channelMode: cns.Managed, method: http.MethodPost},
		{name: "azurehost", channelMode: cns.AzureHost, method: http.MethodPost},
		{name: "multitenantcrd", channelMode: cns.MultiTenantCRD, method: http.MethodPost},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			called := false
			next := func(http.ResponseWriter, *http.Request) { called = true }
			req := httptest.NewRequestWithContext(t.Context(), tt.method, cns.CreateOrUpdateNetworkContainer, http.NoBody)
			rejectInCRDMode(tt.channelMode, next, flatRejection, tt.methods...)(httptest.NewRecorder(), req)
			assert.True(t, called)
		})
	}
}
