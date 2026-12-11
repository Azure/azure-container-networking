// Copyright (c) Microsoft Corporation.
// Licensed under the MIT License.

package restserver

import (
	stderrors "errors"
	"net"

	"github.com/Azure/azure-container-networking/cns"
	"github.com/Azure/azure-container-networking/cns/types"
	pkgerrors "github.com/pkg/errors"
)

var errUnifiedEndpointProviderInactive = stderrors.New("unified endpoint state provider is not active")

// EndpointStatePodInfoByIP projects CNS-owned infra endpoint state by IP.
func EndpointStatePodInfoByIP(state map[string]*EndpointInfo) (map[string]cns.PodInfo, error) {
	podInfoByIP := make(map[string]cns.PodInfo)
	for containerID, endpointInfo := range state {
		for _, ipInfo := range endpointInfo.IfnameToIPMap {
			if !ipInfo.NICType.IsInfraOrLegacy() {
				continue
			}
			addIP := func(ipConfig net.IPNet) error {
				ip := ipConfig.IP.String()
				if _, ok := podInfoByIP[ip]; ok {
					return pkgerrors.Wrap(cns.ErrDuplicateIP, ip)
				}
				podInfoByIP[ip] = cns.NewPodInfo(
					containerID,
					containerID,
					endpointInfo.PodName,
					endpointInfo.PodNamespace,
				)
				return nil
			}
			for _, ipConfig := range ipInfo.IPv4 {
				if err := addIP(ipConfig); err != nil {
					return nil, err
				}
			}
			for _, ipConfig := range ipInfo.IPv6 {
				if err := addIP(ipConfig); err != nil {
					return nil, err
				}
			}
		}
	}
	return podInfoByIP, nil
}

// UnifiedPodInfoByIPProvider reads active pod assignments from the unified cache.
func (service *HTTPRestService) UnifiedPodInfoByIPProvider() cns.PodInfoByIPProvider {
	return cns.PodInfoByIPProviderFunc(func() (map[string]cns.PodInfo, error) {
		service.RLock()
		defer service.RUnlock()
		if service.unifiedStateAdapter == nil {
			return nil, errUnifiedEndpointProviderInactive
		}
		podInfoByIP := make(map[string]cns.PodInfo)
		for _, status := range service.PodIPConfigState {
			if status.GetState() != types.Assigned || status.PodInfo == nil {
				continue
			}
			if _, ok := podInfoByIP[status.IPAddress]; ok {
				return nil, pkgerrors.Wrap(cns.ErrDuplicateIP, status.IPAddress)
			}
			podInfoByIP[status.IPAddress] = status.PodInfo
		}
		return podInfoByIP, nil
	})
}
