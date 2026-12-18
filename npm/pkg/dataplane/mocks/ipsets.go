package mocks

import (
	"testing"

	"github.com/Azure/azure-container-networking/common"
	"github.com/Azure/azure-container-networking/npm/pkg/dataplane"
	"github.com/Azure/azure-container-networking/npm/pkg/dataplane/ipsets"
	"github.com/Azure/azure-container-networking/npm/pkg/dataplane/policies"
	"github.com/Azure/azure-container-networking/npm/util"
	"github.com/stretchr/testify/require"
)

// NewDataPlaneWithMockIO runs the real set manager without touching the host network.
func NewDataPlaneWithMockIO(t testing.TB) *dataplane.DataPlane {
	t.Helper()
	calls := append(policies.GetBootupTestCalls(), ipsets.GetResetTestCalls()...)
	io := common.NewMockIOShim(calls)
	if test, ok := t.(*testing.T); ok {
		test.Cleanup(func() { io.VerifyCalls(test, calls) })
	}
	dp, err := dataplane.NewDataPlane("local", io, &dataplane.Config{
		IPSetManagerCfg: &ipsets.IPSetManagerCfg{IPSetMode: ipsets.ApplyOnNeed, NetworkName: "azure"},
		PolicyManagerCfg: &policies.PolicyManagerCfg{
			NodeIP:               "10.0.0.1",
			PolicyMode:           policies.IPSetPolicyMode,
			PlaceAzureChainFirst: util.PlaceAzureChainFirst,
		},
	}, t.Context().Done())
	require.NoError(t, err)
	return dp
}
