package cni

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestParseNetworkConfigCNSSocketPath(t *testing.T) {
	config, err := ParseNetworkConfig([]byte(`{"cnsSocketPath":"/var/run/azure-cns/cns.sock"}`))
	require.NoError(t, err)
	require.Equal(t, "/var/run/azure-cns/cns.sock", config.CNSSocketPath)
}

func TestParseNetworkConfigCNSRequestTimeoutSeconds(t *testing.T) {
	zero, thirty := 0, 30
	tests := []struct {
		name     string
		config   string
		expected *int
		wantErr  error
	}{
		{name: "unset", config: `{}`, expected: nil},
		{name: "null", config: `{"cnsRequestTimeoutSeconds":null}`, expected: nil},
		{name: "zero", config: `{"cnsRequestTimeoutSeconds":0}`, expected: &zero},
		{name: "positive", config: `{"cnsRequestTimeoutSeconds":30}`, expected: &thirty},
		{name: "negative", config: `{"cnsRequestTimeoutSeconds":-5}`, wantErr: errInvalidCNSRequestTimeout},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			config, err := ParseNetworkConfig([]byte(tt.config))
			if tt.wantErr != nil {
				require.ErrorIs(t, err, tt.wantErr)
				return
			}
			require.NoError(t, err)
			require.Equal(t, tt.expected, config.CNSRequestTimeoutSeconds)
		})
	}
}
