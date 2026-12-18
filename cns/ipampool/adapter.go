package ipampool

import (
	v1 "k8s.io/api/core/v1"
)

func PodIPDemandListener(ch chan<- int) func([]v1.Pod) {
	return func(pods []v1.Pod) {
		// Filter out Pods in terminal phases (Succeeded/Failed) since they no longer
		// have network sandboxes and don't contribute to IP demand
		activePods := 0
		for i := range pods {
			if pods[i].Status.Phase != v1.PodSucceeded && pods[i].Status.Phase != v1.PodFailed {
				activePods++
			}
		}
		ch <- activePods
	}
}
