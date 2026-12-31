// Copyright 2017 Microsoft. All rights reserved.
// MIT License

package main

import (
	"context"

	"github.com/Azure/azure-container-networking/cns"
	"github.com/Azure/azure-container-networking/cns/configuration"
	"github.com/Azure/azure-container-networking/cns/middlewares"
	"github.com/Azure/azure-container-networking/cns/restserver"
	"github.com/Azure/azure-container-networking/platform"
	"github.com/pkg/errors"
)

type channelConfig struct {
	mode    string
	direct  bool
	managed configuration.ManagedSettings
}

// The --managed flag changes the service mode but preserves Direct monitoring
// and middleware. A Managed configuration takes precedence over the CLI values.
func resolveChannel(mode string, managed bool, settings, flags configuration.ManagedSettings) channelConfig {
	channel := channelConfig{mode: mode, direct: mode == cns.Direct, managed: settings}
	if managed && mode != cns.Managed {
		channel.mode = cns.Managed
		channel.managed = flags
		channel.managed.NodeSyncIntervalInSeconds = settings.NodeSyncIntervalInSeconds
	}
	return channel
}

func initializeDirect(ctx context.Context, service cns.HTTPService, monitorIntervalSecs int) {
	if platform.HasMellanoxAdapter() {
		go platform.MonitorAndSetMellanoxRegKeyPriorityVLANTag(ctx, monitorIntervalSecs)
	}

	// Only standalone SwiftV2 uses RequestIPConfigs in Direct mode.
	service.AttachIPConfigsHandlerMiddleware(&middlewares.StandaloneSWIFTv2Middleware{})
}

func initializeAzureHost(ctx context.Context, service *restserver.HTTPRestService, manageEndpointState bool) error {
	if !manageEndpointState {
		return errors.New("ManageEndpointState must be set to true for AzureHost mode")
	}

	cns.GlobalPodInfoScheme = cns.InfraIDPodInfoScheme
	provider, err := getPodInfoByIPProvider(manageEndpointState, service.EndpointStateStore, service.Log())
	if err != nil {
		return errors.Wrap(err, "[Azure CNS] Failed to get PodInfoByIPProvider")
	}
	return errors.Wrap(service.InitializeNodeSubnet(ctx, provider), "[Azure CNS] Failed to initialize node subnet")
}
