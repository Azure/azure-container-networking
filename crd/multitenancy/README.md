List of included CRDs

# MultitenantPodNetworkConfig CRDs

MTPNC objects represent the network configuration goal state for a pod running a multitenant networked container and are created and managed by control plane as part of the network configuration, during Pod lifecycle events.

# NodeInfo CRDs

This CRD is added to enable VNET multitenancy – which will be watched and managed by the control plane.

NodeInfo objects are created by CNS as part of the node registration flow, and is used to pass any metadata from the VM needed by control plane. E.g.: vmUniqueID etc

## Spec update contract

Both `spec.vmUniqueID` and `spec.homeAZ` are optional at creation. Initial
population on an existing NodeInfo is intentionally allowed, including when
the existing object has no `spec`. Immutability is not tied to object creation.

| Transition | `spec.vmUniqueID` | `spec.homeAZ` |
| --- | --- | --- |
| Absent to a valid value | Allowed | Allowed |
| Reapply the same value | Allowed | Allowed |
| Replace an existing value | Rejected | Allowed only when the previous value is `AZ00` |
| Remove the field or the containing `spec` | Rejected once present | Rejected once present, including `AZ00` |
| Set a present field to null | Rejected | Rejected |

`spec.homeAZ` must match `AZ` followed by exactly two digits. The `AZ00`
exception is intentional: for example, `AZ00` to `AZ01` is allowed, but
`AZ01` to `AZ02` and `AZ01` to `AZ00` are rejected. After leaving `AZ00`,
the value is immutable.

An explicitly stored empty `spec.vmUniqueID` counts as present and cannot be
changed or removed. An empty `spec.homeAZ` is invalid.

CNS registration uses server-side apply for existing NodeInfo objects. These
rules also apply to that update path: reapplying unchanged values succeeds,
but omitting a previously owned field in an apply that would remove it is
rejected. Status remains mutable.

# PodNetwork CRDs

This CRD is added to enable VNET multitenancy – which will be watched and managed by the control plane.

PodNetwork objects need to be created by Orchestrator in the subnet delegation flow.
These represent a Cx subnet already delegated by the customer to the Orchestrator and locked with a Service Association Link (SAL) on network RP.

# Pod Network Instance (PNI)

PNIs represent optional requirements, or behavior configurations for how we setup the pod networking. They should map 1:1 and follow the lifetime of a customer workload.

The object points to the PodNetwork for the delegated subnet to use and defines allocation requirements (e.g.: for IPs to reserve for pod endpoints). Orchestrator can map the deployments with these requirements to the PNI object through labels on the pod spec pointing to this object identifier. 
