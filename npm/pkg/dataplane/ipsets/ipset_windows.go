package ipsets

import "slices"

// isIPAffiliated checks that the same pod owns the IP, including through a list.
func (set *IPSet) isIPAffiliated(ip, podKey string) bool {
	if set.Kind == HashSet {
		if key, ok := set.IPPodKey[ip]; ok && key == podKey {
			return true
		}
		_, found := slices.BinarySearch(set.additionalIPPodKeys[ip], podKey)
		return found
	}
	for _, memberSet := range set.MemberIPSets {
		if memberSet.isIPAffiliated(ip, podKey) {
			return true
		}
	}
	return false
}
