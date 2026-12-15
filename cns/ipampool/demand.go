package ipampool

import v1 "k8s.io/api/core/v1"

// PodIPDemandListener counts non-terminal pods and sends the count to ch.
func PodIPDemandListener(ch chan<- int) func([]v1.Pod) {
	return func(pods []v1.Pod) {
		// Exclude Succeeded and Failed pods because they have no network sandbox.
		activePods := 0
		for i := range pods {
			if pods[i].Status.Phase != v1.PodSucceeded && pods[i].Status.Phase != v1.PodFailed {
				activePods++
			}
		}
		ch <- activePods
	}
}
