package main

import (
	"os"
	"testing"

	"github.com/Azure/azure-container-networking/cns"
	"github.com/stretchr/testify/require"
)

func TestConflistGenerationByMode(t *testing.T) {
	t.Setenv(envVarEnableCNIConflistGeneration, "")
	require.NoError(t, os.Unsetenv(envVarEnableCNIConflistGeneration))
	for _, tt := range []struct {
		name     string
		mode     string
		scenario string
		enabled  bool
		required bool
	}{
		{name: "CRD", mode: cns.CRD, required: true},
		{name: "AzureHost", mode: cns.AzureHost, required: true},
		{name: "Direct", mode: cns.Direct},
		{name: "Managed", mode: cns.Managed},
		{name: "MultiTenantCRD", mode: cns.MultiTenantCRD},
		{name: "MultiTenantCRD opt-in", mode: cns.MultiTenantCRD, enabled: true, required: true},
		{name: "explicit scenario", mode: cns.Direct, scenario: "swift", required: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			require.Equal(t, tt.required, shouldGenerateConflist(tt.enabled, tt.mode, tt.scenario))
		})
	}

	t.Setenv(envVarEnableCNIConflistGeneration, "")
	require.True(t, shouldGenerateConflist(false, cns.MultiTenantCRD, ""))
}
