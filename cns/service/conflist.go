// Copyright 2017 Microsoft. All rights reserved.
// MIT License

package main

import (
	"fmt"
	"os"

	"github.com/Azure/azure-container-networking/cns/cniconflist"
	"github.com/Azure/azure-container-networking/cns/ipamtls"
	"github.com/Azure/azure-container-networking/cns/restserver"
	acnfs "github.com/Azure/azure-container-networking/internal/fs"
	"github.com/pkg/errors"
)

// envVarEnableCNIConflistGeneration enables cni conflist generation if set (value doesn't matter)
const envVarEnableCNIConflistGeneration = "CNS_ENABLE_CNI_CONFLIST_GENERATION"

var errUnknownConflistScenario = errors.New("unable to generate cni conflist for unknown scenario")

type cniConflistScenario string

const (
	scenarioV4Overlay             cniConflistScenario = "v4overlay"
	scenarioDualStackOverlay      cniConflistScenario = "dualStackOverlay"
	scenarioOverlay               cniConflistScenario = "overlay"
	scenarioCilium                cniConflistScenario = "cilium"
	scenarioSWIFT                 cniConflistScenario = "swift"
	scenarioAzurecniChainedCilium cniConflistScenario = "azurecni-chained-cilium"
)

func conflistEnabled(configured bool) bool {
	_, enabled := os.LookupEnv(envVarEnableCNIConflistGeneration)
	return configured || enabled
}

func newConflistGenerator(path string, scenario cniConflistScenario, socketPath string, client *ipamtls.ClientConfig) (restserver.CNIConflistGenerator, error) {
	writer, err := acnfs.NewAtomicWriter(path)
	if err != nil {
		return nil, errors.Wrap(err, "unable to create atomic writer to generate cni conflist")
	}

	switch scenario {
	case scenarioOverlay, scenarioV4Overlay, scenarioDualStackOverlay:
		return &cniconflist.OverlayGenerator{Writer: writer, CNSSocketPath: socketPath, CNSIPAMMTLS: client}, nil
	case scenarioCilium:
		return &cniconflist.CiliumGenerator{Writer: writer, CNSSocketPath: socketPath, CNSIPAMMTLS: client}, nil
	case scenarioSWIFT:
		return &cniconflist.SWIFTGenerator{Writer: writer, CNSSocketPath: socketPath, CNSIPAMMTLS: client}, nil
	case scenarioAzurecniChainedCilium:
		return &cniconflist.AzureCNIChainedCiliumGenerator{Writer: writer, CNSSocketPath: socketPath, CNSIPAMMTLS: client}, nil
	default:
		return nil, fmt.Errorf("%w: %s", errUnknownConflistScenario, scenario)
	}
}
