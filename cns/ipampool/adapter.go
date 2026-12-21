package ipampool

import (
	"context"

	v1 "k8s.io/api/core/v1"
)

func PodIPDemandListener(ch chan<- int) func(context.Context, []v1.Pod) {
	return func(ctx context.Context, pods []v1.Pod) {
		// Filter out Pods in terminal phases (Succeeded/Failed) since they no longer
		// have network sandboxes and don't contribute to IP demand
		activePods := 0
		for i := range pods {
			if pods[i].Status.Phase != v1.PodSucceeded && pods[i].Status.Phase != v1.PodFailed {
				activePods++
			}
		}
		select {
		case ch <- activePods:
		case <-ctx.Done():
		}
	}
}
