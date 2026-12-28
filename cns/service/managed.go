// Copyright 2017 Microsoft. All rights reserved.
// MIT License

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"runtime"
	"time"

	"github.com/Azure/azure-container-networking/cns"
	"github.com/Azure/azure-container-networking/cns/configuration"
	"github.com/Azure/azure-container-networking/cns/logger"
	acn "github.com/Azure/azure-container-networking/common"
	"github.com/avast/retry-go/v4"
	"github.com/pkg/errors"
)

const (
	dncAPIVersion = "?api-version=2018-03-01"
	// 720 * acn.FiveSeconds sec sleeps = 1Hr
	maxRetryNodeRegister = 720
)

var (
	errMissingManagedSettings = errors.New("[Azure CNS] Missing required values to run in managed mode")
	errDNCRegistration        = errors.New("[Azure CNS] Failed to register node, DNC replied with http status code")
)

func startManaged(ctx context.Context, service cns.HTTPService, nmaClient NodeInterrogator, settings configuration.ManagedSettings) error {
	privateEndpoint, infravnet, nodeID := settings.PrivateEndpoint, settings.InfrastructureNetworkID, settings.NodeID
	if privateEndpoint == "" || infravnet == "" || nodeID == "" {
		return fmt.Errorf("%w: PrivateEndpoint: %s InfrastructureNetworkID: %s NodeID: %s",
			errMissingManagedSettings, privateEndpoint, infravnet, nodeID)
	}

	service.SetOption(acn.OptPrivateEndpoint, privateEndpoint)
	service.SetOption(acn.OptInfrastructureNetworkID, infravnet)
	service.SetOption(acn.OptNodeID, nodeID)

	if err := registerNode(ctx, http.DefaultClient, service, privateEndpoint, infravnet, nodeID, nmaClient); err != nil {
		return fmt.Errorf("[Azure CNS] Registering Node failed with error: %w PrivateEndpoint: %s InfrastructureNetworkID: %s NodeID: %s",
			err, privateEndpoint, infravnet, nodeID)
	}
	interval := time.Duration(settings.NodeSyncIntervalInSeconds) * time.Second
	if interval <= 0 {
		return nil
	}
	go func() {
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				service.SyncNodeStatus(privateEndpoint, infravnet, nodeID, json.RawMessage{})
			}
		}
	}()
	return nil
}

// NodeInterrogator is functionality necessary to read information about nodes.
// It is intended to be strictly read-only.
type NodeInterrogator interface {
	SupportedAPIs(context.Context) ([]string, error)
}

type httpDoer interface {
	Do(req *http.Request) (*http.Response, error)
}

// RegisterNode - Tries to register node with DNC when CNS is started in managed DNC mode
func registerNode(ctx context.Context, httpClient httpDoer, httpRestService cns.HTTPService, dncEP, infraVnet, nodeID string, ni NodeInterrogator) error {
	logger.Log.Printf("[Azure CNS] Registering node %s with Infrastructure Network: %s PrivateEndpoint: %s", nodeID, infraVnet, dncEP)

	var (
		numCPU              = runtime.NumCPU()
		url                 = fmt.Sprintf(acn.RegisterNodeURLFmt, dncEP, infraVnet, nodeID, dncAPIVersion)
		nodeRegisterRequest cns.NodeRegisterRequest
	)

	nodeRegisterRequest.NumCores = numCPU
	supportedApis, retErr := ni.SupportedAPIs(ctx)

	if retErr != nil {
		return errors.Wrap(retErr, fmt.Sprintf("[Azure CNS] Failed to retrieve SupportedApis from NMagent of node %s with Infrastructure Network: %s PrivateEndpoint: %s",
			nodeID, infraVnet, dncEP))
	}

	// To avoid any null-pointer de-referencing errors.
	if supportedApis == nil {
		supportedApis = []string{}
	}

	nodeRegisterRequest.NmAgentSupportedApis = supportedApis

	// CNS tries to register Node for maximum of an hour.
	err := retry.Do(func() error {
		return errors.Wrap(sendRegisterNodeRequest(ctx, httpClient, httpRestService, nodeRegisterRequest, url), "failed to sendRegisterNodeRequest")
	}, retry.Context(ctx), retry.Delay(acn.FiveSeconds), retry.Attempts(maxRetryNodeRegister), retry.DelayType(retry.FixedDelay))

	return errors.Wrap(err, fmt.Sprintf("[Azure CNS] Failed to register node %s after maximum reties for an hour with Infrastructure Network: %s PrivateEndpoint: %s",
		nodeID, infraVnet, dncEP))
}

// sendRegisterNodeRequest func helps in registering the node until there is an error.
func sendRegisterNodeRequest(ctx context.Context, httpClient httpDoer, httpRestService cns.HTTPService, nodeRegisterRequest cns.NodeRegisterRequest, registerURL string) error {
	var body bytes.Buffer
	err := json.NewEncoder(&body).Encode(nodeRegisterRequest) //nolint:musttag // DNC uses the existing Go field names.
	if err != nil {
		logger.Log.Errorf("Failed to register node while encoding json failed with non-retryable err %v", err)
		return errors.Wrap(retry.Unrecoverable(err), "failed to sendRegisterNodeRequest")
	}

	request, err := http.NewRequestWithContext(ctx, http.MethodPost, registerURL, &body)
	if err != nil {
		return errors.Wrap(err, "failed to build request")
	}

	request.Header.Set("Content-Type", "application/json")
	response, err := httpClient.Do(request)
	if err != nil {
		return errors.Wrap(err, "http request failed")
	}

	defer response.Body.Close()

	if response.StatusCode != http.StatusOK {
		err = fmt.Errorf("%w %d", errDNCRegistration, response.StatusCode)
		logger.Log.Errorf("%s", err.Error())
		return errors.Wrap(err, "failed to sendRegisterNodeRequest")
	}

	var req cns.SetOrchestratorTypeRequest
	err = json.NewDecoder(response.Body).Decode(&req) //nolint:musttag // DNC uses the existing Go field names.
	if err != nil {
		logger.Log.Errorf("decoding Node Register response json failed with err %v", err)
		return errors.Wrap(err, "failed to sendRegisterNodeRequest")
	}
	httpRestService.SetNodeOrchestrator(&req)

	logger.Log.Printf("[Azure CNS] Node Registered")
	return nil
}
