package main

import (
	"os"
	"testing"

	"github.com/Azure/azure-container-networking/cns"
	"github.com/stretchr/testify/require"
)

func TestWindowsConflistOptIn(t *testing.T) {
	t.Setenv(envVarEnableCNIConflistGeneration, "")
	require.NoError(t, os.Unsetenv(envVarEnableCNIConflistGeneration))
	require.False(t, shouldGenerateConflist(false, cns.CRD, "swift"))
	require.False(t, shouldGenerateConflist(false, cns.AzureHost, ""))
	require.True(t, shouldGenerateConflist(true, cns.CRD, ""))

	t.Setenv(envVarEnableCNIConflistGeneration, "")
	require.True(t, shouldGenerateConflist(false, cns.CRD, ""))
}
