package v1alpha1

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

func TestNodeInfoVMUniqueIDImmutable(t *testing.T) {
	const (
		vmUniqueIDField          = "vmUniqueID"
		vmUniqueID               = "vm-1"
		vmUniqueIDImmutableError = "vmUniqueID is immutable once set"
	)

	tests := []struct {
		name        string
		oldSpec     map[string]any
		newSpec     map[string]any
		expectError string
	}{
		{
			name:    "unchanged",
			oldSpec: map[string]any{vmUniqueIDField: vmUniqueID},
			newSpec: map[string]any{vmUniqueIDField: vmUniqueID},
		},
		{
			name:        "changed",
			oldSpec:     map[string]any{vmUniqueIDField: vmUniqueID},
			newSpec:     map[string]any{vmUniqueIDField: "vm-2"},
			expectError: vmUniqueIDImmutableError,
		},
		{
			name:        "emptied",
			oldSpec:     map[string]any{vmUniqueIDField: vmUniqueID},
			newSpec:     map[string]any{vmUniqueIDField: ""},
			expectError: vmUniqueIDImmutableError,
		},
		{
			name:        "removed-field",
			oldSpec:     map[string]any{vmUniqueIDField: vmUniqueID},
			newSpec:     map[string]any{},
			expectError: vmUniqueIDImmutableError,
		},
		{
			name:        "removed-spec",
			oldSpec:     map[string]any{vmUniqueIDField: vmUniqueID},
			expectError: vmUniqueIDImmutableError,
		},
		{
			name:    "added-field",
			oldSpec: map[string]any{},
			newSpec: map[string]any{vmUniqueIDField: vmUniqueID},
		},
		{
			name:    "added-spec",
			newSpec: map[string]any{vmUniqueIDField: vmUniqueID},
		},
		{
			name:    "empty-value-unchanged",
			oldSpec: map[string]any{vmUniqueIDField: ""},
			newSpec: map[string]any{vmUniqueIDField: ""},
		},
		{
			name:        "empty-value-changed",
			oldSpec:     map[string]any{vmUniqueIDField: ""},
			newSpec:     map[string]any{vmUniqueIDField: vmUniqueID},
			expectError: vmUniqueIDImmutableError,
		},
		{
			name:        "empty-value-removed",
			oldSpec:     map[string]any{vmUniqueIDField: ""},
			newSpec:     map[string]any{},
			expectError: vmUniqueIDImmutableError,
		},
		{
			name:        "null-value",
			oldSpec:     map[string]any{vmUniqueIDField: vmUniqueID},
			newSpec:     map[string]any{vmUniqueIDField: nil},
			expectError: vmUniqueIDImmutableError,
		},
		{
			name:    "absent-field-unchanged",
			oldSpec: map[string]any{},
			newSpec: map[string]any{},
		},
		{
			name: "absent-spec-unchanged",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()
			nodeInfo := &unstructured.Unstructured{Object: map[string]any{
				"apiVersion": GroupVersion.String(),
				"kind":       "NodeInfo",
				"metadata":   map[string]any{"name": "immutable-" + tt.name},
			}}
			if tt.oldSpec != nil {
				nodeInfo.Object["spec"] = tt.oldSpec
			}
			require.NoError(t, k8sClient.Create(ctx, nodeInfo))
			t.Cleanup(func() {
				if err := k8sClient.Delete(ctx, nodeInfo); err != nil && !apierrors.IsNotFound(err) {
					t.Logf("failed to delete NodeInfo %s during cleanup: %v", nodeInfo.GetName(), err)
				}
			})

			if tt.newSpec == nil {
				delete(nodeInfo.Object, "spec")
			} else {
				nodeInfo.Object["spec"] = tt.newSpec
			}
			err := k8sClient.Update(ctx, nodeInfo)
			if tt.expectError != "" {
				require.Error(t, err)
				require.True(t, apierrors.IsInvalid(err), "expected validation error, got %v", err)
				require.ErrorContains(t, err, tt.expectError)
			} else {
				require.NoError(t, err)
			}
		})
	}
}
