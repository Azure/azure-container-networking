package restserver

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	ai "github.com/Azure/azure-container-networking/aitelemetry"
	"github.com/Azure/azure-container-networking/cns"
	"github.com/Azure/azure-container-networking/cns/common"
	"github.com/Azure/azure-container-networking/cns/logger/v2"
	cores "github.com/Azure/azure-container-networking/cns/logger/v2/cores"
	"github.com/Azure/azure-container-networking/log"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zaptest/observer"
)

type ipamTraceRecorder struct {
	ai.TelemetryHandle
	reports []ai.Report
}

func (r *ipamTraceRecorder) TrackLog(report ai.Report) { r.reports = append(r.reports, report) }
func (*ipamTraceRecorder) Flush()                      {}
func (*ipamTraceRecorder) Close(int)                   {}

func TestResponseLogger(t *testing.T) {
	core, entries := observer.New(zap.InfoLevel)
	z := zap.New(core)
	service := &HTTPRestService{Service: &cns.Service{Service: &common.Service{Logger: z}}}
	service.respondJSON(httptest.NewRecorder(), 200, make(chan int))
	require.Equal(t, 1, entries.FilterMessage("could not write json response").Len())
}

func TestIPAMTraces(t *testing.T) {
	dir := t.TempDir()
	client := &ipamTraceRecorder{}
	cfg := logger.Config{AppInsights: &cores.AppInsightsConfig{}}
	out := logger.Output{Target: log.TargetLogfile, Directory: dir}
	z, _, closeLogger, err := logger.New(cfg, out, &logger.TelemetryConfig{
		Open:   func() (ai.TelemetryHandle, error) { return client, nil },
		Traces: cfg.AppInsights,
	}, nil)
	t.Cleanup(closeLogger)
	require.NoError(t, err)
	service := &HTTPRestService{Service: &cns.Service{Service: &common.Service{Logger: z}}}
	req := cns.IPConfigsRequest{
		PodInterfaceID:      "pod-iface",
		InfraContainerID:    "container",
		OrchestratorContext: json.RawMessage(`{"podName":"example"}`),
	}
	resp := &cns.IPConfigsResponse{Response: cns.Response{Message: strings.Repeat("x", 9000) + "end"}}

	z.Debug("trace only")
	service.logRequest("requestIPConfigsHandler", req, nil)
	service.logResponse("requestIPConfigsHandler", req, resp, resp.Response.ReturnCode, nil)
	closeLogger()

	require.Len(t, client.reports, 3)
	require.Equal(t, ai.DebugLevel, client.reports[0].Level)
	require.Equal(t, ai.DebugLevel.String(), client.reports[0].CustomDimensions["Level"])
	local, err := os.ReadFile(filepath.Join(dir, "azure-cns.log"))
	require.NoError(t, err)
	require.NotContains(t, string(local), "trace only")

	requestJSON, err := json.Marshal(req)
	require.NoError(t, err)
	for _, report := range client.reports[1:] {
		require.Equal(t, "requestIPConfigsHandler", report.CustomDimensions["operation"])
		require.JSONEq(t, string(requestJSON), report.CustomDimensions["request"])
	}
	response := client.reports[2]
	require.Equal(t, resp.Response.ReturnCode.String(), response.CustomDimensions["code"])
	require.True(t, strings.HasSuffix(response.CustomDimensions["response"], " [truncated]"))
	wantJSON := `{"podIPInfo":null,"response":{"ReturnCode":0,"Message":"` + resp.Response.Message + `"},"podConfigurations":{}}`
	require.Equal(t, "response response="+wantJSON, response.Message)
}
