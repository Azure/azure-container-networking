package restserver

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Azure/azure-container-networking/aitelemetry"
	"github.com/Azure/azure-container-networking/cns"
	"github.com/Azure/azure-container-networking/cns/dockerclient"
	"github.com/Azure/azure-container-networking/cns/logger"
	"github.com/Azure/azure-container-networking/cns/networkcontainers"
	"github.com/Azure/azure-container-networking/cns/nodesubnet"
	"github.com/Azure/azure-container-networking/cns/types"
	"github.com/Azure/azure-container-networking/cns/wireserver"
	acn "github.com/Azure/azure-container-networking/common"
	nma "github.com/Azure/azure-container-networking/nmagent"
	"github.com/Azure/azure-container-networking/platform"
	"github.com/Azure/azure-container-networking/store"
	"github.com/avast/retry-go/v4"
	"github.com/pkg/errors"
)

// This file contains the utility/helper functions called by either HTTP APIs or Exported/Internal APIs on HTTPRestService

// Get the network info from the service network state
func (service *HTTPRestService) getNetworkInfo(networkName string) (*networkInfo, bool) {
	service.RLock()
	defer service.RUnlock()
	networkInfo, found := service.state.Networks[networkName]

	return networkInfo, found
}

// Set the network info in the service network state
func (service *HTTPRestService) setNetworkInfo(networkName string, networkInfo *networkInfo) {
	service.Lock()
	defer service.Unlock()
	service.state.Networks[networkName] = networkInfo
}

func (service *HTTPRestService) SavePnpIDMacaddressMapping(ctx context.Context) error {
	// If mapping is already set, skip setting it again.
	if len(service.state.PnpIDByMacAddress) != 0 {
		return nil
	}
	p := platform.NewExecClient(nil)
	vfMacAddressMapping, err := platform.FetchMacAddressPnpIDMapping(ctx, p)
	if err != nil {
		return errors.Wrap(err, "failed to fetch MACAddressPnpIDMapping")
	}
	service.state.PnpIDByMacAddress = vfMacAddressMapping
	if err = service.saveState(); err != nil {
		logger.Errorf("Failed to save mapping to statefile: %v", err)
	}
	return nil
}

func (service *HTTPRestService) getPNPIDFromMacAddress(ctx context.Context, macAddress string) (string, error) {
	// If map is empty in state file, CNS needs to populate state file before it returns back the response
	if len(service.state.PnpIDByMacAddress) == 0 {
		if err := service.SavePnpIDMacaddressMapping(ctx); err != nil {
			return "", err
		}
	}
	if _, ok := service.state.PnpIDByMacAddress[macAddress]; !ok {
		return "", errors.New("Backend Network adapter not found")
	}
	return service.state.PnpIDByMacAddress[macAddress], nil
}

// Remove the network info from the service network state
func (service *HTTPRestService) removeNetworkInfo(networkName string) {
	service.Lock()
	defer service.Unlock()
	delete(service.state.Networks, networkName)
}

// saveState writes CNS state to persistent store.
func (service *HTTPRestService) saveState() error {
	// Skip if a store is not provided.
	if service.store == nil {
		logger.Printf("[Azure CNS] store not initialized.")
		return nil
	}

	// Update time stamp.
	service.state.TimeStamp = time.Now()
	err := service.store.Write(storeKey, &service.state)
	if err != nil {
		logger.Errorf("[Azure CNS] Failed to save state, err: %v", err)
	}

	return err
}

// restoreState restores CNS state from persistent store.
func (service *HTTPRestService) restoreState() error {
	logger.Printf("[Azure CNS] restoreState")

	if service.store == nil {
		logger.Printf("[Azure CNS]  store not initialized.")
	} else {
		// Read any persisted state.
		err := service.store.Read(storeKey, &service.state)
		if err != nil {
			if errors.Is(err, store.ErrKeyNotFound) {
				// Nothing to restore.
				logger.Printf("[Azure CNS]  No state to restore.\n") //nolint:staticcheck // TODO: migrate to zap
			} else {
				logger.Errorf("[Azure CNS]  Failed to restore state, err:%v. Removing azure-cns.json", err) //nolint:staticcheck // TODO: migrate to zap
				service.store.Remove()
			}
		} else {
			logger.Printf("[Azure CNS]  Restored state, %+v\n", service.state) //nolint:staticcheck // TODO: migrate to zap
			service.logInvalidRestoredLocalIPConfigurations()
		}
	}

	if service.Options[acn.OptManageEndpointState] == true {
		if service.EndpointStateStore == nil {
			return ErrStoreEmpty
		}
		err := service.EndpointStateStore.Read(EndpointStoreKey, &service.EndpointState)
		if err != nil {
			if errors.Is(err, store.ErrKeyNotFound) {
				// Nothing to restore.
				logger.Printf("[Azure CNS]  No endpoint state to restore.\n")
			} else {
				return fmt.Errorf("reading endpoint state: %w", err)
			}
		} else {
			//nolint:staticcheck // TODO: migrate to zap
			logger.Printf("[Azure CNS]  Restored endpoint state, %+v\n", service.EndpointState)
		}

		service.Lock()
		defer service.Unlock()
		if err := service.loadEndpointDeleteIntentsLocked(); err != nil {
			return err
		}
		if err := service.replayEndpointDeleteIntentsLocked(time.Now()); err != nil {
			return err
		}
	}
	return nil
}

// logInvalidRestoredLocalIPConfigurations logs (without mutating) any LocalIPConfiguration restored
// from the on-disk state file that fails address validation. Restored goal state is never re-validated
// by CreateNetworkContainerRequest.Validate() (it may have been written by an older CNS build that
// predates that check, or planted directly in the state file). We deliberately do not sanitize or clear
// the stored value here: doing so for just one invalid field (e.g. the gateway) would also destroy an
// otherwise-valid sibling field (e.g. the subnet), and an all-empty LocalIPConfiguration passes
// ValidateIPConfigurationAddresses trivially (every check is skipped for empty fields), silently
// exposing a zeroed-but-"valid" configuration to callers. Rejecting use of an invalid
// LocalIPConfiguration is instead enforced at each point that actually consumes it (e.g.
// CreateHostNCApipaEndpoint, and the Windows loopback adapter command boundary in
// cns/networkcontainers), which re-validate the untouched, original goal state before use.
func (service *HTTPRestService) logInvalidRestoredLocalIPConfigurations() {
	for ncID := range service.state.ContainerStatus {
		local := service.state.ContainerStatus[ncID].CreateNetworkContainerRequest.LocalIPConfiguration
		if err := cns.ValidateIPConfigurationAddresses(local, "LocalIPConfiguration"); err != nil {
			logger.Errorf("[Azure CNS] Restored NC %s has invalid LocalIPConfiguration: %v", ncID, err) //nolint:staticcheck // TODO: migrate to zap
		}
	}
}

func (service *HTTPRestService) saveNetworkContainerGoalState(req cns.CreateNetworkContainerRequest) (types.ResponseCode, string) { //nolint // legacy
	return service.saveNetworkContainerGoalStateWithVersionValidation(req, false)
}

func (service *HTTPRestService) saveNetworkContainerGoalStateWithVersionValidation(req cns.CreateNetworkContainerRequest, validateVersion bool) (types.ResponseCode, string) { //nolint // legacy
	// we don't want to overwrite what other calls may have written
	service.Lock()
	defer service.Unlock()

	returnCode, returnMessage := service.saveNetworkContainerGoalStateUntransacted(req, validateVersion, true)
	if returnCode != types.Success {
		return returnCode, returnMessage
	}
	_ = service.saveState()
	return 0, ""
}

// saveNetworkContainerGoalStates saves every NC goal of one NNC under one lock and persists the state once.
// It checks IP uniqueness for the whole goal, so the order of the NCs does not matter.
// If any NC goal fails, it restores the previous NC and IP pool state.
func (service *HTTPRestService) saveNetworkContainerGoalStates(goals []NetworkContainerGoal) (code types.ResponseCode, message string) {
	if len(goals) == 0 {
		return types.Success, ""
	}
	service.Lock()
	defer service.Unlock()

	if service.state.OrchestratorType == cns.KubernetesCRD {
		existing := make(map[string]cns.SecondaryIPConfig)
		incoming := make(map[string]cns.SecondaryIPConfig)
		for i := range goals {
			maps.Copy(existing, service.state.ContainerStatus[goals[i].Request.NetworkContainerid].CreateNetworkContainerRequest.SecondaryIPConfigs)
			for ipID := range goals[i].Request.SecondaryIPConfigs {
				if _, listed := incoming[ipID]; listed {
					return types.InconsistentIPConfigState, fmt.Sprintf("IP ID %s is in more than one NC goal", ipID)
				}
				incoming[ipID] = goals[i].Request.SecondaryIPConfigs[ipID]
			}
		}
		if code, message = validateUniqueSecondaryIPs(service.PodIPConfigState, existing, incoming); code != types.Success {
			return code, message
		}
	}

	containerStatus := maps.Clone(service.state.ContainerStatus)
	podIPConfigState := maps.Clone(service.PodIPConfigState)
	for i := range goals {
		if code, message = service.saveNetworkContainerGoalStateUntransacted(*goals[i].Request, goals[i].ValidateVersion, false); code != types.Success {
			service.state.ContainerStatus = containerStatus
			service.PodIPConfigState = podIPConfigState
			return code, message
		}
	}
	_ = service.saveState()
	return types.Success, ""
}

// saveNetworkContainerGoalStateUntransacted saves one NC goal. The caller holds the service lock and persists the state.
func (service *HTTPRestService) saveNetworkContainerGoalStateUntransacted(req cns.CreateNetworkContainerRequest, validateVersion, validateUniqueIPs bool) (types.ResponseCode, string) { //nolint // legacy
	var (
		hostVersion                string
		existingSecondaryIPConfigs map[string]cns.SecondaryIPConfig // uuid is key
		vfpUpdateComplete          bool
	)

	if service.state.ContainerStatus == nil {
		service.state.ContainerStatus = make(map[string]containerstatus)
	}

	existingNCStatus, ok := service.state.ContainerStatus[req.NetworkContainerid]
	if ok {
		hostVersion = existingNCStatus.HostVersion
		existingSecondaryIPConfigs = existingNCStatus.CreateNetworkContainerRequest.SecondaryIPConfigs
		vfpUpdateComplete = existingNCStatus.VfpUpdateComplete
		if validateVersion && req.Version != existingNCStatus.CreateNetworkContainerRequest.Version {
			incomingVersion, err := strconv.Atoi(req.Version)
			if err != nil {
				return types.UnsupportedNCVersion, fmt.Sprintf("invalid incoming NC version %q: %v", req.Version, err)
			}
			existingVersion, err := strconv.Atoi(existingNCStatus.CreateNetworkContainerRequest.Version)
			if err == nil && incomingVersion < existingVersion {
				return types.UnsupportedNCVersion, fmt.Sprintf("NC %s version decreased from %d to %d", req.NetworkContainerid, existingVersion, incomingVersion)
			}
		}
	}

	if validateUniqueIPs && service.state.OrchestratorType == cns.KubernetesCRD {
		if returnCode, message := validateUniqueSecondaryIPs(service.PodIPConfigState, existingSecondaryIPConfigs, req.SecondaryIPConfigs); returnCode != types.Success {
			return returnCode, message
		}
	}

	if req.NetworkContainerid == nodesubnet.NodeSubnetNCID {
		hostVersion = nodesubnet.NodeSubnetHostVersion
		vfpUpdateComplete = true
	}

	if hostVersion == "" {
		// Host version is the NC version from NMAgent, set it -1 to indicate no result from NMAgent yet.
		// TODO, query NMAgent and with aggresive time out and assign latest host version.
		hostVersion = "-1"
	}

	// Remove the auth token before saving the containerStatus to cns json file
	createNetworkContainerRequest := req
	createNetworkContainerRequest.AuthorizationToken = ""

	service.state.ContainerStatus[req.NetworkContainerid] = containerstatus{
		ID:                            req.NetworkContainerid,
		VMVersion:                     req.Version,
		CreateNetworkContainerRequest: createNetworkContainerRequest,
		HostVersion:                   hostVersion,
		VfpUpdateComplete:             vfpUpdateComplete,
	}

	switch req.NetworkContainerType {
	case cns.AzureContainerInstance:
		fallthrough
	case cns.Docker:
		fallthrough
	case cns.Kubernetes:
		fallthrough
	case cns.Basic:
		fallthrough
	case cns.JobObject:
		fallthrough
	case cns.COW, cns.BackendNICNC, cns.WebApps:
		switch service.state.OrchestratorType {
		case cns.Kubernetes:
			fallthrough
		case cns.ServiceFabric:
			fallthrough
		case cns.Batch:
			fallthrough
		case cns.DBforPostgreSQL:
			fallthrough
		case cns.AzureFirstParty:
			fallthrough
		case cns.WebApps, cns.BackendNICNC: // todo: Is WebApps an OrchastratorType or ContainerType?
			podInfo, err := cns.UnmarshalPodInfo(req.OrchestratorContext)
			if err != nil {
				errBuf := fmt.Sprintf("Unmarshalling %s failed with error %v", req.NetworkContainerType, err)
				return types.UnexpectedError, errBuf
			}

			orchestratorContext := podInfo.Name() + podInfo.Namespace()

			if service.state.ContainerIDByOrchestratorContext == nil {
				service.state.ContainerIDByOrchestratorContext = make(map[string]*ncList)
			}

			if _, ok := service.state.ContainerIDByOrchestratorContext[orchestratorContext]; !ok {
				service.state.ContainerIDByOrchestratorContext[orchestratorContext] = new(ncList)
			}

			ncs := service.state.ContainerIDByOrchestratorContext[orchestratorContext]
			ncs.Add(req.NetworkContainerid)

			logger.Printf("service.state.ContainerIDByOrchestratorContext[%s] is %+v", orchestratorContext, *service.state.ContainerIDByOrchestratorContext[orchestratorContext])

		case cns.KubernetesCRD:
			// Validate and Update the SecondaryIpConfig state
			returnCode, returnMesage := service.updateIPConfigsStateUntransacted(req, existingSecondaryIPConfigs, hostVersion)
			if returnCode != 0 {
				return returnCode, returnMesage
			}
		default:
			errMsg := fmt.Sprintf("Unsupported orchestrator type: %s", service.state.OrchestratorType)
			logger.Errorf("%s", errMsg) //nolint:staticcheck // will migrate to logger/v2
			return types.UnsupportedOrchestratorType, errMsg
		}

	default:
		errMsg := fmt.Sprintf("Unsupported network container type %s", req.NetworkContainerType)
		logger.Errorf("%s", errMsg) //nolint:staticcheck // will migrate to logger/v2
		return types.UnsupportedNetworkContainerType, errMsg
	}

	return 0, ""
}

// validateUniqueSecondaryIPs rejects an NC goal that gives a new IP ID an IP that another IP ID in the goal or the IP pool uses,
// or that changes the IP of an existing IP ID. Conflicts that exist only in the current pool do not block the goal.
// It compares IP strings as NNC conversion writes them.
func validateUniqueSecondaryIPs(current map[string]cns.IPConfigurationStatus, existing, incoming map[string]cns.SecondaryIPConfig) (code types.ResponseCode, message string) {
	owners := make(map[string]string, len(current)+len(incoming))
	for ipID := range current {
		_, inExisting := existing[ipID]
		if _, inIncoming := incoming[ipID]; inExisting && !inIncoming {
			continue // this goal deletes the IP ID
		}
		owners[current[ipID].IPAddress] = ipID
	}
	for ipID := range incoming {
		ip := incoming[ipID].IPAddress
		if state, exists := current[ipID]; exists {
			if state.IPAddress != ip {
				return types.InconsistentIPConfigState, fmt.Sprintf("IP ID %s cannot change IP from %s to %s", ipID, state.IPAddress, ip)
			}
			continue // the goal keeps this IP ID unchanged
		}
		if owner, taken := owners[ip]; taken {
			return types.InconsistentIPConfigState, fmt.Sprintf("duplicate IP %s for IP IDs %s and %s", ip, owner, ipID)
		}
		owners[ip] = ipID
	}
	return types.Success, ""
}

// This func will compute the deltaIpConfigState which needs to be updated (Added or Deleted) from the inmemory map
// Note: Also this func is an untransacted API as the caller will take a Service lock
func (service *HTTPRestService) updateIPConfigsStateUntransacted(
	req cns.CreateNetworkContainerRequest, existingSecondaryIPConfigs map[string]cns.SecondaryIPConfig, hostVersion string,
) (types.ResponseCode, string) {
	// parse the existingSecondaryIpConfigState to find the deleted Ips
	newIPConfigs := req.SecondaryIPConfigs
	tobeDeletedIPConfigs := make(map[string]cns.SecondaryIPConfig)

	// Populate the ToBeDeleted list, Secondary IPs which doesnt exist in New request anymore.
	// We will later remove them from the in-memory cache
	for secondaryIpId, existingIPConfig := range existingSecondaryIPConfigs {
		_, exists := newIPConfigs[secondaryIpId]
		if !exists {
			// IP got removed in the updated request, add it in tobeDeletedIps
			tobeDeletedIPConfigs[secondaryIpId] = existingIPConfig
		}
	}

	// Validate TobeDeletedIps are ready to be deleted.
	for ipID := range tobeDeletedIPConfigs {
		ipConfigStatus, exists := service.PodIPConfigState[ipID]
		if exists {
			// pod ip exists, validate if state is not assigned, else fail
			if ipConfigStatus.GetState() == types.Assigned {
				errMsg := fmt.Sprintf("Failed to delete an Assigned IP %v", ipConfigStatus)
				return types.InconsistentIPConfigState, errMsg
			}
		}
	}

	// now actually remove the deletedIPs
	for ipID := range tobeDeletedIPConfigs {
		returncode, errMsg := service.removeToBeDeletedIPStateUntransacted(ipID, true)
		if returncode != types.Success {
			return returncode, errMsg
		}
	}

	// Add new IPs
	// TODO, will udpate NC version related variable to int, change it from string to int is a pains
	var hostNCVersionInInt int
	var err error
	if hostNCVersionInInt, err = strconv.Atoi(hostVersion); err != nil {
		return types.UnsupportedNCVersion, fmt.Sprintf("Invalid hostVersion is %s, err:%s", hostVersion, err)
	}

	service.addIPConfigStateUntransacted(req.NetworkContainerid, hostNCVersionInInt, req.SecondaryIPConfigs,
		existingSecondaryIPConfigs)

	return 0, ""
}

// addIPConfigStateUntransacted adds the IPConfigs to the PodIpConfigState map with Available state
// If the IP is already added then it will be an idempotent call. Also note, caller will
// acquire/release the service lock.
func (service *HTTPRestService) addIPConfigStateUntransacted(ncID string, hostVersion int, ipconfigs,
	existingSecondaryIPConfigs map[string]cns.SecondaryIPConfig,
) {
	// add ipconfigs to state
	for ipID, ipconfig := range ipconfigs {
		// New secondary IP configs has new NC version however, CNS don't want to override existing IPs'with new
		// NC version. Set it back to previous NC version if IP already exist.
		if existingIPConfig, existsInPreviousIPConfig := existingSecondaryIPConfigs[ipID]; existsInPreviousIPConfig {
			ipconfig.NCVersion = existingIPConfig.NCVersion
			ipconfigs[ipID] = ipconfig
		}

		if ipState, exists := service.PodIPConfigState[ipID]; exists {
			logger.Printf("[Azure-Cns] Set ipId %s, IP %s version to %d, programmed host nc version is %d, "+
				"ipState: %s", ipID, ipconfig.IPAddress, ipconfig.NCVersion, hostVersion, ipState)
			continue
		}

		logger.Printf("[Azure-Cns] Set ipId %s, IP %s version to %d, programmed host nc version is %d",
			ipID, ipconfig.IPAddress, ipconfig.NCVersion, hostVersion)
		// Using the updated NC version attached with IP to compare with latest nmagent version and determine IP statues.
		// When reconcile, service.PodIPConfigState doens't exist, rebuild it with the help of NC version attached with IP.
		var newIPCNSStatus types.IPState
		if hostVersion < ipconfig.NCVersion {
			newIPCNSStatus = types.PendingProgramming
		} else {
			newIPCNSStatus = types.Available
		}
		// add the new State
		ipconfigStatus := cns.IPConfigurationStatus{
			NCID:      ncID,
			ID:        ipID,
			IPAddress: ipconfig.IPAddress,
			PodInfo:   nil,
		}
		ipconfigStatus.WithStateMiddleware(stateTransitionMiddleware)
		ipconfigStatus.SetState(newIPCNSStatus)
		logger.Printf("[Azure-Cns] Add IP %s as %s", ipconfig.IPAddress, newIPCNSStatus)

		service.PodIPConfigState[ipID] = ipconfigStatus

		// Todo Update batch API and maintain the count
	}
}

// Todo: call this when request is received
func validateIPSubnet(ipSubnet cns.IPSubnet) error {
	if ipSubnet.IPAddress == "" {
		return fmt.Errorf("Failed to add IPConfig to state: %+v, empty IPSubnet.IPAddress", ipSubnet)
	}
	if ipSubnet.PrefixLength == 0 {
		return fmt.Errorf("Failed to add IPConfig to state: %+v, empty IPSubnet.PrefixLength", ipSubnet)
	}
	return nil
}

// removeToBeDeletedIPStateUntransacted removes IPConfigs from the PodIpConfigState map
// Caller will acquire/release the service lock.
func (service *HTTPRestService) removeToBeDeletedIPStateUntransacted(
	ipID string, skipValidation bool,
) (types.ResponseCode, string) {
	// this is set if caller has already done the validation
	if !skipValidation {
		ipConfigStatus, exists := service.PodIPConfigState[ipID]
		if exists {
			// pod ip exists, validate if state is not assigned, else fail
			if ipConfigStatus.GetState() == types.Assigned {
				errMsg := fmt.Sprintf("Failed to delete an Assigned IP %v", ipConfigStatus)
				return types.InconsistentIPConfigState, errMsg
			}
		}
	}

	// Delete this ip from PODIpConfigState Map
	logger.Printf("[Azure-Cns] Delete the PodIpConfigState, IpId: %s, IPConfigStatus: %v",
		ipID,
		service.PodIPConfigState[ipID])
	delete(service.PodIPConfigState, ipID)
	return 0, ""
}

// On code 31, re-check NMAgent every vfpPendingRetryInterval until the timeout instead
// of waiting for CNI-invoked retry. Waiters share one NMAgent call per interval.
func (service *HTTPRestService) getAllNetworkContainerResponsesWithRetry(
	req cns.GetNetworkContainerRequest,
) []cns.GetNetworkContainerResponse {
	// Unchanged initial check. If NMAgent errors, this returns CNS's stored config without a VFP check.
	resps, _ := service.getAllNetworkContainerResponses(req, 0)
	timeoutMs, _ := service.GetOption(acn.OptVFPPendingRetryTimeoutMs).(int)
	timeout := time.Duration(timeoutMs) * time.Millisecond
	if timeout <= 0 || !vfpPending(resps) {
		return resps
	}

	// Stop retrying once timeout has passed. This context isn't passed to the lookups, so a lookup
	// already running still finishes or hits its own 2 s NMAgent timeout.
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	start := time.Now()
	err := retry.Do(func() error {
		// retry.Do calls this right away. That call reuses the version list the initial check just
		// cached, so the next NMAgent call is a full interval later.
		next, err := service.getAllNetworkContainerResponses(req, vfpPendingRetryInterval)
		if err != nil {
			// Keep the previous code 31 response, not the unverified config returned with this error.
			return retry.Unrecoverable(err)
		}
		resps = next
		if vfpPending(resps) {
			return ResponseCodeToError(types.NetworkContainerVfpProgramPending)
		}
		return nil
	}, retry.Context(ctx), retry.Attempts(0), retry.Delay(vfpPendingRetryInterval), retry.DelayType(retry.FixedDelay))

	logger.Printf("[Azure-CNS] VFP programming pending retry ended: pod=%s waitMs=%d stillPending=%t err=%v", //nolint:staticcheck // will migrate to logger/v2
		req.OrchestratorContext, time.Since(start).Milliseconds(), vfpPending(resps), err)
	return resps
}

func vfpPending(resps []cns.GetNetworkContainerResponse) bool {
	return slices.ContainsFunc(resps, func(r cns.GetNetworkContainerResponse) bool {
		return r.Response.ReturnCode == types.NetworkContainerVfpProgramPending
	})
}

// getNCVersionList returns the cached NMAgent NC version list if it is younger than maxAge, otherwise
// fetches it. Caller must hold the service lock.
func (service *HTTPRestService) getNCVersionList(ctx context.Context, maxAge time.Duration) (nma.NCVersionList, error) {
	if maxAge > 0 && time.Since(service.ncVersionListAt) < maxAge {
		return service.ncVersionList, nil
	}
	fetchedAt := time.Now() // before the call, so the age bounds how old the data can be
	list, err := service.nma.GetNCVersionList(ctx)
	if err != nil {
		return nma.NCVersionList{}, err //nolint:wrapcheck // callers only log it
	}
	service.ncVersionList, service.ncVersionListAt = list, fetchedAt
	return list, nil
}

// getAllNetworkContainerResponses returns CNS's stored NC config and checks its VFP status with NMAgent.
// On NMAgent error, it returns the unverified config alongside the error so callers can choose whether to use it.
func (service *HTTPRestService) getAllNetworkContainerResponses(
	req cns.GetNetworkContainerRequest, maxNCVersionListAge time.Duration,
) ([]cns.GetNetworkContainerResponse, error) {
	service.Lock()
	defer service.Unlock()

	orchestrator := service.state.OrchestratorType
	if orchestrator != cns.Kubernetes &&
		orchestrator != cns.ServiceFabric &&
		orchestrator != cns.Batch &&
		orchestrator != cns.DBforPostgreSQL &&
		orchestrator != cns.AzureFirstParty {
		return []cns.GetNetworkContainerResponse{{
			Response: cns.Response{
				ReturnCode: types.UnsupportedOrchestratorType,
				Message:    fmt.Sprintf("Invalid orchestrator type %v", orchestrator),
			},
		}}, nil
	}

	podInfo, err := cns.UnmarshalPodInfo(req.OrchestratorContext)
	if err != nil {
		return []cns.GetNetworkContainerResponse{{
			Response: cns.Response{
				ReturnCode: types.UnexpectedError,
				Message:    fmt.Sprintf("Unmarshalling orchestrator context failed with error %v", err),
			},
		}}, nil
	}

	orchestratorContext := podInfo.Name() + podInfo.Namespace()
	storedNCIDs := service.state.ContainerIDByOrchestratorContext[orchestratorContext]
	if storedNCIDs == nil {
		return []cns.GetNetworkContainerResponse{{
			Response: cns.Response{
				ReturnCode: types.UnknownContainerID,
				Message:    fmt.Sprintf("Failed to find networkContainerID for orchestratorContext %s", orchestratorContext),
			},
		}}, nil
	}
	ncIDs := strings.Split(string(*storedNCIDs), ",")

	ctx, cancel := context.WithTimeout(context.Background(), nmaAPICallTimeout)
	defer cancel()
	ncVersionListResp, err := service.getNCVersionList(ctx, maxNCVersionListAge)
	if err != nil {
		logger.Errorf("failed to get nc version list from nmagent: %+v", err) //nolint:staticcheck // Preserve existing logger usage.
		// Build from CNS's stored NC config, not the failed NMAgent version-list response.
		return buildNetworkContainerResponses(ncIDs, service.state.ContainerStatus, false), err
	}
	programmedVersions := map[string]string{}
	for _, nc := range ncVersionListResp.Containers {
		// Normalize NC GUIDs for case-insensitive version lookup.
		programmedVersions[strings.TrimPrefix(lowerCaseNCGuid(nc.NetworkContainerID), cns.SwiftPrefix)] = nc.Version
	}

	service.updateNCVFPStatusUntransacted(ncIDs, programmedVersions)
	return buildNetworkContainerResponses(ncIDs, service.state.ContainerStatus, true), nil
}

// updateNCVFPStatusUntransacted requires the caller to hold the service write lock.
func (service *HTTPRestService) updateNCVFPStatusUntransacted(ncIDs []string, programmedVersions map[string]string) {
	for _, ncID := range ncIDs {
		status := service.state.ContainerStatus[ncID]
		if status.VfpUpdateComplete {
			continue
		}

		code, err := evaluateNCVFPStatus(ncID, status.CreateNetworkContainerRequest.Version, programmedVersions)
		if err != nil {
			logger.Errorf("failed to evaluate VFP status for nc %s: %v", ncID, err) //nolint:staticcheck // Preserve existing logger usage.
		} else if code == types.NetworkContainerVfpProgramPending {
			logger.Errorf("[Azure-CNS] VFP programming pending for NCID: %s", ncID) //nolint:staticcheck // Preserve existing logger usage.
		}

		if code != types.NetworkContainerVfpProgramComplete {
			continue
		}

		logger.Printf("[Azure-CNS] Setting VfpUpdateComplete to %t for NCID: %s", true, ncID) //nolint:staticcheck // Preserve existing logger usage.
		status.VfpUpdateComplete = true
		service.state.ContainerStatus[ncID] = status
		if err := service.saveState(); err != nil {
			logger.Errorf("Failed to save goal states for nc %s due to %s", ncID, err) //nolint:staticcheck // Preserve existing logger usage.
		}
	}
}

// evaluateNCVFPStatus compares the target NC version with NMAgent's programmed version.
func evaluateNCVFPStatus(ncID, targetVersion string, programmedVersions map[string]string) (types.ResponseCode, error) {
	target, err := strconv.Atoi(targetVersion)
	if err != nil {
		return types.NetworkContainerVfpProgramPending, fmt.Errorf("parsing target nc version %q: %w", targetVersion, err)
	}

	programmedVersion, exists := programmedVersions[strings.TrimPrefix(lowerCaseNCGuid(ncID), cns.SwiftPrefix)]
	if !exists {
		return types.NetworkContainerVfpProgramPending, nil
	}
	programmed, err := strconv.Atoi(programmedVersion)
	if err != nil {
		return types.NetworkContainerVfpProgramCheckSkipped, fmt.Errorf("parsing programmed nc version %q: %w", programmedVersion, err)
	}

	if target > programmed {
		return types.NetworkContainerVfpProgramPending, nil
	}
	return types.NetworkContainerVfpProgramComplete, nil
}

func buildNetworkContainerResponses(ncIDs []string, containerStatus map[string]containerstatus, checkVFPStatus bool) []cns.GetNetworkContainerResponse {
	responses := []cns.GetNetworkContainerResponse{}

	for _, ncID := range ncIDs {
		status, ok := containerStatus[ncID]
		if !ok {
			responses = append(responses, cns.GetNetworkContainerResponse{
				Response: cns.Response{
					ReturnCode: types.UnknownContainerID,
					Message:    "NetworkContainer doesn't exist.",
				},
			})
			continue
		}

		savedReq := status.CreateNetworkContainerRequest
		response := cns.GetNetworkContainerResponse{
			NetworkContainerID:         savedReq.NetworkContainerid,
			IPConfiguration:            savedReq.IPConfiguration,
			IPv6Configuration:          savedReq.IPv6Configuration,
			Routes:                     savedReq.Routes,
			CnetAddressSpace:           savedReq.CnetAddressSpace,
			MultiTenancyInfo:           savedReq.MultiTenancyInfo,
			PrimaryInterfaceIdentifier: savedReq.PrimaryInterfaceIdentifier,
			LocalIPConfiguration:       savedReq.LocalIPConfiguration,
			AllowHostToNCCommunication: savedReq.AllowHostToNCCommunication,
			AllowNCToHostCommunication: savedReq.AllowNCToHostCommunication,
			SkipDefaultRoutes:          savedReq.SkipDefaultRoutes,
			NetworkInterfaceInfo:       savedReq.NetworkInterfaceInfo,
		}

		if err := cns.ValidateIPConfigurationAddresses(savedReq.LocalIPConfiguration, "LocalIPConfiguration"); err != nil {
			// Restored LocalIPConfiguration is never re-validated on load (see
			// logInvalidRestoredLocalIPConfigurations); surface the failure here instead of
			// handing a malformed/malicious value to callers (e.g. Linux clients receiving this
			// response via GetNetworkContainer, or standalone IPAM's host-NC APIPA allocation path)
			// as if it were a usable configuration.
			response.Response = cns.Response{
				ReturnCode: types.InvalidRequest,
				Message:    fmt.Sprintf("NetworkContainer has an invalid stored LocalIPConfiguration: %v", err),
			}
		} else if checkVFPStatus && !status.VfpUpdateComplete {
			response.Response = cns.Response{
				ReturnCode: types.NetworkContainerVfpProgramPending,
				Message:    "NetworkContainer VFP programming is pending",
			}
		}
		responses = append(responses, response)
	}

	logger.Printf("getNetworkContainersResponses are %+v", responses) //nolint:staticcheck // Preserve existing logger usage.

	return responses
}

// restoreNetworkState restores Network state that existed before reboot.
func (service *HTTPRestService) restoreNetworkState() error {
	logger.Printf("[Azure CNS] Enter Restoring Network State")

	if service.store == nil {
		logger.Printf("[Azure CNS] Store is not initialized, nothing to restore for network state.")
		return nil
	}

	if !service.store.Exists() {
		logger.Printf("[Azure CNS] Store does not exist, nothing to restore for network state.")
		return nil
	}

	rebooted := false
	modTime, err := service.store.GetModificationTime()

	if err == nil {
		logger.Printf("[Azure CNS] Store timestamp is %v.", modTime)
		p := platform.NewExecClient(nil)
		rebootTime, err := p.GetLastRebootTime()
		if err == nil && rebootTime.After(modTime) {
			logger.Printf("[Azure CNS] reboot time %v mod time %v", rebootTime, modTime)
			rebooted = true
		}
	}

	if rebooted {
		for _, nwInfo := range service.state.Networks {
			enableSnat := true

			logger.Printf("[Azure CNS] Restore nwinfo %v", nwInfo)

			if nwInfo.Options != nil {
				if _, ok := nwInfo.Options[dockerclient.OptDisableSnat]; ok {
					enableSnat = false
				}
			}

			if enableSnat {
				err := platform.SetOutboundSNAT(nwInfo.NicInfo.Subnet)
				if err != nil {
					logger.Printf("[Azure CNS] Error setting up SNAT outbound rule %v", err)
					return err
				}
			}
		}
	}

	return nil
}

func (service *HTTPRestService) attachOrDetachHelper(req cns.ConfigureContainerNetworkingRequest, operation, method string) cns.Response {
	if method != "POST" {
		return cns.Response{
			ReturnCode: types.InvalidParameter,
			Message:    "[Azure CNS] Error. " + operation + "ContainerToNetwork did not receive a POST.",
		}
	}
	if req.Containerid == "" {
		return cns.Response{
			ReturnCode: types.DockerContainerNotSpecified,
			Message:    "[Azure CNS] Error. Containerid is empty",
		}
	}
	if req.NetworkContainerid == "" {
		return cns.Response{
			ReturnCode: types.NetworkContainerNotSpecified,
			Message:    "[Azure CNS] Error. NetworkContainerid is empty",
		}
	}

	existing, ok := service.getNetworkContainerDetails(cns.SwiftPrefix + req.NetworkContainerid)
	if service.ChannelMode == cns.Managed && operation == attach {
		if ok {
			if !existing.VfpUpdateComplete {
				ctx, cancel := context.WithTimeout(context.Background(), nmaAPICallTimeout)
				defer cancel()
				ncVersionListResp, err := service.nma.GetNCVersionList(ctx)
				if err != nil {
					logger.Errorf("failed to get nc version list from nmagent")
					return cns.Response{
						ReturnCode: types.NmAgentInternalServerError,
						Message:    err.Error(),
					}
				}
				nmaNCs := map[string]string{}
				for _, nc := range ncVersionListResp.Containers {
					// store nmaNCID as lower case to allow case insensitive comparison with nc stored in CNS
					nmaNCs[strings.TrimPrefix(lowerCaseNCGuid(nc.NetworkContainerID), cns.SwiftPrefix)] = nc.Version
				}
				_, returnCode, message := service.isNCWaitingForUpdate(existing.CreateNetworkContainerRequest.Version, req.NetworkContainerid, nmaNCs)
				if returnCode == types.NetworkContainerVfpProgramPending {
					return cns.Response{
						ReturnCode: returnCode,
						Message:    message,
					}
				}
			}
		} else {
			var (
				dncEP     = service.GetOption(acn.OptPrivateEndpoint).(string)
				infraVnet = service.GetOption(acn.OptInfrastructureNetworkID).(string)
				nodeID    = service.GetOption(acn.OptNodeID).(string)
			)

			returnCode, msg := service.SyncNodeStatus(dncEP, infraVnet, nodeID, json.RawMessage{})
			if returnCode != types.Success {
				return cns.Response{
					ReturnCode: returnCode,
					Message:    msg,
				}
			}

			existing, _ = service.getNetworkContainerDetails(cns.SwiftPrefix + req.NetworkContainerid)
		}
	} else if !ok {
		return cns.Response{
			ReturnCode: types.NotFound,
			Message:    fmt.Sprintf("[Azure CNS] Error. Network Container %s does not exist.", req.NetworkContainerid),
		}
	}

	var returnCode types.ResponseCode
	var returnMessage string
	switch service.state.OrchestratorType {
	case cns.Batch:
		podInfo, err := cns.UnmarshalPodInfo(existing.CreateNetworkContainerRequest.OrchestratorContext)
		if err != nil {
			returnCode = types.UnexpectedError
			returnMessage = fmt.Sprintf("Unmarshalling orchestrator context failed with error %+v", err)
		} else {
			nc := service.networkContainer
			netPluginConfig := service.getNetPluginDetails()
			switch operation {
			case attach:
				err = nc.Attach(podInfo, req.Containerid, netPluginConfig)
			case detach:
				err = nc.Detach(podInfo, req.Containerid, netPluginConfig)
			}
			if err != nil {
				returnCode = types.UnexpectedError
				returnMessage = fmt.Sprintf("[Azure CNS] Error. "+operation+"ContainerToNetwork failed %+v", err.Error())
			}
		}

	default:
		returnMessage = fmt.Sprintf("[Azure CNS] Invalid orchestrator type %v", service.state.OrchestratorType)
		returnCode = types.UnsupportedOrchestratorType
	}

	return cns.Response{
		ReturnCode: returnCode,
		Message:    returnMessage,
	}
}

func (service *HTTPRestService) getNetPluginDetails() *networkcontainers.NetPluginConfiguration {
	pluginBinPath, _ := service.GetOption(acn.OptNetPluginPath).(string)
	configPath, _ := service.GetOption(acn.OptNetPluginConfigFile).(string)
	return networkcontainers.NewNetPluginConfiguration(pluginBinPath, configPath)
}

func (service *HTTPRestService) getNetworkContainerDetails(networkContainerID string) (containerstatus, bool) {
	service.RLock()
	defer service.RUnlock()
	containerDetails, containerExists := service.state.ContainerStatus[networkContainerID]
	return containerDetails, containerExists
}

// areNCsPresent returns true if NCs are present in CNS, false if no NCs are present
func (service *HTTPRestService) areNCsPresent() bool {
	if len(service.state.ContainerStatus) == 0 && len(service.state.ContainerIDByOrchestratorContext) == 0 {
		return false
	}
	return true
}

func logNCSnapshot(createNetworkContainerRequest cns.CreateNetworkContainerRequest) {
	aiEvent := aitelemetry.Event{
		EventName:  logger.CnsNCSnapshotEventStr,
		Properties: make(map[string]string),
		ResourceID: createNetworkContainerRequest.NetworkContainerid,
	}

	aiEvent.Properties[logger.IpConfigurationStr] = fmt.Sprintf("%+v", createNetworkContainerRequest.IPConfiguration)
	aiEvent.Properties[logger.LocalIPConfigurationStr] = fmt.Sprintf("%+v", createNetworkContainerRequest.LocalIPConfiguration)
	aiEvent.Properties[logger.PrimaryInterfaceIdentifierStr] = createNetworkContainerRequest.PrimaryInterfaceIdentifier
	aiEvent.Properties[logger.MultiTenancyInfoStr] = fmt.Sprintf("%+v", createNetworkContainerRequest.MultiTenancyInfo)
	aiEvent.Properties[logger.CnetAddressSpaceStr] = fmt.Sprintf("%+v", createNetworkContainerRequest.CnetAddressSpace)
	aiEvent.Properties[logger.AllowNCToHostCommunicationStr] = fmt.Sprintf("%t", createNetworkContainerRequest.AllowNCToHostCommunication)
	aiEvent.Properties[logger.AllowHostToNCCommunicationStr] = fmt.Sprintf("%t", createNetworkContainerRequest.AllowHostToNCCommunication)
	aiEvent.Properties[logger.NetworkContainerTypeStr] = createNetworkContainerRequest.NetworkContainerType
	aiEvent.Properties[logger.OrchestratorContextStr] = fmt.Sprintf("%s", createNetworkContainerRequest.OrchestratorContext)

	// TODO - Add for SecondaryIPs (Task: https://msazure.visualstudio.com/One/_workitems/edit/7711831)

	logger.LogEvent(aiEvent)
}

// Sends network container snapshots to App Insights telemetry.
func (service *HTTPRestService) logNCSnapshots() {
	for _, ncStatus := range service.state.ContainerStatus {
		logNCSnapshot(ncStatus.CreateNetworkContainerRequest)
	}

	logger.Printf("[Azure CNS] Logging periodic NC snapshots. NC Count %d", len(service.state.ContainerStatus))
}

// Sets up periodic timer for sending network container snapshots
func (service *HTTPRestService) SendNCSnapShotPeriodically(ctx context.Context, ncSnapshotIntervalInMinutes int) {
	// Emit snapshot on startup and then emit it periodically.
	service.logNCSnapshots()

	ticker := time.NewTicker(time.Minute * time.Duration(ncSnapshotIntervalInMinutes))
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			service.logNCSnapshots()
		}
	}
}

func (service *HTTPRestService) validateIPConfigsRequest(ctx context.Context, ipConfigsRequest cns.IPConfigsRequest) (cns.PodInfo, types.ResponseCode, string) {
	if ipConfigsRequest.OrchestratorContext == nil {
		return nil, types.EmptyOrchestratorContext, fmt.Sprintf("OrchestratorContext is not set in the req: %+v", ipConfigsRequest)
	}

	// retrieve podinfo from orchestrator context
	podInfo, err := cns.NewPodInfoFromIPConfigsRequest(ipConfigsRequest)
	if err != nil {
		return podInfo, types.UnsupportedOrchestratorContext, err.Error()
	}
	return podInfo, types.Success, ""
}

// getPrimaryHostInterface returns the cached InterfaceInfo, if available, otherwise
// queries the IMDS to get the primary interface info and caches it in the server state
// before returning the result.
func (service *HTTPRestService) getPrimaryHostInterface(ctx context.Context) (*wireserver.InterfaceInfo, error) {
	if service.state.primaryInterface == nil {
		res, err := service.wscli.GetInterfaces(ctx)
		if err != nil {
			return nil, errors.Wrap(err, "failed to get interfaces from IMDS")
		}
		primary, err := wireserver.GetPrimaryInterfaceFromResult(res)
		if err != nil {
			return nil, errors.Wrap(err, "failed to get primary interface from IMDS response")
		}
		service.state.primaryInterface = primary
	}
	return service.state.primaryInterface, nil
}

//nolint:gocritic // ignore hugeParam pls
func (service *HTTPRestService) populateIPConfigInfoUntransacted(ipConfigStatus cns.IPConfigurationStatus, podIPInfo *cns.PodIpInfo) error {
	ncStatus, exists := service.state.ContainerStatus[ipConfigStatus.NCID]
	if !exists {
		return fmt.Errorf("Failed to get NC Configuration for NcId: %s", ipConfigStatus.NCID)
	}

	primaryIPCfg := ncStatus.CreateNetworkContainerRequest.IPConfiguration

	podIPInfo.SkipDefaultRoutes = ncStatus.CreateNetworkContainerRequest.SkipDefaultRoutes

	podIPInfo.PodIPConfig = cns.IPSubnet{
		IPAddress:    ipConfigStatus.IPAddress,
		PrefixLength: primaryIPCfg.IPSubnet.PrefixLength,
	}

	podIPInfo.NetworkContainerPrimaryIPConfig = primaryIPCfg
	primaryHostInterface, err := service.getPrimaryHostInterface(context.TODO())
	if err != nil {
		return err
	}

	podIPInfo.HostPrimaryIPInfo.PrimaryIP = primaryHostInterface.PrimaryIP
	podIPInfo.HostPrimaryIPInfo.Subnet = primaryHostInterface.Subnet
	podIPInfo.HostPrimaryIPInfo.Gateway = primaryHostInterface.Gateway
	podIPInfo.MacAddress = ncStatus.CreateNetworkContainerRequest.NetworkInterfaceInfo.MACAddress
	podIPInfo.NICType = cns.InfraNIC

	return nil
}

// lowerCaseNCGuid() splits incoming NCID by "Swift_" and lowercase NC GUID; i.e,"Swift_ABCD-CD" -> "Swift_abcd-cd"
func lowerCaseNCGuid(ncid string) string {
	ncidHasSwiftPrefix := strings.HasPrefix(ncid, cns.SwiftPrefix)
	if ncidHasSwiftPrefix {
		return cns.SwiftPrefix + strings.ToLower(strings.TrimPrefix(ncid, cns.SwiftPrefix))
	}
	return strings.ToLower(ncid)
}

// isNCWaitingForUpdate :- Determine whether NC version on NMA matches programmed version
// Return error and waitingForUpdate as true only CNS gets response from NMAgent indicating
// the VFP programming is pending
// This returns success / waitingForUpdate as false in all other cases.
// V2 is using the nmagent get nc version list api v2 which doesn't need authentication token
//
// Deprecated: use evaluateNCVFPStatus for completion-state updates.
func (service *HTTPRestService) isNCWaitingForUpdate(ncVersion, ncid string, ncVersionList map[string]string) (waitingForUpdate bool, returnCode types.ResponseCode, message string) {
	ncStatus, ok := service.state.ContainerStatus[ncid]
	if ok {
		if ncStatus.VfpUpdateComplete &&
			(ncStatus.CreateNetworkContainerRequest.Version == ncVersion) {
			logger.Printf("[Azure CNS] Network container: %s, version: %s has VFP programming already completed", ncid, ncVersion)
			return false, types.NetworkContainerVfpProgramCheckSkipped, ""
		}
	}

	ncTargetVersion, err := strconv.Atoi(ncVersion)
	if err != nil {
		// NMA doesn't have this NC version in string type, bail out
		logger.Printf("[Azure CNS] NC %s version %v from NMAgent NC version list is not string "+
			"Skipping GetNCVersionStatus check from NMAgent", ncVersion, ncid)
		return true, types.NetworkContainerVfpProgramPending, ""
	}

	// get the ncVersionList with nc GUID as lower case
	// when looking up if the ncid is present in ncVersionList, convert it to lowercase and then look up
	nmaProgrammedNCVersionStr, ok := ncVersionList[strings.TrimPrefix(lowerCaseNCGuid(ncid), cns.SwiftPrefix)]
	if !ok {
		// NMA doesn't have this NC that we need programmed yet, bail out
		logger.Printf("[Azure CNS] Failed to get NC %s doesn't exist in NMAgent NC version list "+
			"Skipping GetNCVersionStatus check from NMAgent", ncid)
		return true, types.NetworkContainerVfpProgramPending, ""
	}

	nmaProgrammedNCVersion, err := strconv.Atoi(nmaProgrammedNCVersionStr)
	if err != nil {
		// it's unclear whether or not this can actually happen. In the NMAgent
		// documentation, Version is described as a string, but in practice the
		// values appear to be exclusively integers. Nevertheless, NMAgent is
		// allowed to make this parameter anything (by contract), so we should
		// defend against it by erroring appropriately:
		logger.Printf("[Azure CNS] Failed to get NC version status from NMAgent with error: %+v. "+
			"Skipping GetNCVersionStatus check from NMAgent", err)
		return true, types.NetworkContainerVfpProgramCheckSkipped, ""
	}

	if ncTargetVersion > nmaProgrammedNCVersion {
		msg := fmt.Sprintf("Network container: %s version: %d is not yet programmed by NMAgent. Programmed version: %d",
			ncid, ncTargetVersion, nmaProgrammedNCVersion)
		return false, types.NetworkContainerVfpProgramPending, msg
	}

	msg := "Vfp programming complete"
	logger.Printf("[Azure CNS] Vfp programming complete for NC: %s with version: %d", ncid, ncTargetVersion)
	return false, types.NetworkContainerVfpProgramComplete, msg
}

// handleGetNetworkContainers returns all NCs in CNS
func (service *HTTPRestService) handleGetNetworkContainers(w http.ResponseWriter) {
	logger.Printf("[Azure CNS] handleGetNetworkContainers")
	service.RLock()
	networkContainers := make([]cns.GetNetworkContainerResponse, len(service.state.ContainerStatus))
	i := 0
	var invalidNCs []string
	for ncID := range service.state.ContainerStatus {
		ncDetails := service.state.ContainerStatus[ncID]
		getNcResp := cns.GetNetworkContainerResponse{
			NetworkContainerID:         ncDetails.CreateNetworkContainerRequest.NetworkContainerid,
			IPConfiguration:            ncDetails.CreateNetworkContainerRequest.IPConfiguration,
			IPv6Configuration:          ncDetails.CreateNetworkContainerRequest.IPv6Configuration,
			Routes:                     ncDetails.CreateNetworkContainerRequest.Routes,
			CnetAddressSpace:           ncDetails.CreateNetworkContainerRequest.CnetAddressSpace,
			MultiTenancyInfo:           ncDetails.CreateNetworkContainerRequest.MultiTenancyInfo,
			PrimaryInterfaceIdentifier: ncDetails.CreateNetworkContainerRequest.PrimaryInterfaceIdentifier,
			LocalIPConfiguration:       ncDetails.CreateNetworkContainerRequest.LocalIPConfiguration,
			AllowHostToNCCommunication: ncDetails.CreateNetworkContainerRequest.AllowHostToNCCommunication,
			AllowNCToHostCommunication: ncDetails.CreateNetworkContainerRequest.AllowNCToHostCommunication,
			SkipDefaultRoutes:          ncDetails.CreateNetworkContainerRequest.SkipDefaultRoutes,
		}
		// Same address-only validation as buildNetworkContainerResponses; persisted state is left unchanged.
		if err := cns.ValidateIPConfigurationAddresses(getNcResp.LocalIPConfiguration, "LocalIPConfiguration"); err != nil {
			getNcResp.Response = cns.Response{
				ReturnCode: types.InvalidRequest,
				Message:    fmt.Sprintf("NetworkContainer has an invalid stored LocalIPConfiguration: %v", err),
			}
			invalidNCs = append(invalidNCs, getNcResp.NetworkContainerID)
		}
		networkContainers[i] = getNcResp
		i++
	}
	service.RUnlock()

	response := cns.GetAllNetworkContainersResponse{
		NetworkContainers: networkContainers,
		Response: cns.Response{
			ReturnCode: types.Success,
		},
	}
	if len(invalidNCs) > 0 {
		slices.Sort(invalidNCs)
		response.Response = cns.Response{
			ReturnCode: types.InvalidRequest,
			Message:    "NetworkContainers have an invalid stored LocalIPConfiguration: " + strings.Join(invalidNCs, ", "),
		}
	}
	err := acn.Encode(w, &response)
	logger.Response(service.Name, response, response.Response.ReturnCode, err)
}

// handlePostNetworkContainers stores all the NCs (from the request that client sent) into CNS's state file
func (service *HTTPRestService) handlePostNetworkContainers(w http.ResponseWriter, r *http.Request) {
	logger.Printf("[Azure CNS] handlePostNetworkContainers")
	var req cns.PostNetworkContainersRequest
	err := acn.Decode(w, r, &req)
	logger.Request(service.Name, &req, err)
	if err != nil {
		response := cns.PostNetworkContainersResponse{
			Response: cns.Response{
				ReturnCode: types.InvalidRequest,
				Message:    fmt.Sprintf("[Azure CNS] handlePostNetworkContainers failed with error: %s", err.Error()),
			},
		}
		err = acn.Encode(w, &response)
		logger.Response(service.Name, response, response.Response.ReturnCode, err)
		return
	}
	if err := req.Validate(); err != nil { //nolint:govet // shadow okay
		logger.Errorf("[Azure CNS] handlePostNetworkContainers failed with error: %s", err.Error())
		w.WriteHeader(http.StatusBadRequest)
		return
	}

	createNCsResp := service.createNetworkContainers(req.CreateNetworkContainerRequests)
	response := cns.PostNetworkContainersResponse{
		Response: createNCsResp,
	}
	err = acn.Encode(w, &response)
	logger.Response(service.Name, response, response.Response.ReturnCode, err)
}

func (service *HTTPRestService) createNetworkContainers(createNetworkContainerRequests []cns.CreateNetworkContainerRequest) cns.Response {
	for i := 0; i < len(createNetworkContainerRequests); i++ {
		createNcReq := createNetworkContainerRequests[i]
		ncDetails, found := service.getNetworkContainerDetails(createNcReq.NetworkContainerid)
		// Create NC if it doesn't exist, or it exists and the requested version is different from the saved version
		if !found || (found && ncDetails.VMVersion != createNcReq.Version) {
			nc := service.networkContainer
			if err := nc.Create(createNcReq); err != nil {
				return cns.Response{
					ReturnCode: types.UnexpectedError,
					Message:    fmt.Sprintf("[Azure CNS] Create Network Containers failed with error: %s", err.Error()),
				}
			}
		}
		// Save NC Goal State details
		saveNcReturnCode, saveNcReturnMessage := service.saveNetworkContainerGoalState(createNcReq)
		// If NC was created successfully, log NC snapshot.
		if saveNcReturnCode != types.Success {
			return cns.Response{
				ReturnCode: saveNcReturnCode,
				Message:    saveNcReturnMessage,
			}
		}
		logNCSnapshot(createNcReq)
	}

	return cns.Response{
		ReturnCode: types.Success,
		Message:    "",
	}
}

// setResponse encodes the http response
func (service *HTTPRestService) setResponse(w http.ResponseWriter, returnCode types.ResponseCode, response interface{}) {
	serviceErr := acn.Encode(w, &response)
	logger.Response(service.Name, response, returnCode, serviceErr)
}

// ncList contains comma-separated list of unique NCs
type ncList string

// only add unique NC to ncList
func (n *ncList) Add(nc string) {
	var ncs []string
	if len(*n) > 0 {
		ncs = strings.Split(string(*n), ",")
	}
	for _, v := range ncs {
		// if NC is already present in ncList, do not add it
		if nc == v {
			return
		}
	}

	ncs = append(ncs, nc)
	*n = ncList(strings.Join(ncs, ","))
}

// delete nc from ncList
// split the slice around the index that contains the NC to delete so that neigher of two resulting nc slices cotnains this NC
// use append menthod to join the new NC slices
func (n *ncList) Delete(nc string) {
	ncs := strings.Split(string(*n), ",")
	for i, v := range ncs {
		if nc == v {
			ncs = append((ncs)[:i], (ncs)[i+1:]...)
			break
		}
	}
	*n = ncList(strings.Join(ncs, ","))
}

// check if ncList contains NC
func (n *ncList) Contains(nc string) bool {
	return strings.Contains(string(*n), nc)
}
