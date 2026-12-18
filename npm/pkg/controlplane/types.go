package controlplane

import (
	"slices"
	"strings"

	dp "github.com/Azure/azure-container-networking/npm/pkg/dataplane"
	"github.com/Azure/azure-container-networking/npm/pkg/dataplane/ipsets"
)

const (
	IpsetApply      string = "IPSETAPPLY"
	IpsetRemove     string = "IPSETREMOVE"
	PolicyApply     string = "POLICYAPPLY"
	PolicyRemove    string = "POLICYREMOVE"
	ListReference   string = "LISTREFERENCE"
	PolicyReference string = "POLICYREFERENCE"
)

// ControllerIPSets is used in fan-out design for controller pod to calculate
// and push to daemon pod
type ControllerIPSets struct {
	*ipsets.IPSetMetadata
	// Keep the smallest pod key per member in the original gob field for older daemons.
	IPPodMetadata map[string]*dp.PodMetadata
	// AdditionalIPPodMetadata holds the remaining owners in pod key order.
	AdditionalIPPodMetadata map[string][]*dp.PodMetadata
	// MemberIPSets is used for listMaps to store child IP Sets
	MemberIPSets map[string]*ipsets.IPSetMetadata
	// ipsetReference keeps track of how many lists in the cache refer to this ipset
	ipsetReference map[string]struct{}
	// NetPolReference holds networkpolicy names where this IPSet
	// is being referred as part of rules
	// NetpolReference is not used currently, depending on testing we may decide to keep it
	// or delete it
	NetPolReference map[string]struct{}
}

func NewControllerIPSets(metadata *ipsets.IPSetMetadata) *ControllerIPSets {
	return &ControllerIPSets{
		IPSetMetadata:   metadata,
		IPPodMetadata:   make(map[string]*dp.PodMetadata),
		MemberIPSets:    make(map[string]*ipsets.IPSetMetadata),
		ipsetReference:  make(map[string]struct{}),
		NetPolReference: make(map[string]struct{}),
	}
}

// GetMetadata returns the metadata of the ipset
func (c *ControllerIPSets) GetMetadata() *ipsets.IPSetMetadata {
	return c.IPSetMetadata
}

func comparePodKey(pod *dp.PodMetadata, key string) int {
	return strings.Compare(pod.PodKey, key)
}

// AddPod reports whether the next snapshot must include a new owner.
func (c *ControllerIPSets) AddPod(pod *dp.PodMetadata) bool {
	ip := c.Type.MemberKey(pod.PodIP)
	if ip != pod.PodIP {
		pod = dp.NewPodMetadata(pod.PodKey, ip, pod.NodeName)
	}
	first := c.IPPodMetadata[ip]
	if first == nil {
		c.IPPodMetadata[ip] = pod
		return true
	}
	if first.PodKey == pod.PodKey {
		return false
	}
	if pod.PodKey < first.PodKey {
		c.IPPodMetadata[ip], pod = pod, first
	}
	others := c.AdditionalIPPodMetadata[ip]
	i, found := slices.BinarySearchFunc(others, pod.PodKey, comparePodKey)
	if found {
		return false
	}
	if c.AdditionalIPPodMetadata == nil {
		c.AdditionalIPPodMetadata = make(map[string][]*dp.PodMetadata)
	}
	c.AdditionalIPPodMetadata[ip] = slices.Insert(others, i, pod)
	return true
}

// RemovePod reports whether the owner was present in the snapshot.
func (c *ControllerIPSets) RemovePod(pod *dp.PodMetadata) bool {
	ip := c.Type.MemberKey(pod.PodIP)
	first := c.IPPodMetadata[ip]
	if first == nil {
		return false
	}
	others := c.AdditionalIPPodMetadata[ip]
	i := 0
	if first.PodKey == pod.PodKey {
		if len(others) == 0 {
			delete(c.IPPodMetadata, ip)
			return true
		}
		c.IPPodMetadata[ip] = others[0]
	} else {
		var found bool
		i, found = slices.BinarySearchFunc(others, pod.PodKey, comparePodKey)
		if !found {
			return false
		}
	}
	if len(others) == 1 {
		delete(c.AdditionalIPPodMetadata, ip)
		if len(c.AdditionalIPPodMetadata) == 0 {
			c.AdditionalIPPodMetadata = nil
		}
	} else {
		c.AdditionalIPPodMetadata[ip] = slices.Delete(others, i, i+1)
	}
	return true
}

// HasReferences checks if an ipset has references
func (c *ControllerIPSets) HasReferences() bool {
	return len(c.ipsetReference) > 0 || len(c.NetPolReference) > 0
}

// CanDelete checks for references and members
func (c *ControllerIPSets) CanDelete() bool {
	return c.HasReferences() &&
		(len(c.IPPodMetadata) > 0 || len(c.MemberIPSets) > 0)
}

func (c *ControllerIPSets) AddReference(referenceName, referenceType string) {
	switch referenceType {
	case ListReference:
		c.ipsetReference[referenceName] = struct{}{}
	case PolicyReference:
		c.NetPolReference[referenceName] = struct{}{}
	}
}

func (c *ControllerIPSets) DeleteReference(referenceName, referenceType string) {
	switch referenceType {
	case ListReference:
		delete(c.ipsetReference, referenceName)
	case PolicyReference:
		delete(c.NetPolReference, referenceName)
	}
}
