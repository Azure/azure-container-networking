package pod

import (
	"testing"

	"github.com/stretchr/testify/assert"
	v1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/event"
)

func TestPodActivityChanged(t *testing.T) {
	for _, tt := range []struct {
		name string
		from v1.PodPhase
		to   v1.PodPhase
		want bool
	}{
		{"job completes", v1.PodRunning, v1.PodSucceeded, true},
		{"pod fails", v1.PodPending, v1.PodFailed, true},
		{"pod becomes active", v1.PodFailed, v1.PodRunning, true},
		{"pod stays active", v1.PodPending, v1.PodRunning, false},
		{"pod stays terminal", v1.PodSucceeded, v1.PodFailed, false},
		{"phase unchanged", v1.PodRunning, v1.PodRunning, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			update := event.UpdateEvent{
				ObjectOld: &v1.Pod{Status: v1.PodStatus{Phase: tt.from}},
				ObjectNew: &v1.Pod{Status: v1.PodStatus{Phase: tt.to}},
			}
			assert.Equal(t, tt.want, podActivityChanged(update))
		})
	}
}
