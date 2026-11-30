package restserver

import "github.com/Azure/azure-container-networking/cns"

func (service *HTTPRestService) cleanupStaleHNSResources(cns.CreateNetworkContainerRequest) error {
	return nil
}
