// Copyright 2017 Microsoft. All rights reserved.
// MIT License

package main

import (
	"fmt"

	"github.com/Azure/azure-container-networking/cns"
	"github.com/Azure/azure-container-networking/cns/restserver"
	cnipodprovider "github.com/Azure/azure-container-networking/cns/stateprovider/cni"
	cnspodprovider "github.com/Azure/azure-container-networking/cns/stateprovider/cns"
	"github.com/Azure/azure-container-networking/store"
	"github.com/pkg/errors"
	"go.uber.org/zap"
)

// getPodInfoByIPProvider returns a PodInfoByIPProvider that reads endpoint state from the configured source
func getPodInfoByIPProvider(manageEndpointState bool, endpointStateStore store.KeyValueStore) (podInfoByIPProvider cns.PodInfoByIPProvider, err error) {
	switch {
	case manageEndpointState:
		zap.L().Info("Initializing from self managed endpoint store")
		podInfoByIPProvider, err = cnspodprovider.New(endpointStateStore)
		if err != nil {
			if errors.Is(err, store.ErrKeyNotFound) {
				zap.L().Info("[Azure CNS] No endpoint state found, skipping initializing CNS state")
			} else {
				return podInfoByIPProvider, errors.Wrap(err, "failed to create CNS PodInfoProvider")
			}
		}
	default:
		zap.L().Info("Initializing from CNI")
		podInfoByIPProvider, err = cnipodprovider.New()
		if err != nil {
			return podInfoByIPProvider, errors.Wrap(err, "failed to create CNI PodInfoProvider")
		}
	}
	return podInfoByIPProvider, nil
}

// PopulateCNSEndpointState initilizes CNS Endpoint State by Migrating the CNI state.
func PopulateCNSEndpointState(endpointStateStore store.KeyValueStore) error {
	zap.L().Info("State Migration is enabled")
	endpointState, err := cnspodprovider.MigrateCNISate()
	if err != nil {
		return errors.Wrap(err, "failed to create CNS Endpoint state from CNI")
	}
	err = endpointStateStore.Write(restserver.EndpointStoreKey, endpointState)
	if err != nil {
		return fmt.Errorf("failed to write endpoint state to store: %w", err)
	}
	return nil
}
