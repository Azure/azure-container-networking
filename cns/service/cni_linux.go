package main

import (
	"os"

	"github.com/Azure/azure-container-networking/cns"
)

func shouldGenerateConflist(enabled bool, mode, scenarioArg string) bool {
	if mode == cns.CRD || mode == cns.AzureHost || scenarioArg != "" {
		return true
	}
	_, set := os.LookupEnv(envVarEnableCNIConflistGeneration)
	return mode == cns.MultiTenantCRD && (enabled || set)
}
