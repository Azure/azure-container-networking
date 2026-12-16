// Copyright 2017 Microsoft. All rights reserved.
// MIT License

package main

import (
	"context"
	"fmt"

	"github.com/Azure/azure-container-networking/cns/common"
	"github.com/Azure/azure-container-networking/cns/configuration"
	"github.com/Azure/azure-container-networking/cns/grpc"
	"github.com/Azure/azure-container-networking/cns/logger"
	"github.com/Azure/azure-container-networking/cns/restserver"
	restserverv2 "github.com/Azure/azure-container-networking/cns/restserver/v2"
	"github.com/pkg/errors"
	"go.uber.org/zap"
)

const (
	defaultLocalServerIP   = "localhost"
	defaultLocalServerPort = "10090"
)

func startListeners(ctx context.Context, z *zap.Logger, service *restserver.HTTPRestService, config *common.ServiceConfig, grpcSettings configuration.GRPCSettings, enablePprof bool) error {
	if grpcSettings.Enable {
		// Define gRPC server settings
		settings := grpc.ServerSettings{
			IPAddress: grpcSettings.IPAddress,
			Port:      grpcSettings.Port,
		}

		// Initialize CNS service
		cnsService := &grpc.CNS{Logger: z}

		// Create a new gRPC server
		server, grpcErr := grpc.NewServer(settings, cnsService, z)
		if grpcErr != nil {
			return errors.Wrap(grpcErr, "[Listener] Could not initialize gRPC server")
		}

		// Start the gRPC server
		go func() {
			if grpcErr := server.Start(); grpcErr != nil {
				logger.Log.Errorf("[Listener] Could not start gRPC server: %v", grpcErr)
				return
			}
		}()
	}

	logger.Log.Printf("[Azure CNS] Start HTTP Remote server")
	if enablePprof {
		service.RegisterPProfEndpoints()
	}
	if err := service.Start(config); err != nil {
		return fmt.Errorf("Failed to start CNS, err:%w.\n", err) //nolint:revive,staticcheck // Preserve the startup log message.
	}

	// if user does not provide cns url by -c option, then start http local server
	// TODO: we will deprecated -c option in next phase and start local server in any case
	if config.Server.EnableLocalServer {
		logger.Log.Printf("[Azure CNS] Start HTTP local server")

		var localServerURL string
		if config.Server.Port != "" {
			localServerURL = fmt.Sprintf("%s:%s", defaultLocalServerIP, config.Server.Port)
		} else {
			localServerURL = fmt.Sprintf("%s:%s", defaultLocalServerIP, defaultLocalServerPort)
		}

		httpLocalRestService := restserverv2.New(service)
		if httpLocalRestService != nil {
			go func() {
				err := httpLocalRestService.Start(ctx, localServerURL)
				if err != nil {
					logger.Log.Errorf("Failed to start local echo server, err:%v.\n", err)
					return
				}
			}()
		}
	}
	return nil
}
