// Copyright 2017 Microsoft. All rights reserved.
// MIT License

package main

import (
	"fmt"

	"github.com/Azure/azure-container-networking/cns"
	"github.com/Azure/azure-container-networking/cns/logger"
	"github.com/Azure/azure-container-networking/cns/restserver"
	cnspodprovider "github.com/Azure/azure-container-networking/cns/stateprovider/cns"
	"github.com/Azure/azure-container-networking/store"
	"github.com/pkg/errors"
)

func getPodInfoByIPProvider(endpointStore store.KeyValueStore) (cns.PodInfoByIPProvider, error) {
	provider, err := cnspodprovider.New(endpointStore)
	// On first startup the provider has no endpoints to restore.
	if err != nil && !errors.Is(err, store.ErrKeyNotFound) {
		return nil, errors.Wrap(err, "failed to create CNS PodInfoProvider")
	}
	return provider, nil
}

// PopulateCNSEndpointState initilizes CNS Endpoint State by Migrating the CNI state.
func PopulateCNSEndpointState(endpointStateStore store.KeyValueStore) error {
	logger.Log.Printf("State Migration is enabled")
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
