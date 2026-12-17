# Microsoft Azure Container Networking

## Table of Contents
* [CNI plugin](cni.md) - describes how to setup Azure CNI plugins.
* [Azure CNI Powered By Cilium](cilium.md) - describes the next generation of Azure CNI Plugin powered by Cilium dataplane.
* [Azure CNI Overlay Mode for AKS](overlay-for-aks.md) - describes a mode of the Azure CNI Plugin to provide a Pod network from an overlay address space with no encapsulation.
* [Azure CNI Transparent-tunnel Mode](transparent-tunnel.md) - describes transparent-tunnel datapath rules for same-node NSG enforcement.
* [Cilium Operator pools with Azure CNI](cilium-operator-ipam.md) - operator-managed IPAM with the Azure CNI transparent-tunnel dataplane.
* [ACS](acs.md) - describes how to use the plugins with Azure Container Service.
* [Network](network.md) - describes container networks created by plugins.
* [IPAM](ipam.md) - describes how container IP address management is done by plugins.
* [NPM](npm.md) - describes how to setup Azure-NPM (Azure Network Policy Manager).
* [Scripts](scripts.md) - describes how to use the scripts in this repository.
* [CNS BoltDB state store plan](cns-bolt-state-plan.md) - describes the simplified architecture, defect repairs, PR stack, and online rollout plan for CNS BoltDB state.
* [Persistent state observability](persistent-state-observability.md) - describes CNS persistent state metrics, debug endpoints, and rollout alerts.

## Code of Conduct
This project has adopted the [Microsoft Open Source Code of Conduct](https://opensource.microsoft.com/codeofconduct/). For more information see the [Code of Conduct FAQ](https://opensource.microsoft.com/codeofconduct/faq/) or contact [opencode@microsoft.com](mailto:opencode@microsoft.com) with any additional questions or comments.
