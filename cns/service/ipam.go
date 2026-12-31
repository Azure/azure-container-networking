package main

import (
	"fmt"

	cnsclient "github.com/Azure/azure-container-networking/cns/client"
	"github.com/Azure/azure-container-networking/cns/configuration"
	"github.com/Azure/azure-container-networking/cns/ipamtls"
	"github.com/Azure/azure-container-networking/cns/restserver"
	"github.com/pkg/errors"
	"go.uber.org/zap"
)

type ipamEndpoint struct {
	path        string
	credentials ipamtls.Credentials
}

func configureIPAM(z *zap.Logger, socket, conflist bool, files ipamtls.Files, prepare func(ipamtls.Files, bool) (ipamtls.Credentials, error)) (ipamEndpoint, error) {
	generate, enforce, err := configuration.IPAMMTLSFlags()
	if err != nil {
		return ipamEndpoint{}, fmt.Errorf("reading IPAM mTLS flags: %w", err)
	}
	if enforce && (!socket || !conflist) {
		return ipamEndpoint{}, fmt.Errorf("%w: IPAM mTLS requires the Unix socket and CNS conflist generation", ipamtls.ErrInvalidConfig)
	}
	if generate || enforce {
		credentials, err := prepare(files, generate)
		if err != nil && (enforce || errors.Is(err, ipamtls.ErrInvalidConfig)) {
			return ipamEndpoint{}, fmt.Errorf("preparing IPAM mTLS: %w", err)
		}
		if err != nil {
			z.Warn("IPAM certificate generation failed", zap.Error(err))
		}
		if enforce {
			return ipamEndpoint{path: ipamtls.SocketPath, credentials: credentials}, nil
		}
	}
	if socket {
		return ipamEndpoint{path: restserver.IPAMUnixSocketPath}, nil
	}
	return ipamEndpoint{}, nil
}

func (e ipamEndpoint) newPodDeleteClient() (*cnsclient.Client, error) {
	if e.credentials.ClientTLS != nil {
		client, err := cnsclient.NewWithIPAMTLS("", e.path, e.credentials.ClientTLS, cnsReqTimeout)
		return client, errors.Wrap(err, "creating IPAM mTLS client")
	}
	client, err := cnsclient.NewWithUnixSocket("", e.path, cnsReqTimeout)
	return client, errors.Wrap(err, "creating IPAM client")
}
