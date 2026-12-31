// Copyright 2017 Microsoft. All rights reserved.
// MIT License

package networkcontainers

import (
	"errors"
	"fmt"
	"os"

	"github.com/Azure/azure-container-networking/cns"
	"github.com/containernetworking/cni/libcni"
	"go.uber.org/zap"
)

func createOrUpdateInterface(createNetworkContainerRequest cns.CreateNetworkContainerRequest) error {
	return nil
}

func setWeakHostOnInterface(ipAddress, ncID string) error {
	return nil
}

func updateInterface(createNetworkContainerRequest cns.CreateNetworkContainerRequest, netpluginConfig *NetPluginConfiguration) error {
	zap.L().Info("[Azure CNS] update interface operation called.")

	// Currently update via CNI is only supported for ACI type
	if createNetworkContainerRequest.NetworkContainerType != cns.AzureContainerInstance {
		zap.L().Info("[Azure CNS] operation is only supported for AzureContainerInstance types.")
		return nil
	}

	if netpluginConfig == nil {
		err := errors.New("Network plugin configuration cannot be nil.")
		zap.S().Infof("[Azure CNS] Update interface failed with error %v", err)
		return err
	}

	if _, err := os.Stat(netpluginConfig.path); err != nil {
		if os.IsNotExist(err) {
			msg := "[Azure CNS] Unable to find " + netpluginConfig.path + ", cannot continue."
			zap.S().Infof("%s", msg)
			return errors.New(msg)
		}
	}

	podInfo, err := cns.UnmarshalPodInfo(createNetworkContainerRequest.OrchestratorContext)
	if err != nil {
		zap.S().Infof("[Azure CNS] Unmarshalling %s failed with error %v", createNetworkContainerRequest.NetworkContainerType, err)
		return err
	}

	zap.S().Infof("[Azure CNS] Going to update networking for the pod with Pod info %+v", podInfo)

	rt := &libcni.RuntimeConf{
		ContainerID: "", // Not needed for CNI update operation
		NetNS:       "", // Not needed for CNI update operation
		IfName:      createNetworkContainerRequest.NetworkContainerid,
		Args: [][2]string{
			{k8sPodNamespaceStr, podInfo.Namespace()},
			{k8sPodNameStr, podInfo.Name()},
		},
	}

	zap.S().Infof("[Azure CNS] run time configuration for CNI plugin info %+v", rt)

	netConfig, err := getNetworkConfig(netpluginConfig.networkConfigPath)
	if err != nil {
		zap.S().Infof("[Azure CNS] Failed to build network configuration with error %v", err)
		return err
	}

	zap.S().Infof("[Azure CNS] network configuration info %v", string(netConfig))

	err = execPlugin(rt, netConfig, cniUpdate, netpluginConfig.path)
	if err != nil {
		zap.S().Infof("[Azure CNS] Failed to update network with error %v", err)
		return err
	}

	return nil
}

func deleteInterface(networkContainerID string) error {
	return nil
}

func configureNetworkContainerNetworking(operation, podName, podNamespace, dockerContainerid string, netPluginConfig *NetPluginConfiguration) (err error) {
	return fmt.Errorf("[Azure CNS] Operation is not supported in linux.")
}

func createOrUpdateWithOperation(string, cns.IPConfiguration, bool, string, string) error {
	return nil
}
