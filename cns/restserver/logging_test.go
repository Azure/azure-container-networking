package restserver

import (
	"encoding/json"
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
)

type ipamTraceRecorder struct {
	ai.TelemetryHandle
	reports []ai.Report
}

func (r *ipamTraceRecorder) TrackLog(report ai.Report) { r.reports = append(r.reports, report) }
func (*ipamTraceRecorder) Flush()                      {}

func TestIPAMTraces(t *testing.T) {
	dir := t.TempDir()
	client := &ipamTraceRecorder{}
	cfg := logger.Config{AppInsights: &cores.AppInsightsConfig{}}
	out := logger.Output{Target: log.TargetLogfile, Directory: dir}
	z, _, closeLogger, err := logger.New(cfg, out, &logger.TelemetryConfig{Client: client}, nil)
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
	responseJSON, err := json.Marshal(resp)
	require.NoError(t, err)
	require.Equal(t, "response response="+string(responseJSON), response.Message)
}
