package v1alpha1

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

func TestNodeInfoImmutableFields(t *testing.T) {
	const (
		vmUniqueIDField          = "vmUniqueID"
		homeAZField              = "homeAZ"
		vmUniqueID               = "vm-1"
		homeAZ                   = "AZ01"
		unknownHomeAZ            = "AZ00"
		vmUniqueIDImmutableError = "vmUniqueID is immutable once set"
		homeAZChangeError        = "homeAZ can only change from AZ00"
		homeAZRemovalError       = "homeAZ cannot be removed once set"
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
		{
			name:    "homeaz-unchanged",
			oldSpec: map[string]any{vmUniqueIDField: vmUniqueID, homeAZField: homeAZ},
			newSpec: map[string]any{vmUniqueIDField: vmUniqueID, homeAZField: homeAZ},
		},
		{
			name:        "homeaz-changed",
			oldSpec:     map[string]any{vmUniqueIDField: vmUniqueID, homeAZField: homeAZ},
			newSpec:     map[string]any{vmUniqueIDField: vmUniqueID, homeAZField: "AZ02"},
			expectError: homeAZChangeError,
		},
		{
			name:    "homeaz-added-field",
			oldSpec: map[string]any{vmUniqueIDField: vmUniqueID},
			newSpec: map[string]any{vmUniqueIDField: vmUniqueID, homeAZField: homeAZ},
		},
		{
			name:    "homeaz-added-spec",
			newSpec: map[string]any{homeAZField: homeAZ},
		},
		{
			name:        "homeaz-removed-field",
			oldSpec:     map[string]any{vmUniqueIDField: vmUniqueID, homeAZField: homeAZ},
			newSpec:     map[string]any{vmUniqueIDField: vmUniqueID},
			expectError: homeAZRemovalError,
		},
		{
			name:        "homeaz-removed-spec",
			oldSpec:     map[string]any{homeAZField: homeAZ},
			expectError: homeAZRemovalError,
		},
		{
			name:        "homeaz-cleared",
			oldSpec:     map[string]any{homeAZField: homeAZ},
			newSpec:     map[string]any{homeAZField: ""},
			expectError: homeAZChangeError,
		},
		{
			name:        "homeaz-null",
			oldSpec:     map[string]any{homeAZField: homeAZ},
			newSpec:     map[string]any{homeAZField: nil},
			expectError: homeAZRemovalError,
		},
		{
			name:    "homeaz-zero-unchanged",
			oldSpec: map[string]any{homeAZField: unknownHomeAZ},
			newSpec: map[string]any{homeAZField: unknownHomeAZ},
		},
		{
			name:    "homeaz-zero-to-zone",
			oldSpec: map[string]any{homeAZField: unknownHomeAZ},
			newSpec: map[string]any{homeAZField: homeAZ},
		},
		{
			name:    "homeaz-zero-to-zone99",
			oldSpec: map[string]any{homeAZField: unknownHomeAZ},
			newSpec: map[string]any{homeAZField: "AZ99"},
		},
		{
			name:        "homeaz-zone-to-zero",
			oldSpec:     map[string]any{homeAZField: homeAZ},
			newSpec:     map[string]any{homeAZField: unknownHomeAZ},
			expectError: homeAZChangeError,
		},
		{
			name:        "homeaz-zero-removed-field",
			oldSpec:     map[string]any{homeAZField: unknownHomeAZ},
			newSpec:     map[string]any{},
			expectError: homeAZRemovalError,
		},
		{
			name:        "homeaz-zero-removed-spec",
			oldSpec:     map[string]any{homeAZField: unknownHomeAZ},
			expectError: homeAZRemovalError,
		},
		{
			name:        "homeaz-zero-null",
			oldSpec:     map[string]any{homeAZField: unknownHomeAZ},
			newSpec:     map[string]any{homeAZField: nil},
			expectError: homeAZRemovalError,
		},
		{
			name:        "homeaz-zero-cleared",
			oldSpec:     map[string]any{homeAZField: unknownHomeAZ},
			newSpec:     map[string]any{homeAZField: ""},
			expectError: "should match",
		},
		{
			name:        "homeaz-zero-lowercase",
			oldSpec:     map[string]any{homeAZField: unknownHomeAZ},
			newSpec:     map[string]any{homeAZField: "az01"},
			expectError: "should match",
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
				require.NoError(t, k8sClient.Delete(ctx, nodeInfo))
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
