package ipampool

import (
	"testing"

	v1 "k8s.io/api/core/v1"
)

func TestPodIPDemandListener(t *testing.T) {
	tests := []struct {
		name     string
		pods     []v1.Pod
		expected int
	}{
		{
			name:     "empty pod list",
			pods:     []v1.Pod{},
			expected: 0,
		},
		{
			name: "single running pod",
			pods: []v1.Pod{
				{Status: v1.PodStatus{Phase: v1.PodRunning}},
			},
			expected: 1,
		},
		{
			name: "multiple running pods",
			pods: []v1.Pod{
				{Status: v1.PodStatus{Phase: v1.PodRunning}},
				{Status: v1.PodStatus{Phase: v1.PodPending}},
			},
			expected: 2,
		},
		{
			name: "mix of running and terminal pods",
			pods: []v1.Pod{
				{Status: v1.PodStatus{Phase: v1.PodRunning}},
				{Status: v1.PodStatus{Phase: v1.PodSucceeded}},
				{Status: v1.PodStatus{Phase: v1.PodFailed}},
				{Status: v1.PodStatus{Phase: v1.PodPending}},
			},
			expected: 2,
		},
		{
			name: "only terminal pods",
			pods: []v1.Pod{
				{Status: v1.PodStatus{Phase: v1.PodSucceeded}},
				{Status: v1.PodStatus{Phase: v1.PodFailed}},
			},
			expected: 0,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ch := make(chan int, 1)
			listener := PodIPDemandListener(ch)

			listener(tt.pods)

			select {
			case result := <-ch:
				if result != tt.expected {
					t.Errorf("expected %d, got %d", tt.expected, result)
				}
			default:
				t.Error("expected value in channel")
			}
		})
	}
}
