// Copyright 2017 Microsoft. All rights reserved.
// MIT License

package main

import (
	"context"
	"time"

	"github.com/Azure/azure-container-networking/cns"
	"github.com/Azure/azure-container-networking/cns/configuration"
	"github.com/Azure/azure-container-networking/cns/middlewares"
	"github.com/Azure/azure-container-networking/cns/restserver"
	"github.com/Azure/azure-container-networking/platform"
	"github.com/pkg/errors"
	"go.uber.org/zap"
)

type channelStartup struct {
	mode               string
	monitorHomeAZ      bool
	disableHostNCApipa bool
	beforeListeners    func(context.Context, *restserver.HTTPRestService) error
	afterListeners     func(context.Context, *restserver.HTTPRestService) error
}

func resolveChannel(cfg *configuration.CNSConfig, managed bool, flags configuration.ManagedSettings, z *zap.Logger, nma NodeInterrogator) channelStartup {
	channel := channelStartup{mode: cfg.ChannelMode}
	// --managed changes registration but preserves Direct monitoring and middleware.
	if cfg.ChannelMode == cns.Direct {
		channel.monitorHomeAZ = true
		interval := cfg.MellanoxMonitorIntervalSecs
		channel.beforeListeners = func(ctx context.Context, service *restserver.HTTPRestService) error {
			initializeDirect(ctx, service, interval)
			return nil
		}
	}
	if managed {
		channel.mode = cns.Managed
	}
	switch channel.mode {
	case cns.Managed:
		settings := managedSettings(cfg.ChannelMode, cfg.ManagedSettings, flags)
		channel.afterListeners = func(ctx context.Context, service *restserver.HTTPRestService) error {
			return startManaged(ctx, service, nma, settings)
		}
	case cns.CRD:
		// Neither the NNC conversion nor AKS SwiftV2 supports host-NC APIPA endpoints.
		channel.disableHostNCApipa = true
		channel.beforeListeners = func(ctx context.Context, service *restserver.HTTPRestService) error {
			return initializeCRD(ctx, z, service, cfg)
		}
	case cns.AzureHost:
		manageEndpointState := cfg.ManageEndpointState
		channel.beforeListeners = func(ctx context.Context, service *restserver.HTTPRestService) error {
			return initializeAzureHost(ctx, service, manageEndpointState)
		}
		// Fetch IPs and publish the conflist only after CNS can serve CNI requests.
		channel.afterListeners = func(ctx context.Context, service *restserver.HTTPRestService) error {
			service.StartNodeSubnet(ctx)
			return nil
		}
	case cns.MultiTenantCRD:
		enableIPv6 := cfg.EnableIPv6Multitenancy
		enableHomeAZ := cfg.EnableHomeAZMultitenancy
		interval := time.Duration(cfg.SyncHostNCVersionIntervalMs) * time.Millisecond
		channel.beforeListeners = func(ctx context.Context, service *restserver.HTTPRestService) error {
			if err := InitializeMultiTenantController(ctx, service, enableIPv6, interval); err != nil {
				return errors.Wrap(err, "failed to start multiTenantController")
			}
			if enableHomeAZ {
				return errors.Wrap(createOrUpdateNodeInfoCRDForMultiTenant(ctx), "failed to create or update NodeInfo CRD for multi-tenant")
			}
			return nil
		}
	}
	return channel
}

func pollHostNCVersion(ctx context.Context, interval time.Duration, syncVersion func(context.Context)) {
	ticks := time.Tick(interval)
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticks:
			timedCtx, cancel := context.WithTimeout(ctx, interval)
			syncVersion(timedCtx)
			cancel()
		}
	}
}

func managedSettings(configuredMode string, settings, flags configuration.ManagedSettings) configuration.ManagedSettings {
	if configuredMode == cns.Managed {
		return settings
	}
	flags.NodeSyncIntervalInSeconds = settings.NodeSyncIntervalInSeconds
	return flags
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
	provider, err := getPodInfoByIPProvider(manageEndpointState, service.EndpointStateStore)
	if err != nil {
		return errors.Wrap(err, "[Azure CNS] Failed to get PodInfoByIPProvider")
	}
	return errors.Wrap(service.InitializeNodeSubnet(ctx, provider), "[Azure CNS] Failed to initialize node subnet")
}
