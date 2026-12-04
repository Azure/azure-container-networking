package v1alpha1

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

func TestNodeInfoHomeAZTransitions(t *testing.T) {
	const (
		homeAZField        = "homeAZ"
		homeAZ             = "AZ01"
		unknownHomeAZ      = "AZ00"
		homeAZChangeError  = "homeAZ can only change from AZ00"
		homeAZRemovalError = "homeAZ cannot be removed once set"
	)

	tests := []struct {
		name        string
		oldSpec     map[string]any
		newSpec     map[string]any
		expectError string
	}{
		{
			name:    "unchanged",
			oldSpec: map[string]any{homeAZField: homeAZ},
			newSpec: map[string]any{homeAZField: homeAZ},
		},
		{
			name:        "changed",
			oldSpec:     map[string]any{homeAZField: homeAZ},
			newSpec:     map[string]any{homeAZField: "AZ02"},
			expectError: homeAZChangeError,
		},
		{
			name:    "added-field",
			oldSpec: map[string]any{},
			newSpec: map[string]any{homeAZField: homeAZ},
		},
		{
			name:    "added-spec",
			newSpec: map[string]any{homeAZField: homeAZ},
		},
		{
			name:        "removed-field",
			oldSpec:     map[string]any{homeAZField: homeAZ},
			newSpec:     map[string]any{},
			expectError: homeAZRemovalError,
		},
		{
			name:        "removed-spec",
			oldSpec:     map[string]any{homeAZField: homeAZ},
			expectError: homeAZRemovalError,
		},
		{
			name:        "cleared",
			oldSpec:     map[string]any{homeAZField: homeAZ},
			newSpec:     map[string]any{homeAZField: ""},
			expectError: homeAZChangeError,
		},
		{
			name:        "null",
			oldSpec:     map[string]any{homeAZField: homeAZ},
			newSpec:     map[string]any{homeAZField: nil},
			expectError: homeAZRemovalError,
		},
		{
			name:    "zero-unchanged",
			oldSpec: map[string]any{homeAZField: unknownHomeAZ},
			newSpec: map[string]any{homeAZField: unknownHomeAZ},
		},
		{
			name:    "zero-to-zone",
			oldSpec: map[string]any{homeAZField: unknownHomeAZ},
			newSpec: map[string]any{homeAZField: homeAZ},
		},
		{
			name:    "zero-to-zone99",
			oldSpec: map[string]any{homeAZField: unknownHomeAZ},
			newSpec: map[string]any{homeAZField: "AZ99"},
		},
		{
			name:        "zone-to-zero",
			oldSpec:     map[string]any{homeAZField: homeAZ},
			newSpec:     map[string]any{homeAZField: unknownHomeAZ},
			expectError: homeAZChangeError,
		},
		{
			name:        "zero-removed-field",
			oldSpec:     map[string]any{homeAZField: unknownHomeAZ},
			newSpec:     map[string]any{},
			expectError: homeAZRemovalError,
		},
		{
			name:        "zero-removed-spec",
			oldSpec:     map[string]any{homeAZField: unknownHomeAZ},
			expectError: homeAZRemovalError,
		},
		{
			name:        "zero-null",
			oldSpec:     map[string]any{homeAZField: unknownHomeAZ},
			newSpec:     map[string]any{homeAZField: nil},
			expectError: homeAZRemovalError,
		},
		{
			name:        "zero-cleared",
			oldSpec:     map[string]any{homeAZField: unknownHomeAZ},
			newSpec:     map[string]any{homeAZField: ""},
			expectError: "should match",
		},
		{
			name:        "zero-lowercase",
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
				"metadata":   map[string]any{"name": "homeaz-" + tt.name},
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
