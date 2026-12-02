package v1alpha1

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

func TestNodeInfoImmutableFields(t *testing.T) {
	tests := []struct {
		name        string
		oldSpec     map[string]any
		newSpec     map[string]any
		expectError string
	}{
		{
			name:    "unchanged",
			oldSpec: map[string]any{"vmUniqueID": "vm-1"},
			newSpec: map[string]any{"vmUniqueID": "vm-1"},
		},
		{
			name:        "changed",
			oldSpec:     map[string]any{"vmUniqueID": "vm-1"},
			newSpec:     map[string]any{"vmUniqueID": "vm-2"},
			expectError: "vmUniqueID is immutable once set",
		},
		{
			name:        "emptied",
			oldSpec:     map[string]any{"vmUniqueID": "vm-1"},
			newSpec:     map[string]any{"vmUniqueID": ""},
			expectError: "vmUniqueID is immutable once set",
		},
		{
			name:        "removed-field",
			oldSpec:     map[string]any{"vmUniqueID": "vm-1"},
			newSpec:     map[string]any{},
			expectError: "vmUniqueID is immutable once set",
		},
		{
			name:        "removed-spec",
			oldSpec:     map[string]any{"vmUniqueID": "vm-1"},
			expectError: "vmUniqueID is immutable once set",
		},
		{
			name:    "added-field",
			oldSpec: map[string]any{},
			newSpec: map[string]any{"vmUniqueID": "vm-1"},
		},
		{
			name:    "added-spec",
			newSpec: map[string]any{"vmUniqueID": "vm-1"},
		},
		{
			name:    "empty-value-unchanged",
			oldSpec: map[string]any{"vmUniqueID": ""},
			newSpec: map[string]any{"vmUniqueID": ""},
		},
		{
			name:        "empty-value-changed",
			oldSpec:     map[string]any{"vmUniqueID": ""},
			newSpec:     map[string]any{"vmUniqueID": "vm-1"},
			expectError: "vmUniqueID is immutable once set",
		},
		{
			name:        "empty-value-removed",
			oldSpec:     map[string]any{"vmUniqueID": ""},
			newSpec:     map[string]any{},
			expectError: "vmUniqueID is immutable once set",
		},
		{
			name:        "null-value",
			oldSpec:     map[string]any{"vmUniqueID": "vm-1"},
			newSpec:     map[string]any{"vmUniqueID": nil},
			expectError: "vmUniqueID is immutable once set",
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
			oldSpec: map[string]any{"vmUniqueID": "vm-1", "homeAZ": "AZ01"},
			newSpec: map[string]any{"vmUniqueID": "vm-1", "homeAZ": "AZ01"},
		},
		{
			name:        "homeaz-changed",
			oldSpec:     map[string]any{"vmUniqueID": "vm-1", "homeAZ": "AZ01"},
			newSpec:     map[string]any{"vmUniqueID": "vm-1", "homeAZ": "AZ02"},
			expectError: "homeAZ can only change from AZ00",
		},
		{
			name:    "homeaz-added-field",
			oldSpec: map[string]any{"vmUniqueID": "vm-1"},
			newSpec: map[string]any{"vmUniqueID": "vm-1", "homeAZ": "AZ01"},
		},
		{
			name:    "homeaz-added-spec",
			newSpec: map[string]any{"homeAZ": "AZ01"},
		},
		{
			name:        "homeaz-removed-field",
			oldSpec:     map[string]any{"vmUniqueID": "vm-1", "homeAZ": "AZ01"},
			newSpec:     map[string]any{"vmUniqueID": "vm-1"},
			expectError: "homeAZ cannot be removed once set",
		},
		{
			name:        "homeaz-removed-spec",
			oldSpec:     map[string]any{"homeAZ": "AZ01"},
			expectError: "homeAZ cannot be removed once set",
		},
		{
			name:        "homeaz-cleared",
			oldSpec:     map[string]any{"homeAZ": "AZ01"},
			newSpec:     map[string]any{"homeAZ": ""},
			expectError: "homeAZ can only change from AZ00",
		},
		{
			name:        "homeaz-null",
			oldSpec:     map[string]any{"homeAZ": "AZ01"},
			newSpec:     map[string]any{"homeAZ": nil},
			expectError: "homeAZ cannot be removed once set",
		},
		{
			name:    "homeaz-zero-unchanged",
			oldSpec: map[string]any{"homeAZ": "AZ00"},
			newSpec: map[string]any{"homeAZ": "AZ00"},
		},
		{
			name:    "homeaz-zero-to-zone",
			oldSpec: map[string]any{"homeAZ": "AZ00"},
			newSpec: map[string]any{"homeAZ": "AZ01"},
		},
		{
			name:    "homeaz-zero-to-zone99",
			oldSpec: map[string]any{"homeAZ": "AZ00"},
			newSpec: map[string]any{"homeAZ": "AZ99"},
		},
		{
			name:        "homeaz-zone-to-zero",
			oldSpec:     map[string]any{"homeAZ": "AZ01"},
			newSpec:     map[string]any{"homeAZ": "AZ00"},
			expectError: "homeAZ can only change from AZ00",
		},
		{
			name:        "homeaz-zero-removed-field",
			oldSpec:     map[string]any{"homeAZ": "AZ00"},
			newSpec:     map[string]any{},
			expectError: "homeAZ cannot be removed once set",
		},
		{
			name:        "homeaz-zero-removed-spec",
			oldSpec:     map[string]any{"homeAZ": "AZ00"},
			expectError: "homeAZ cannot be removed once set",
		},
		{
			name:        "homeaz-zero-null",
			oldSpec:     map[string]any{"homeAZ": "AZ00"},
			newSpec:     map[string]any{"homeAZ": nil},
			expectError: "homeAZ cannot be removed once set",
		},
		{
			name:        "homeaz-zero-cleared",
			oldSpec:     map[string]any{"homeAZ": "AZ00"},
			newSpec:     map[string]any{"homeAZ": ""},
			expectError: "should match",
		},
		{
			name:        "homeaz-zero-lowercase",
			oldSpec:     map[string]any{"homeAZ": "AZ00"},
			newSpec:     map[string]any{"homeAZ": "az01"},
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
