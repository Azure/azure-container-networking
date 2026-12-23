package main

import (
	"errors"
	"fmt"

	"github.com/Azure/azure-container-networking/cns/configuration"
	"github.com/Azure/azure-container-networking/cns/ipamtls"
	"github.com/Azure/azure-container-networking/cns/restserver"
	"go.uber.org/zap"
)

type ipamEndpoint struct {
	path   string
	client *ipamtls.ClientConfig
}

func configureIPAM(z *zap.Logger, socket, conflist bool, files ipamtls.Files) (ipamtls.Credentials, error) {
	generate, enforce, err := configuration.IPAMMTLSFlags()
	if err != nil {
		return ipamtls.Credentials{}, err
	}
	if !generate && !enforce {
		return ipamtls.Credentials{}, nil
	}
	if enforce && (!socket || !conflist) {
		return ipamtls.Credentials{}, errors.New("IPAM mTLS requires the Unix socket and CNS conflist generation")
	}
	credentials, err := ipamtls.Prepare(files, generate)
	if !enforce {
		if err != nil {
			z.Warn("IPAM certificate generation failed", zap.Error(err))
		}
		return ipamtls.Credentials{}, nil
	}
	if err != nil {
		return ipamtls.Credentials{}, fmt.Errorf("preparing IPAM mTLS: %w", err)
	}
	return credentials, nil
}

func clientEndpoint(socket bool, client *ipamtls.ClientConfig) ipamEndpoint {
	if client != nil {
		return ipamEndpoint{path: ipamtls.SocketPath, client: client}
	}
	if socket {
		return ipamEndpoint{path: restserver.IPAMUnixSocketPath}
	}
	return ipamEndpoint{}
}
