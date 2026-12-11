// Copyright (c) Microsoft Corporation.
// Licensed under the MIT License.

package state

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Azure/azure-container-networking/cns"
	"github.com/Azure/azure-container-networking/cns/nodesubnet"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestExportLegacyRejectsUnimportedEmptyDB(t *testing.T) {
	db, _ := openTestDB(t)
	opts := exportPaths(t)
	writeRollbackDestination(t, opts.CNSJSONPath, []byte(`{"ContainerNetworkService":{}}`))
	writeRollbackDestination(t, opts.EndpointJSONPath, []byte(`{"Endpoints":{}}`))

	changed, err := db.ExportLegacy(context.Background(), opts)
	require.ErrorIs(t, err, ErrRollbackNotAuthoritative)
	assert.False(t, changed)
	assert.Equal(t, `{"ContainerNetworkService":{}}`, string(readRollbackFile(t, opts.CNSJSONPath)))
	assert.Equal(t, `{"Endpoints":{}}`, string(readRollbackFile(t, opts.EndpointJSONPath)))
}

func TestDryRunImportLegacyAndShadowMetrics(t *testing.T) {
	ctx := context.Background()
	reg := prometheus.NewRegistry()
	metrics, err := NewMetrics(reg)
	require.NoError(t, err)
	require.NoError(t, metrics.ObserveShadowImport(ResultSuccess))
	require.NoError(t, metrics.ObserveShadowImport(ResultNoop))
	require.Error(t, metrics.ObserveShadowImport("invalid-result"))

	var nilMetrics *Metrics
	require.NoError(t, nilMetrics.ObserveShadowImport(ResultSuccess))

	missingDir := t.TempDir()
	ok, err := DryRunImportLegacy(ctx, ImportOptions{
		CNSPath:             filepath.Join(missingDir, "azure-cns.json"),
		EndpointPath:        filepath.Join(missingDir, "azure-endpoints.json"),
		ManageEndpointState: true,
		AllowMissingCNS:     true,
		BootID:              "boot-shadow",
	})
	require.NoError(t, err)
	assert.False(t, ok)

	cnsData, endpointData := completeLegacyImportData(t)
	opts := writeLegacyImportFiles(t, cnsData, endpointData, true)
	ok, err = DryRunImportLegacy(ctx, opts)
	require.NoError(t, err)
	assert.True(t, ok)
}

func TestImportLegacyRepairsDncPartitionKeyEmptyIfnameDeleteIntentsAndMissingFiles(t *testing.T) {
	ctx := context.Background()
	validCNS, validEndpoint := completeLegacyImportData(t)

	cnsData := mutateLegacyCNS(t, validCNS, func(source map[string]any) {
		source["DncPartitionKey"] = "partition-42"
		statuses := source["ContainerStatus"].(map[string]any)
		request := statuses[importNC2].(map[string]any)["CreateNetworkContainerRequest"].(map[string]any)
		request["SecondaryIPConfigs"] = map[string]any{
			importNet1Address: map[string]any{"IPAddress": importNet1Address, "NCVersion": float64(8)},
		}
	})
	endpointData := mutateLegacyEndpointEnvelope(t, validEndpoint, func(envelope map[string]any) {
		delete(envelope, "DeleteIntents")
		envelope["EndpointDeleteIntents"] = map[string]any{
			"deleted-live": map[string]any{"createdAt": testNow.Add(-time.Minute).Format(time.RFC3339Nano)},
			"deleted-old":  map[string]any{"createdAt": testNow.Add(-time.Hour).Format(time.RFC3339Nano)},
		}
		endpoints := envelope["Endpoints"].(map[string]any)
		c1 := endpoints[importContainerID].(map[string]any)
		ifmap := c1["ifnameToIPMap"].(map[string]any)
		eth0 := ifmap[importIfname].(map[string]any)
		eth0["nicType"] = ""
		ifmap[""] = eth0
		delete(ifmap, importIfname)
		// Stale endpoint record whose delete intent is live must not reclaim IP ownership.
		endpoints["deleted-live"] = map[string]any{
			"PodName":      "stale-pod",
			"PodNamespace": "ns-1",
			"IfnameToIPMap": map[string]any{
				"eth0": map[string]any{
					"IPv4":    encodeIPNets(t, importIPv4Address+"/24"),
					"NICType": string(cns.InfraNIC),
				},
			},
		}
		// Nameless BackendNIC endpoint with zero IPs must import without requiring an assignment.
		endpoints["backend-only"] = map[string]any{
			"IfnameToIPMap": map[string]any{
				"eth2": map[string]any{
					"NICType": string(cns.BackendNIC),
				},
			},
		}
	})

	db, _ := openTestDB(t)
	opts := writeLegacyImportFiles(t, cnsData, endpointData, true)
	opts.Now = testNow
	opts.DeleteIntentTTL = testDeleteIntentTTL
	changed, err := db.ImportLegacy(ctx, opts)
	require.NoError(t, err)
	assert.True(t, changed)

	snap := requireValidSnapshot(t, db)
	assert.Equal(t, "partition-42", snap.Metadata.DncPartitionKey)
	assert.Contains(t, snap.IPs, importNet1Address)
	assert.Contains(t, snap.Endpoints[importContainerID].IfnameToIPMap, "eth0")
	assert.Equal(t, cns.InfraNIC, snap.Endpoints[importContainerID].IfnameToIPMap["eth0"].NICType)
	assert.NotContains(t, snap.Endpoints, "deleted-live")
	assert.Contains(t, snap.DeleteIntents, "deleted-live")
	assert.NotContains(t, snap.DeleteIntents, "deleted-old")
	assert.Contains(t, snap.Endpoints, "backend-only")
	assert.NotContains(t, snap.Assignments, "backend-only")

	// Export and verify DncPartitionKey and EndpointDeleteIntents round-trip.
	paths := exportPaths(t)
	exported, err := db.ExportLegacy(ctx, paths)
	require.NoError(t, err)
	assert.True(t, exported)
	assert.Contains(t, string(readRollbackFile(t, paths.CNSJSONPath)), `"DncPartitionKey": "partition-42"`)
	assert.Contains(t, string(readRollbackFile(t, paths.EndpointJSONPath)), `"EndpointDeleteIntents"`)

	// Fresh node with AllowMissingCNS imports cleanly as empty authoritative Bolt DB.
	freshDB, _ := openTestDB(t)
	emptyDir := t.TempDir()
	changed, err = freshDB.ImportLegacy(ctx, ImportOptions{
		CNSPath:             filepath.Join(emptyDir, "azure-cns.json"),
		EndpointPath:        filepath.Join(emptyDir, "azure-endpoints.json"),
		ManageEndpointState: true,
		AllowMissingCNS:     true,
		BootID:              "fresh-boot",
	})
	require.NoError(t, err)
	assert.True(t, changed)
	freshSnap := requireValidSnapshot(t, freshDB)
	assert.True(t, freshSnap.Metadata.LegacyImportComplete)
	assert.Equal(t, AuthorityBolt, freshSnap.Metadata.Authority)
}

func TestReimportLegacyPreservesEndpointsAndIntentsOnSameBoot(t *testing.T) {
	ctx := context.Background()
	db, _ := openPopulatedExportDB(t)
	paths := exportPaths(t)
	changed, err := db.ExportLegacy(ctx, paths)
	require.NoError(t, err)
	require.True(t, changed)

	// Re-importing on the SAME OS boot ("export-boot") must NOT run ClearEndpoints or wipe DeleteIntents!
	changed, err = db.ReimportLegacy(ctx, ImportOptions{
		CNSPath:             paths.CNSJSONPath,
		EndpointPath:        paths.EndpointJSONPath,
		ManageEndpointState: true,
		BootID:              "export-boot",
	}, BootPolicy{ClearEndpoints: true, ResetReadiness: true})
	require.NoError(t, err)
	assert.True(t, changed)

	after := requireValidSnapshot(t, db)
	assert.Contains(t, after.Endpoints, exportContainerID)
	assert.Contains(t, after.Assignments, exportContainerID)
	assert.Contains(t, after.DeleteIntents, "deleted-container")
	assert.Equal(t, "6", after.NetworkContainers[exportNC1].HostVersion)
}

func TestInfraIDPodSchemeReplayRollbackDeleteWithIntentAndNodeSubnetBoot(t *testing.T) {
	ctx := context.Background()
	db, _ := openTestDB(t)
	ncReq := completeNetworkContainerRequest()
	ncReq.NetworkContainerid = nodesubnet.NodeSubnetNCID
	_, err := db.ApplyNetworkContainer(
		ctx,
		NewNetworkContainerRecord(nodesubnet.NodeSubnetNCID, "0", "0", true, ncReq),
		[]IPRecord{{ID: testIPID1, IPAddress: testIPv4Address, NCID: nodesubnet.NodeSubnetNCID}},
	)
	require.NoError(t, err)

	booted, err := db.ApplyBoot(ctx, "boot-ns", BootPolicy{ResetReadiness: true})
	require.NoError(t, err)
	assert.True(t, booted)
	assert.Equal(t, "0", requireValidSnapshot(t, db).NetworkContainers[nodesubnet.NodeSubnetNCID].HostVersion)

	// InfraIDPodInfoScheme sets PodKey == InfraContainerID while InterfaceID == container[:8]-eth0.
	endpoint := EndpointRecord{
		PodName:      testPodName,
		PodNamespace: testPodNamespace,
		IfnameToIPMap: map[string]*IPInfoRecord{
			"eth0": {
				IPv4: []net.IPNet{{
					IP:   net.ParseIP(testIPv4Address),
					Mask: net.CIDRMask(24, 32),
				}},
				NetworkContainerID: nodesubnet.NodeSubnetNCID,
				NICType:            cns.InfraNIC,
			},
		},
	}
	importedStyle := AssignmentRecord{
		Pod: PodIdentity{
			PodKey:           "container-abcdef12",
			InfraContainerID: "container-abcdef12",
			PodName:          testPodName,
			PodNamespace:     testPodNamespace,
		},
		IPIDs: []string{testIPID1},
	}
	_, err = db.AssignEndpoint(ctx, importedStyle, endpoint, testNow, testDeleteIntentTTL)
	require.NoError(t, err)

	// Replay with InterfaceID set upgrades the imported assignment cleanly.
	withInterfaceID := importedStyle
	withInterfaceID.Pod.InterfaceID = "containe-eth0"
	changed, err := db.AssignEndpoint(ctx, withInterfaceID, endpoint, testNow, testDeleteIntentTTL)
	require.NoError(t, err)
	assert.True(t, changed)
	assert.Equal(t, "containe-eth0", requireValidSnapshot(t, db).Assignments["container-abcdef12"].Pod.InterfaceID)

	// Patch with empty InterfaceID still matches the container assignment.
	patched := endpoint
	patched.IfnameToIPMap["eth0"].HostVethName = "azv123"
	changed, err = db.PatchEndpoint(ctx, importedStyle.Pod, patched, testNow, testDeleteIntentTTL)
	require.NoError(t, err)
	assert.True(t, changed)

	// RollbackEndpointIfGeneration removes endpoint + assignment + owners WITHOUT creating a tombstone.
	gen := readMetadata(t, db).Generation
	rolledBack, err := db.RollbackEndpointIfGeneration(ctx, gen, "container-abcdef12", nil)
	require.NoError(t, err)
	assert.True(t, rolledBack)
	afterRollback := requireValidSnapshot(t, db)
	assert.Empty(t, afterRollback.Endpoints)
	assert.Empty(t, afterRollback.Assignments)
	assert.Empty(t, afterRollback.IPOwners)
	assert.Empty(t, afterRollback.DeleteIntents)

	// Immediate re-ADD succeeds because RollbackEndpointIfGeneration left no tombstone.
	_, err = db.AssignEndpoint(ctx, withInterfaceID, endpoint, testNow, testDeleteIntentTTL)
	require.NoError(t, err)

	// DeleteEndpointWithIntentIfGeneration deletes endpoint + assignment + owners AND writes tombstone.
	gen = readMetadata(t, db).Generation
	deleted, err := db.DeleteEndpointWithIntentIfGeneration(ctx, gen, "container-abcdef12", testNow, nil)
	require.NoError(t, err)
	assert.True(t, deleted)
	afterDelete := requireValidSnapshot(t, db)
	assert.Empty(t, afterDelete.Endpoints)
	assert.Empty(t, afterDelete.Assignments)
	assert.Contains(t, afterDelete.DeleteIntents, "container-abcdef12")
	_, err = db.DeleteEndpointWithIntentIfGeneration(ctx, afterDelete.Metadata.Generation, "container-abcdef12", testNow, nil)
	require.ErrorIs(t, err, ErrNotFound)

	// Release with empty PodName/PodNamespace (fsnotify missed delete) is also accepted.
	_, err = db.AssignEndpoint(ctx, withInterfaceID, endpoint, testNow.Add(testDeleteIntentTTL), testDeleteIntentTTL)
	require.NoError(t, err)
	released, err := db.ReleaseEndpoint(ctx, PodIdentity{
		PodKey:           "container-abcdef12",
		InfraContainerID: "container-abcdef12",
	}, testNow.Add(testDeleteIntentTTL+time.Second))
	require.NoError(t, err)
	assert.True(t, released)

	// Edge cases for RollbackEndpointIfGeneration, DeleteEndpointWithIntentIfGeneration, and DryRunImportLegacy.
	_, err = db.RollbackEndpointIfGeneration(ctx, 0, "", nil)
	require.ErrorIs(t, err, ErrInvalidInput)
	_, err = db.RollbackEndpointIfGeneration(ctx, 999999, "container-abcdef12", nil)
	require.ErrorIs(t, err, ErrStaleGeneration)
	gen = readMetadata(t, db).Generation
	rolledNoop, err := db.RollbackEndpointIfGeneration(ctx, gen, "nonexistent", func(Snapshot) error { return nil })
	require.NoError(t, err)
	assert.False(t, rolledNoop)
	_, err = db.RollbackEndpointIfGeneration(ctx, gen, "nonexistent", func(Snapshot) error { return errAbort })
	require.ErrorIs(t, err, errAbort)

	badCNSPath := filepath.Join(t.TempDir(), "bad-cns.json")
	require.NoError(t, writeTestFile(badCNSPath, []byte(`not-json`)))
	_, err = DryRunImportLegacy(ctx, ImportOptions{CNSPath: badCNSPath, BootID: "boot-bad"})
	require.ErrorIs(t, err, ErrLegacyImportSource)

	_, err = db.DeleteEndpointWithIntentIfGeneration(ctx, 0, "", testNow, nil)
	require.ErrorIs(t, err, ErrInvalidInput)
	_, err = db.DeleteEndpointWithIntentIfGeneration(ctx, 0, "c", time.Time{}, nil)
	require.ErrorIs(t, err, ErrInvalidInput)
	_, err = db.DeleteEndpointWithIntentIfGeneration(ctx, 999999, "c", testNow, nil)
	require.ErrorIs(t, err, ErrStaleGeneration)

	_, err = DryRunImportLegacy(ctx, ImportOptions{})
	require.ErrorIs(t, err, ErrInvalidInput)
	canceledCtx, cancel := context.WithCancel(ctx)
	cancel()
	_, err = DryRunImportLegacy(canceledCtx, ImportOptions{CNSPath: "a", BootID: "b"})
	require.ErrorIs(t, err, context.Canceled)

	_, err = normalizeLegacyEndpointInterfaces(EndpointRecord{
		IfnameToIPMap: map[string]*IPInfoRecord{"": nil},
	})
	require.ErrorIs(t, err, ErrInvalidInput)
	_, err = normalizeLegacyEndpointInterfaces(EndpointRecord{
		IfnameToIPMap: map[string]*IPInfoRecord{"": {}, "eth0": {}},
	})
	require.ErrorIs(t, err, ErrInvalidInput)

	gen = readMetadata(t, db).Generation
	durableSnap := requireValidSnapshot(t, db)
	durable := DurableState{
		NetworkContainers:    durableSnap.NetworkContainers,
		IPs:                  durableSnap.IPs,
		Networks:             durableSnap.Networks,
		OrchestratorContexts: durableSnap.OrchestratorContexts,
		PnPIDByMAC:           durableSnap.PnPIDByMAC,
	}
	metaUpdate := durableSnap.Metadata
	metaUpdate.DncPartitionKey = "partition-99"
	metaUpdate.NodeID = "node-99"
	replaced, err := db.ReplaceDurableStateAndMetadata(ctx, gen, durable, metaUpdate)
	require.NoError(t, err)
	assert.True(t, replaced)
	assert.Equal(t, "partition-99", requireValidSnapshot(t, db).Metadata.DncPartitionKey)
	_, err = db.ReplaceDurableStateAndMetadata(ctx, 999999, durable, metaUpdate)
	require.ErrorIs(t, err, ErrStaleGeneration)
	badDurable := durable
	badDurable.NetworkContainers = map[string]NetworkContainerRecord{"mismatch": {ID: "other"}}
	_, err = db.ReplaceDurableStateAndMetadata(ctx, gen+1, badDurable, metaUpdate)
	require.ErrorIs(t, err, ErrInvalidInput)

	// Assign an endpoint, then verify ReplaceDurableStateAndMetadata rejects removing its IP.
	_, err = db.AssignEndpoint(ctx, withInterfaceID, endpoint, testNow.Add(3*testDeleteIntentTTL), testDeleteIntentTTL)
	require.NoError(t, err)
	gen = readMetadata(t, db).Generation
	_, err = db.RollbackEndpointIfGeneration(ctx, gen, "container-abcdef12", func(Snapshot) error {
		return errAbort
	})
	require.ErrorIs(t, err, errAbort)
	_, err = db.DeleteEndpointWithIntentIfGeneration(ctx, gen, "container-abcdef12", testNow.Add(4*testDeleteIntentTTL), func(Snapshot) error {
		return errAbort
	})
	require.ErrorIs(t, err, errAbort)

	emptyDurable := NewDurableState()
	_, err = db.ReplaceDurableStateAndMetadata(ctx, gen, emptyDurable, metaUpdate)
	require.ErrorIs(t, err, ErrInvalidInput)

	durableWithNetwork := durable
	durableWithNetwork.Networks = map[string]NetworkRecord{
		"net-extra": {NetworkName: "net-extra"},
	}
	_, err = db.ReplaceDurableStateAndMetadata(ctx, gen, durableWithNetwork, metaUpdate)
	require.NoError(t, err)
}

func writeTestFile(path string, data []byte) error {
	return os.WriteFile(path, data, 0o600)
}
