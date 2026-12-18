package main

import "os"

func shouldGenerateConflist(enabled bool, _, _ string) bool {
	_, set := os.LookupEnv(envVarEnableCNIConflistGeneration)
	return enabled || set
}
