package validate

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestConfigureChecksForBackend(t *testing.T) {
	t.Run("json preserves existing checks", func(t *testing.T) {
		got, err := configureChecksForBackend(linuxChecksMap["cilium"], linuxOS, StateBackendJSON)
		require.NoError(t, err)
		require.Len(t, got, 3)
		assert.Equal(t, cnsManagedStateFileCmd, got[0].cmd)
	})

	t.Run("bolt switches Linux cilium CNS check without changing check names", func(t *testing.T) {
		got, err := configureChecksForBackend(linuxChecksMap["cilium"], linuxOS, StateBackendBolt)
		require.NoError(t, err)
		require.Len(t, got, 3)
		assert.Equal(t, "cns", got[0].name)
		assert.Equal(t, validatorPod, got[0].podLabelSelector)
		assert.Equal(t, "debug", got[0].containerName)
		assert.Equal(t, cnsPersistentSnapshotLinuxCmd, got[0].cmd)
		assert.Equal(t, "cilium", got[1].name)
		assert.Equal(t, "cns cache", got[2].name)
	})

	t.Run("bolt switches Windows stateless CNS check to CNS pod snapshot endpoint", func(t *testing.T) {
		got, err := configureChecksForBackend(windowsChecksMap["stateless"], windowsOS, StateBackendBolt)
		require.NoError(t, err)
		require.Len(t, got, 3)
		assert.Equal(t, "hns", got[0].name)
		assert.Equal(t, "cns", got[1].name)
		assert.Equal(t, cnsWinLabelSelector, got[1].podLabelSelector)
		assert.Empty(t, got[1].containerName)
		assert.Equal(t, cnsPersistentSnapshotWindowsCmd, got[1].cmd)
		assert.Equal(t, "cns cache", got[2].name)
	})

	t.Run("bolt leaves CNI-managed cniv2 check names unchanged", func(t *testing.T) {
		got, err := configureChecksForBackend(linuxChecksMap["cniv2"], linuxOS, StateBackendBolt)
		require.NoError(t, err)
		require.Len(t, got, 2)
		assert.Equal(t, "cns cache", got[0].name)
		assert.Equal(t, "azure-vnet", got[1].name)
	})

	t.Run("invalid backend fails", func(t *testing.T) {
		_, err := configureChecksForBackend(linuxChecksMap["cilium"], linuxOS, "sqlite")
		require.ErrorContains(t, err, "unsupported validation state backend")
	})
}

func TestCNSPersistentSnapshotIPs(t *testing.T) {
	raw := []byte(`{
		"Metadata": {
			"schemaVersion": 1,
			"authority": "bolt",
			"bootID": "boot-1"
		},
		"Endpoints": {
			"ctr-1": {
				"podName": "pod-a",
				"podNamespace": "load-test",
				"ifnameToIPMap": {
					"eth0": {
						"ipv4": [{"IP": "10.244.0.10", "Mask": "////AA=="}],
						"ipv6": [{"IP": "fd00::10", "Mask": "/////////////////////w=="}],
						"nicType": "InfraNIC"
					},
					"eth1": {
						"ipv4": [{"IP": "10.240.1.5", "Mask": "////AA=="}],
						"nicType": "FrontendNIC"
					}
				}
			}
		},
		"Assignments": {
			"ctr-1": {
				"pod": {
					"podKey": "ctr-1",
					"infraContainerID": "ctr-1",
					"podName": "pod-a",
					"podNamespace": "load-test"
				},
				"ipIDs": ["ip-v4", "ip-v6"]
			}
		},
		"IPOwners": {
			"ip-v4": "ctr-1",
			"ip-v6": "ctr-1"
		}
	}`)

	got, err := cnsPersistentSnapshotIPs(raw)
	require.NoError(t, err)
	assert.Equal(t, map[string]string{
		"10.244.0.10": "pod-a",
		"fd00::10":    "pod-a",
	}, got)

	dualStack, err := cnsPersistentSnapshotDualStackIPs(raw)
	require.NoError(t, err)
	assert.Equal(t, map[string]string{
		"10.244.0.10": "pod-a",
		"fd00::10":    "pod-a",
	}, dualStack)
}

func TestCNSPersistentSnapshotIPsRejectsInvalidMetadata(t *testing.T) {
	for _, tt := range []struct {
		name string
		raw  string
	}{
		{name: "empty", raw: ""},
		{name: "wrong authority", raw: `{"Metadata":{"schemaVersion":1,"authority":"json","bootID":"b"}}`},
		{name: "zero schema", raw: `{"Metadata":{"schemaVersion":0,"authority":"bolt","bootID":"b"}}`},
		{name: "missing bootID", raw: `{"Metadata":{"schemaVersion":1,"authority":"bolt"}}`},
		{name: "orphaned owner", raw: `{"Metadata":{"schemaVersion":1,"authority":"bolt","bootID":"b"},"Endpoints":{},"Assignments":{},"IPOwners":{"ip-1":"ctr-1"}}`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			_, err := cnsPersistentSnapshotIPs([]byte(tt.raw))
			require.Error(t, err)
		})
	}
}
