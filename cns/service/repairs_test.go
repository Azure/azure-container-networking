// Copyright 2026 Microsoft. All rights reserved.
// MIT License

package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/Azure/azure-container-networking/cns/state"
	"github.com/Azure/azure-container-networking/store"
	"github.com/prometheus/client_golang/prometheus"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestJSONStartupFenceBlocksStaleJSONWhenBoltIsAuthoritative(t *testing.T) {
	ctx := context.Background()
	paths := writeStartupLegacyState(t, "node-fenced")

	// 1. Before any DB exists, fence passes and shadow import succeeds!
	metrics, err := state.NewMetrics(prometheus.NewRegistry())
	require.NoError(t, err)
	require.NoError(t, checkJSONStartupFence(ctx, paths.databaseFile, state.Options{Timeout: 50 * time.Millisecond}))
	require.NoError(t, runShadowImportCheck(ctx, paths, true, true, metrics))

	// 2. Empty unimported DB (from an aborted canary before ImportLegacy) does NOT trip the fence AND rollback leaves JSON untouched!
	emptyDB, err := state.Open(paths.databaseFile, state.Options{})
	require.NoError(t, err)
	require.NoError(t, emptyDB.Close())
	require.NoError(t, checkJSONStartupFence(ctx, paths.databaseFile, state.Options{Timeout: 50 * time.Millisecond}))

	var events []string
	deps, _, _, _ := startupTestDependencies(t, &events)
	rollbackFromUnimported, err := newBoltPersistentStateStartup(
		ctx,
		boltPersistentStateConfig{
			paths:               paths,
			mode:                boltStartupRollback,
			manageEndpointState: true,
			options:             state.Options{Timeout: 50 * time.Millisecond},
		},
		func(context.Context) error { return nil },
		deps,
	)
	require.NoError(t, err)
	require.NoError(t, rollbackFromUnimported.Close())
	assert.Contains(t, string(mustReadFile(t, paths.stateFile)), "node-fenced")

	// 3. Once ImportLegacy completes (Authority=Bolt), normal JSON startup MUST fail closed!
	deps, _, _, _ = startupTestDependencies(t, &events)
	boltStartup, err := newBoltPersistentStateStartup(
		ctx,
		boltPersistentStateConfig{
			paths:               paths,
			mode:                boltStartupNormal,
			manageEndpointState: true,
			options:             state.Options{Timeout: 50 * time.Millisecond},
		},
		func(context.Context) error { return nil },
		deps,
	)
	require.NoError(t, err)
	require.NoError(t, boltStartup.Start(ctx))
	require.NoError(t, boltStartup.Close())

	err = checkJSONStartupFence(ctx, paths.databaseFile, state.Options{Timeout: 50 * time.Millisecond})
	require.ErrorIs(t, err, errBoltAuthorityActive)

	// 4. After proper rollback-to-json (Authority=JSON), normal JSON startup fence passes again!
	deps, _, _, _ = startupTestDependencies(t, &events)
	deps.restoreJSON = func(context.Context, store.KeyValueStore, store.KeyValueStore) error { return nil }
	rollbackStartup, err := newBoltPersistentStateStartup(
		ctx,
		boltPersistentStateConfig{
			paths:               paths,
			mode:                boltStartupRollback,
			manageEndpointState: true,
			options:             state.Options{Timeout: 50 * time.Millisecond},
		},
		func(context.Context) error { return nil },
		deps,
	)
	require.NoError(t, err)
	require.NoError(t, rollbackStartup.Start(ctx))
	require.NoError(t, rollbackStartup.Close())
	require.NoError(t, checkJSONStartupFence(ctx, paths.databaseFile, state.Options{Timeout: 50 * time.Millisecond}))
}

func TestRollbackWithoutExistingDatabaseBootsExistingJSON(t *testing.T) {
	ctx := context.Background()
	paths := writeStartupLegacyState(t, "never-migrated-node")
	require.NoFileExists(t, paths.databaseFile)

	var events []string
	deps, _, _, _ := startupTestDependencies(t, &events)
	deps.restoreJSON = func(context.Context, store.KeyValueStore, store.KeyValueStore) error {
		events = append(events, "json-restore")
		return nil
	}
	startup, err := newBoltPersistentStateStartup(
		ctx,
		boltPersistentStateConfig{
			paths:               paths,
			mode:                boltStartupRollback,
			manageEndpointState: true,
			options:             state.Options{Timeout: 50 * time.Millisecond},
		},
		func(context.Context) error { return nil },
		deps,
	)
	require.NoError(t, err)
	require.NoError(t, startup.Start(ctx))
	require.NoError(t, startup.Close())
	require.NoFileExists(t, paths.databaseFile)
	assert.Contains(t, events, "json-restore")

	// Also verify fresh Bolt node with no JSON files boots cleanly!
	freshDir := t.TempDir()
	freshPaths := persistentStatePaths{
		stateDirectory:    freshDir,
		stateFile:         filepath.Join(freshDir, "azure-cns.json"),
		databaseFile:      filepath.Join(freshDir, "azure-cns.db"),
		stateLockFile:     filepath.Join(freshDir, "azure-cns.lock"),
		endpointDirectory: freshDir,
		endpointFile:      filepath.Join(freshDir, "azure-endpoints.json"),
		endpointLockFile:  filepath.Join(freshDir, startupEndpointLockFile),
	}
	deps, _, _, _ = startupTestDependencies(t, &events)
	freshStartup, err := newBoltPersistentStateStartup(
		ctx,
		boltPersistentStateConfig{
			paths:               freshPaths,
			mode:                boltStartupNormal,
			manageEndpointState: true,
			bootPolicy:          state.BootPolicy{ClearEndpoints: true, ResetReadiness: true},
			options:             state.Options{Timeout: 50 * time.Millisecond},
		},
		func(context.Context) error { return nil },
		deps,
	)
	require.NoError(t, err)
	require.NoError(t, freshStartup.Start(ctx))
	require.NoError(t, freshStartup.Close())
}

func mustReadFile(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	require.NoError(t, err)
	return data
}
