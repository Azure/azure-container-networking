// Copyright 2017 Microsoft. All rights reserved.
// MIT License

package networkcontainers

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"

	"github.com/Azure/azure-container-networking/cns"
	"github.com/Azure/azure-container-networking/cns/logger"
	"github.com/Azure/azure-container-networking/common"
	"github.com/Azure/azure-container-networking/log"
	"github.com/containernetworking/cni/libcni"
)

const (
	binaryAzureNetworkContainer = "AzureNetworkContainer.exe"
	logPathArg                  = "/logpath"
)

var loopbackOperationLock = &sync.Mutex{}

func createOrUpdateInterface(createNetworkContainerRequest cns.CreateNetworkContainerRequest) error {
	// Create Operation is only supported for WebApps only on Windows
	if createNetworkContainerRequest.NetworkContainerType != cns.WebApps {
		logger.Printf("[Azure CNS] Operation not supported for container type %v", createNetworkContainerRequest.NetworkContainerType)
		return nil
	}

	if exists, _ := InterfaceExists(createNetworkContainerRequest.NetworkContainerid); !exists {
		return createOrUpdateWithOperation(
			createNetworkContainerRequest.NetworkContainerid,
			createNetworkContainerRequest.IPConfiguration,
			true, // Flag to setWeakHostOnInterface
			createNetworkContainerRequest.PrimaryInterfaceIdentifier,
			"CREATE")
	}

	return createOrUpdateWithOperation(
		createNetworkContainerRequest.NetworkContainerid,
		createNetworkContainerRequest.IPConfiguration,
		true, // Flag to setWeakHostOnInterface
		createNetworkContainerRequest.PrimaryInterfaceIdentifier,
		"UPDATE")
}

func updateInterface(createNetworkContainerRequest cns.CreateNetworkContainerRequest, netpluginConfig *NetPluginConfiguration) error {
	return nil
}

func setWeakHostOnInterface(ipAddress, ncID string) error {
	acnBinaryPath, err := getAzureNetworkContainerBinaryPath()
	if err != nil {
		return err
	}

	interfaces, err := net.Interfaces()
	if err != nil {
		logger.Printf("[Azure CNS] Unable to retrieve interfaces on machine. %+v", err)
		return err
	}

	var targetIface *net.Interface
	for _, iface := range interfaces {
		addrs, _ := iface.Addrs()
		for _, addr := range addrs {
			addrStr := addr.String()
			ipv4Addr, _, err := net.ParseCIDR(addrStr)
			if err != nil {
				logger.Printf("[Azure CNS] Unable to parse ip address on the interface %v.", err)
				continue
			}
			add := ipv4Addr.String()
			if strings.Compare(add, ipAddress) == 0 {
				targetIface = &iface
				break
			}
		}

		if targetIface != nil {
			break
		}
	}

	if targetIface == nil {
		errval := "[Azure CNS] Was not able to find the interface with ip " + ipAddress + " to enable weak host send/receive"
		logger.Printf("%s", errval) //nolint:staticcheck // SA1019: file predates the cns/logger/v2 migration
		return errors.New(errval)
	}

	ethIndexString := strconv.Itoa(targetIface.Index)

	args := []string{
		logPathArg, log.GetLogDirectory(),
		"/index",
		ethIndexString,
		"/operation",
		"WEAKHOSTROUTING",
		"/weakhostsend",
		"true",
		"/weakhostreceive",
		"true",
	}

	logger.Printf("[Azure CNS] Going to enable weak host send/receive on interface: %v for NC: %s", args, ncID)
	c := exec.CommandContext(context.TODO(), acnBinaryPath, args...)

	bytes, err := c.Output()

	if err == nil {
		logger.Printf("[Azure CNS] Successfully updated weak host send/receive for NC: %s on interface %v",
			ncID, string(bytes))
	} else {
		logger.Printf("[Azure CNS] Failed to update weak host send/receive for NC: %s. Error: %v. Output: %v",
			ncID, err.Error(), string(bytes))
		return err
	}

	return nil
}

func loopbackArgs(adapterName string, ipConfig cns.IPConfiguration, operation string) ([]string, error) {
	addr, err := netip.ParseAddr(ipConfig.IPSubnet.IPAddress)
	if err != nil || !addr.Is4() {
		return nil, fmt.Errorf("invalid loopback IPv4 address: %w", cns.ErrInvalidIP)
	}
	bits := int(ipConfig.IPSubnet.PrefixLength)
	if bits > addr.BitLen() {
		return nil, fmt.Errorf("invalid loopback IPv4 prefix length %d: %w", bits, cns.ErrInvalidIP)
	}
	var gateway string
	if ipConfig.GatewayIPAddress != "" {
		gw, err := netip.ParseAddr(ipConfig.GatewayIPAddress)
		if err != nil || !gw.Is4() {
			return nil, fmt.Errorf("invalid loopback IPv4 gateway: %w", cns.ErrInvalidIP)
		}
		gateway = gw.String()
	}
	return []string{
		logPathArg, log.GetLogDirectory(),
		"/name", adapterName,
		"/operation", operation,
		"/ip", addr.String(),
		"/netmask", net.IP(net.CIDRMask(bits, addr.BitLen())).String(),
		"/gateway", gateway,
		"/weakhostsend", "true",
		"/weakhostreceive", "true",
	}, nil
}

func createOrUpdateWithOperation(adapterName string, ipConfig cns.IPConfiguration, setWeakHost bool, primaryInterfaceIdentifier, operation string) error {
	args, err := loopbackArgs(adapterName, ipConfig, operation)
	if err != nil {
		return err
	}
	acnBinaryPath, err := getAzureNetworkContainerBinaryPath()
	if err != nil {
		return err
	}

	c := exec.CommandContext(context.TODO(), acnBinaryPath, args...)

	loopbackOperationLock.Lock()
	logger.Printf("[Azure CNS] Going to create/update network loopback adapter: %v", args)
	bytes, err := c.Output()
	if err == nil && setWeakHost {
		err = setWeakHostOnInterface(primaryInterfaceIdentifier, adapterName)
	}
	loopbackOperationLock.Unlock()

	if err == nil {
		logger.Printf("[Azure CNS] Successfully created network loopback adapter with name: %s and IP config: %+v. Output:%v.",
			adapterName, ipConfig, string(bytes))
	} else {
		logger.Printf("[Azure CNS] Failed to create network loopback adapter with name: %s and IP config: %+v."+
			" Error: %v. Output: %v", adapterName, ipConfig, err, string(bytes))
	}

	return err
}

func deleteInterface(interfaceName string) error {
	acnBinaryPath, err := getAzureNetworkContainerBinaryPath()
	if err != nil {
		return err
	}

	if interfaceName == "" {
		return fmt.Errorf("[Azure CNS] Interface name is nil")
	}

	args := []string{
		logPathArg, log.GetLogDirectory(),
		"/name",
		interfaceName,
		"/operation",
		"DELETE",
	}

	c := exec.CommandContext(context.TODO(), acnBinaryPath, args...)

	loopbackOperationLock.Lock()
	logger.Printf("[Azure CNS] Going to delete network loopback adapter: %v", args)
	bytes, err := c.Output()
	loopbackOperationLock.Unlock()

	if err == nil {
		logger.Printf("[Azure CNS] Successfully deleted loopack adapter with name: %s. Output: %v.",
			interfaceName, string(bytes))
	} else {
		logger.Printf("[Azure CNS] Failed to delete loopback adapter with name: %s. Error:%v. Output:%v",
			interfaceName, err.Error(), string(bytes))
	}

	return err
}

func configureNetworkContainerNetworking(operation, podName, podNamespace, dockerContainerid string, netPluginConfig *NetPluginConfiguration) (err error) {
	cniRtConf := &libcni.RuntimeConf{
		ContainerID: dockerContainerid,
		NetNS:       "none",
		IfName:      "eth0",
		Args: [][2]string{
			{k8sPodNamespaceStr, podNamespace},
			{k8sPodNameStr, podName},
		},
	}
	logger.Printf("[Azure CNS] run time conf info %+v", cniRtConf)

	netConfig, err := getNetworkConfig(netPluginConfig.networkConfigPath)
	if err != nil {
		logger.Printf("[Azure CNS] Failed to build network configuration with error %v", err)
		return err
	}

	logger.Printf("[Azure CNS] network configuration info %v", string(netConfig))

	if err = execPlugin(cniRtConf, netConfig, operation, netPluginConfig.path); err != nil {
		logger.Printf("[Azure CNS] Failed to invoke CNI with %s operation on docker container %s with error %v", operation, dockerContainerid, err)
	}

	return err
}

func getAzureNetworkContainerBinaryPath() (string, error) {
	var (
		binaryPath string
		workingDir string
		err        error
	)

	workingDir, err = common.GetExecutableDirectory()
	if err != nil {
		return binaryPath,
			fmt.Errorf("[Azure CNS] Unable to find working directory. Error: %v. Cannot continue", err)
	}

	binaryPath = filepath.Join(workingDir, binaryAzureNetworkContainer)

	if _, err = os.Stat(binaryPath); err != nil {
		return binaryPath,
			fmt.Errorf("[Azure CNS] Unable to find AzureNetworkContainer.exe. Error: %v. Cannot continue", err)
	}

	return binaryPath, nil
}
