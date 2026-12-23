package main

import (
	"errors"

	"github.com/Azure/azure-container-networking/cns/configuration"
	"github.com/Azure/azure-container-networking/cns/ipamtls"
	"github.com/Azure/azure-container-networking/cns/logger"
)

func configureIPAMTLS(settings ipamtls.Settings, socket, generateConflist bool) (ipamtls.Credentials, error) {
	generate, enforce, err := configuration.IPAMTLSFlags()
	if err != nil || (!generate && !enforce) {
		return ipamtls.Credentials{}, err
	}
	if enforce && (!socket || !generateConflist) {
		return ipamtls.Credentials{}, errors.New("IPAM mTLS requires the Unix socket and CNS conflist generation")
	}
	credentials, err := ipamtls.Prepare(settings, generate)
	if enforce {
		return credentials, err
	}
	if err != nil {
		logger.Warnf("IPAM certificate generation failed: %v", err)
	}
	return ipamtls.Credentials{}, nil
}
