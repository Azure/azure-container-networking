package restserver

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/Azure/azure-container-networking/cns"
	"github.com/Azure/azure-container-networking/cns/fakes"
	"github.com/Azure/azure-container-networking/cns/types"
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

func TestRejectInCRDMode(t *testing.T) {
	tests := []struct {
		name        string
		channelMode string
		methods     []string
		method      string
		wantCalled  bool
	}{
		{name: "crd rejects all methods", channelMode: cns.CRD, method: http.MethodPost},
		{name: "crd rejects listed method", channelMode: cns.CRD, methods: []string{http.MethodPost}, method: http.MethodPost},
		{name: "crd allows unlisted method", channelMode: cns.CRD, methods: []string{http.MethodPost}, method: http.MethodGet, wantCalled: true},
		{name: "direct allows", channelMode: cns.Direct, method: http.MethodPost, wantCalled: true},
		{name: "managed allows", channelMode: cns.Managed, method: http.MethodPost, wantCalled: true},
		{name: "azurehost allows", channelMode: cns.AzureHost, method: http.MethodPost, wantCalled: true},
		{name: "multitenantcrd allows", channelMode: cns.MultiTenantCRD, method: http.MethodPost, wantCalled: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			called := false
			next := func(http.ResponseWriter, *http.Request) { called = true }

			req := httptest.NewRequestWithContext(context.Background(), tt.method, cns.CreateOrUpdateNetworkContainer, http.NoBody)
			w := httptest.NewRecorder()
			rejectInCRDMode(tt.channelMode, next, tt.methods...)(w, req)

			assert.Equal(t, tt.wantCalled, called)
			if tt.wantCalled {
				return
			}
			assert.Equal(t, http.StatusForbidden, w.Code)
			var resp cns.Response
			require.NoError(t, json.NewDecoder(w.Body).Decode(&resp))
			assert.Equal(t, types.InvalidRequest, resp.ReturnCode)
			assert.Contains(t, resp.Message, "disabled")
		})
	}
}
