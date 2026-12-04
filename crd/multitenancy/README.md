List of included CRDs

# MultitenantPodNetworkConfig CRDs

MTPNC objects represent the network configuration goal state for a pod running a multitenant networked container and are created and managed by control plane as part of the network configuration, during Pod lifecycle events.

# NodeInfo CRDs

This CRD is added to enable VNET multitenancy – which will be watched and managed by the control plane.

NodeInfo objects are created by CNS as part of the node registration flow, and is used to pass any metadata from the VM needed by control plane. E.g.: vmUniqueID etc

## HomeAZ update contract

`spec.homeAZ` is optional at creation. Initial population on an existing
NodeInfo is allowed, including when the existing object has no `spec`.
Once present, HomeAZ cannot be removed, including by removing the containing
`spec` or setting the field to null.

HomeAZ must match `AZ` followed by exactly two digits. Reapplying the same
value is allowed. Replacing an existing value is allowed only when its
previous value is `AZ00`: for example, `AZ00` to `AZ01` is allowed, but
`AZ01` to `AZ02` and `AZ01` to `AZ00` are rejected. After leaving `AZ00`,
the value is immutable. Status remains mutable.

### Deployment prerequisite

Do not apply these HomeAZ constraints until the CNS compatibility fix in
[#5320](https://github.com/Azure/azure-container-networking/pull/5320) has
merged, been backported to every affected supported CNS release band
(including 1.7.x), and been deployed to the affected clusters.

DNC applies the CRD schema across Kubernetes version bands, independently
of CNS/CNI releases. Older CNS versions can omit a previously owned HomeAZ
when NMAgent returns zero. Server-side apply may then request removal of
the field, which these constraints reject and which can stop CNS startup.
The compatibility fix preserves the stored value instead. Merging or
backporting that fix alone is insufficient; compatible CNS versions must
be deployed before DNC applies the constraints. CNS rollback versions
must remain compatible while the constraints are active.

# PodNetwork CRDs

This CRD is added to enable VNET multitenancy – which will be watched and managed by the control plane.

PodNetwork objects need to be created by Orchestrator in the subnet delegation flow.
These represent a Cx subnet already delegated by the customer to the Orchestrator and locked with a Service Association Link (SAL) on network RP.

# Pod Network Instance (PNI)

PNIs represent optional requirements, or behavior configurations for how we setup the pod networking. They should map 1:1 and follow the lifetime of a customer workload.

The object points to the PodNetwork for the delegated subnet to use and defines allocation requirements (e.g.: for IPs to reserve for pod endpoints). Orchestrator can map the deployments with these requirements to the PNI object through labels on the pod spec pointing to this object identifier. 

