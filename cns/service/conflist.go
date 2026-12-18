// Copyright 2017 Microsoft. All rights reserved.
// MIT License

package main

import (
	"fmt"

	"github.com/Azure/azure-container-networking/cns/cniconflist"
	"github.com/Azure/azure-container-networking/cns/configuration"
	"github.com/Azure/azure-container-networking/cns/restserver"
	acnfs "github.com/Azure/azure-container-networking/internal/fs"
	"github.com/pkg/errors"
)

// envVarEnableCNIConflistGeneration enables cni conflist generation if set (value doesn't matter)
const envVarEnableCNIConflistGeneration = "CNS_ENABLE_CNI_CONFLIST_GENERATION"

var (
	errMissingConflistPath     = errors.New("missing CNI conflist path")
	errUnknownConflistScenario = errors.New("unable to generate cni conflist for unknown scenario")
)

type cniConflistScenario string

const (
	scenarioV4Overlay             cniConflistScenario = "v4overlay"
	scenarioDualStackOverlay      cniConflistScenario = "dualStackOverlay"
	scenarioOverlay               cniConflistScenario = "overlay"
	scenarioCilium                cniConflistScenario = "cilium"
	scenarioSWIFT                 cniConflistScenario = "swift"
	scenarioAzurecniChainedCilium cniConflistScenario = "azurecni-chained-cilium"
)

func newConflistGenerator(cnsconfig *configuration.CNSConfig, mode, path, scenario string) (restserver.CNIConflistGenerator, error) {
	if !shouldGenerateConflist(cnsconfig.EnableCNIConflistGeneration, mode, scenario) {
		return nil, nil
	}
	if path == "" {
		path = cnsconfig.CNIConflistFilepath
	}
	if path == "" {
		return nil, errMissingConflistPath
	}
	writer, err := acnfs.NewAtomicWriter(path)
	if err != nil {
		return nil, errors.Wrap(err, "unable to create atomic writer to generate cni conflist")
	}
	if scenario == "" {
		scenario = cnsconfig.CNIConflistScenario
	}
	cnsSocketPath := ""
	if cnsconfig.EnableIPAMUnixSocket {
		cnsSocketPath = restserver.IPAMUnixSocketPath
	}

	switch cniConflistScenario(scenario) {
	case scenarioV4Overlay:
		return &cniconflist.V4OverlayGenerator{Writer: writer, CNSSocketPath: cnsSocketPath}, nil
	case scenarioDualStackOverlay:
		return &cniconflist.DualStackOverlayGenerator{Writer: writer, CNSSocketPath: cnsSocketPath}, nil
	case scenarioOverlay:
		return &cniconflist.OverlayGenerator{Writer: writer, CNSSocketPath: cnsSocketPath}, nil
	case scenarioCilium:
		return &cniconflist.CiliumGenerator{Writer: writer, CNSSocketPath: cnsSocketPath}, nil
	case scenarioSWIFT:
		return &cniconflist.SWIFTGenerator{Writer: writer, CNSSocketPath: cnsSocketPath}, nil
	case scenarioAzurecniChainedCilium:
		return &cniconflist.AzureCNIChainedCiliumGenerator{Writer: writer, CNSSocketPath: cnsSocketPath}, nil
	default:
		return nil, fmt.Errorf("%w: %s", errUnknownConflistScenario, scenario)
	}
}
