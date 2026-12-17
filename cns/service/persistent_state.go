// Copyright 2026 Microsoft. All rights reserved.
// MIT License

package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync"
	"time"

	"github.com/Azure/azure-container-networking/cns/state"
	"github.com/Azure/azure-container-networking/platform"
	"github.com/Azure/azure-container-networking/processlock"
	"github.com/Azure/azure-container-networking/store"
)

var (
	errNilPersistentStateRestoreCallback = errors.New("persistent state restore callback is nil")
	errNilPersistentStateCloseCallback   = errors.New("persistent state close callback is nil")
	errBoltAuthorityActive               = errors.New("Bolt database remains authoritative; use rollback-to-json mode before booting JSON backend")
)

const persistentStateLockExtension = store.LockExtension

type persistentStatePaths struct {
	stateDirectory    string
	stateFile         string
	databaseFile      string
	stateLockFile     string
	endpointDirectory string
	endpointFile      string
	endpointLockFile  string
}

type persistentStateDependencies struct {
	createDirectory func(string) error
	newFileLock     func(string) (processlock.Interface, error)
	openStore       func(string, processlock.Interface) (store.KeyValueStore, error)
}

type persistentStateAttachment struct {
	restore func(context.Context) error
	close   func() error
}

type persistentStateStartup struct {
	stateStore         store.KeyValueStore
	endpointStateStore store.KeyValueStore
	start              func(context.Context) error
	attachments        []persistentStateAttachment
	locks              []processlock.Interface
	status             func(context.Context) (state.Status, error)
	snapshot           func(context.Context) (state.Snapshot, error)
	restoreOnce        sync.Once
	restoreErr         error
	closeOnce          sync.Once
	closeErr           error
}

func newPersistentStateStartup(
	paths persistentStatePaths,
	manageEndpointState bool,
	start func(context.Context) error,
	deps persistentStateDependencies,
) (*persistentStateStartup, error) {
	startup := &persistentStateStartup{start: start}

	if err := deps.createDirectory(paths.stateDirectory); err != nil {
		return nil, fmt.Errorf("creating state store directory: %w", err)
	}

	stateLock, err := deps.newFileLock(paths.stateLockFile)
	if err != nil {
		return nil, fmt.Errorf("creating state store lock: %w", err)
	}
	startup.locks = append(startup.locks, stateLock)

	startup.stateStore, err = deps.openStore(paths.stateFile, stateLock)
	if err != nil {
		return nil, startup.closeAfterError(fmt.Errorf("opening state store: %w", err))
	}

	if !manageEndpointState {
		return startup, nil
	}

	endpointLock, err := deps.newFileLock(paths.endpointLockFile)
	if err != nil {
		return nil, startup.closeAfterError(fmt.Errorf("creating endpoint state store lock: %w", err))
	}
	startup.locks = append(startup.locks, endpointLock)

	if err = deps.createDirectory(paths.endpointDirectory); err != nil {
		return nil, startup.closeAfterError(fmt.Errorf("creating endpoint state store directory: %w", err))
	}

	startup.endpointStateStore, err = deps.openStore(paths.endpointFile, endpointLock)
	if err != nil {
		return nil, startup.closeAfterError(fmt.Errorf("opening endpoint state store: %w", err))
	}

	return startup, nil
}

func newJSONPersistentStateStartup(
	paths persistentStatePaths,
	manageEndpointState bool,
	start func(context.Context) error,
) (*persistentStateStartup, error) {
	return newPersistentStateStartup(paths, manageEndpointState, start, persistentStateDependencies{
		createDirectory: platform.CreateDirectory,
		newFileLock:     processlock.NewFileLock,
		openStore: func(path string, lock processlock.Interface) (store.KeyValueStore, error) {
			return store.NewJsonFileStore(path, lock, nil)
		},
	})
}

func (s *persistentStateStartup) Restore(ctx context.Context) error {
	s.restoreOnce.Do(func() {
		for _, attachment := range s.attachments {
			if err := attachment.restore(ctx); err != nil {
				s.restoreErr = errors.Join(err, s.Close())
				return
			}
		}
	})
	return s.restoreErr
}

func (s *persistentStateStartup) Start(ctx context.Context) error {
	if err := s.Restore(ctx); err != nil {
		return err
	}
	if err := s.start(ctx); err != nil {
		return errors.Join(err, s.Close())
	}
	return nil
}

func (s *persistentStateStartup) attach(
	restore func(context.Context) error,
	closeFn func() error,
) error {
	switch {
	case restore == nil:
		return errNilPersistentStateRestoreCallback
	case closeFn == nil:
		return errNilPersistentStateCloseCallback
	}
	s.attachments = append(s.attachments, persistentStateAttachment{
		restore: restore,
		close:   closeFn,
	})
	return nil
}

func (s *persistentStateStartup) Close() error {
	s.closeOnce.Do(func() {
		var closeErrs []error
		for i := len(s.attachments) - 1; i >= 0; i-- {
			if err := s.attachments[i].close(); err != nil {
				closeErrs = append(closeErrs, err)
			}
		}
		for i := len(s.locks) - 1; i >= 0; i-- {
			if err := s.locks[i].Unlock(); err != nil && !errors.Is(err, processlock.ErrInvalidFile) {
				closeErrs = append(closeErrs, err)
			}
		}
		s.closeErr = errors.Join(closeErrs...)
	})
	return s.closeErr
}

func (s *persistentStateStartup) closeAfterError(err error) error {
	return errors.Join(err, s.Close())
}

// checkJSONStartupFence refuses normal JSON startup when an authoritative Bolt
// database already exists on disk, preventing stripped overrides or reverted
// ConfigMaps from booting on frozen pre-migration JSON files.
func checkJSONStartupFence(
	ctx context.Context,
	databaseFile string,
	options state.Options,
) error {
	if databaseFile == "" {
		return nil
	}
	if _, err := os.Stat(databaseFile); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("stat persistent state database: %w", err)
	}
	readOnlyOptions := options
	readOnlyOptions.ReadOnly = true
	db, err := state.OpenContext(ctx, databaseFile, readOnlyOptions)
	if err != nil {
		return fmt.Errorf("opening persistent state database for JSON startup fence: %w", err)
	}
	status, statusErr := db.Status(ctx)
	closeErr := db.Close()
	if statusErr != nil {
		return errors.Join(fmt.Errorf("checking persistent state authority: %w", statusErr), closeErr)
	}
	if closeErr != nil {
		return fmt.Errorf("closing persistent state database after fence check: %w", closeErr)
	}
	if status.InvariantStatus != state.InvariantHealthy {
		return fmt.Errorf("%w: %q", errPersistentInvariantFailed, status.FailedInvariant)
	}
	if status.Authority == state.AuthorityBolt && (status.LegacyImported || status.Generation > 0) {
		return errBoltAuthorityActive
	}
	return nil
}

// runShadowImportCheck runs a read-only legacy JSON import validation during
// normal JSON startup when no Bolt database exists yet and records bounded
// compatibility metrics without blocking JSON startup.
func runShadowImportCheck(
	ctx context.Context,
	paths persistentStatePaths,
	manageEndpointState bool,
	clearEndpointsOnBoot bool,
	metrics *state.Metrics,
) error {
	if paths.databaseFile != "" {
		if _, err := os.Stat(paths.databaseFile); err == nil {
			return nil
		}
	}
	bootID, err := platform.BootID()
	if err != nil || bootID == "" {
		bootID = "shadow-boot"
	}
	imported, err := state.DryRunImportLegacy(ctx, state.ImportOptions{
		CNSPath:               paths.stateFile,
		EndpointPath:          paths.endpointFile,
		ManageEndpointState:   manageEndpointState,
		AllowMissingCNS:       true,
		AllowMissingEndpoints: clearEndpointsOnBoot,
		BootID:                bootID,
		Now:                   time.Now(),
		DeleteIntentTTL:       startupDeleteIntentTTL,
	})
	switch {
	case err != nil:
		_ = metrics.ObserveShadowImport(state.ResultError)
		return fmt.Errorf("shadow legacy import check failed: %w", err)
	case !imported:
		_ = metrics.ObserveShadowImport(state.ResultNoop)
		return nil
	default:
		_ = metrics.ObserveShadowImport(state.ResultSuccess)
		return nil
	}
}
