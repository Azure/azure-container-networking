package validate

import (
	"bytes"
	"encoding/json"
	"net"
	"strings"

	"github.com/Azure/azure-container-networking/cns"
	"github.com/pkg/errors"
)

const (
	// StateBackendJSON selects legacy JSON endpoint-state validation.
	StateBackendJSON StateBackend = "json"
	// StateBackendBolt selects CNS Bolt persistent-state snapshot validation.
	StateBackendBolt StateBackend = "bolt"

	boltAuthority = "bolt"
)

var (
	cnsPersistentSnapshotLinuxCmd = []string{
		"curl",
		"-sf",
		"http://127.0.0.1:10090/debug/persistent-state/snapshot",
	}
	cnsPersistentSnapshotWindowsCmd = []string{
		"powershell",
		"-NoProfile",
		"-Command",
		"(Invoke-WebRequest -Uri http://127.0.0.1:10090/debug/persistent-state/snapshot " +
			"-UseBasicParsing -ErrorAction Stop).Content",
	}
)

type persistentSnapshotWire struct {
	Metadata    persistentMetadataWire              `json:"Metadata"`
	Endpoints   map[string]persistentEndpointWire   `json:"Endpoints"`
	Assignments map[string]persistentAssignmentWire `json:"Assignments"`
	IPOwners    map[string]string                   `json:"IPOwners"`
}

type persistentAssignmentWire struct {
	Pod   persistentPodWire `json:"pod"`
	IPIDs []string          `json:"ipIDs"`
}

type persistentPodWire struct {
	PodKey           string `json:"podKey"`
	InfraContainerID string `json:"infraContainerID"`
	PodName          string `json:"podName"`
	PodNamespace     string `json:"podNamespace"`
}

type persistentMetadataWire struct {
	SchemaVersion uint32 `json:"schemaVersion"`
	Authority     string `json:"authority"`
	BootID        string `json:"bootID"`
}

type persistentEndpointWire struct {
	PodName       string                           `json:"podName"`
	PodNamespace  string                           `json:"podNamespace"`
	IfnameToIPMap map[string]*persistentIPInfoWire `json:"ifnameToIPMap"`
}

type persistentIPInfoWire struct {
	IPv4    []net.IPNet `json:"ipv4"`
	IPv6    []net.IPNet `json:"ipv6"`
	NICType cns.NICType `json:"nicType"`
}

// ConfigureStateBackend switches CNS-managed endpoint checks to query the active state backend.
func (v *Validator) ConfigureStateBackend(backend StateBackend) error {
	configured, err := configureChecksForBackend(v.checks, v.os, backend)
	if err != nil {
		return err
	}
	v.checks = configured
	return nil
}

func configureChecksForBackend(checks []check, osName string, backend StateBackend) ([]check, error) {
	normalized := StateBackend(strings.ToLower(strings.TrimSpace(string(backend))))
	if normalized == "" {
		normalized = StateBackendJSON
	}
	switch normalized {
	case StateBackendJSON:
		return append([]check(nil), checks...), nil
	case StateBackendBolt:
	default:
		return nil, errors.Errorf("unsupported validation state backend %q", backend)
	}

	configured := make([]check, len(checks))
	copy(configured, checks)
	for i := range configured {
		switch configured[i].name {
		case "cns":
			configured[i] = persistentSnapshotCheck(configured[i], osName, cnsPersistentSnapshotIPs)
		case "cns dualstack":
			configured[i] = persistentSnapshotCheck(configured[i], osName, cnsPersistentSnapshotDualStackIPs)
		}
	}
	return configured, nil
}

func persistentSnapshotCheck(base check, osName string, parser stateFileIpsFunc) check {
	updated := base
	updated.stateFileIPs = parser
	if osName == windowsOS {
		updated.podLabelSelector = cnsWinLabelSelector
		updated.containerName = ""
		updated.cmd = append([]string(nil), cnsPersistentSnapshotWindowsCmd...)
		return updated
	}
	updated.podLabelSelector = validatorPod
	updated.containerName = "debug"
	updated.cmd = append([]string(nil), cnsPersistentSnapshotLinuxCmd...)
	return updated
}

func decodePersistentSnapshot(raw []byte) (persistentSnapshotWire, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return persistentSnapshotWire{}, errors.New("persistent state snapshot is empty")
	}
	var snapshot persistentSnapshotWire
	if err := json.Unmarshal(trimmed, &snapshot); err != nil {
		return persistentSnapshotWire{}, errors.Wrap(err, "failed to unmarshal persistent state snapshot")
	}
	if snapshot.Metadata.Authority != boltAuthority {
		return persistentSnapshotWire{}, errors.Errorf(
			"unexpected persistent state authority %q, expected %q",
			snapshot.Metadata.Authority,
			boltAuthority,
		)
	}
	if snapshot.Metadata.SchemaVersion == 0 {
		return persistentSnapshotWire{}, errors.New("persistent state schema mismatch: version is zero")
	}
	if strings.TrimSpace(snapshot.Metadata.BootID) == "" {
		return persistentSnapshotWire{}, errors.New("persistent state boot ID is malformed")
	}
	if err := validateSnapshotOwnershipAgreement(snapshot); err != nil {
		return persistentSnapshotWire{}, err
	}
	return snapshot, nil
}

func validateSnapshotOwnershipAgreement(snapshot persistentSnapshotWire) error {
	if snapshot.Assignments == nil && snapshot.IPOwners == nil {
		return nil
	}
	assignedIPs := 0
	for key, assignment := range snapshot.Assignments {
		endpoint, ok := snapshot.Endpoints[assignment.Pod.InfraContainerID]
		if !ok {
			return errors.Errorf("corrupt persistent state: assignment %q references missing endpoint %q", key, assignment.Pod.InfraContainerID)
		}
		if endpoint.PodName != assignment.Pod.PodName || endpoint.PodNamespace != assignment.Pod.PodNamespace {
			return errors.Errorf("corrupt persistent state: assignment %q pod identity does not match endpoint", key)
		}
		for _, ipID := range assignment.IPIDs {
			if snapshot.IPOwners[ipID] != key {
				return errors.Errorf("corrupt persistent state: IP %q owner %q does not match assignment %q", ipID, snapshot.IPOwners[ipID], key)
			}
			assignedIPs++
		}
	}
	if len(snapshot.IPOwners) != assignedIPs {
		return errors.Errorf("corrupt persistent state: IP owner count %d does not match assigned IPs %d", len(snapshot.IPOwners), assignedIPs)
	}
	return nil
}

func cnsPersistentSnapshotIPs(raw []byte) (map[string]string, error) {
	snapshot, err := decodePersistentSnapshot(raw)
	if err != nil {
		return nil, err
	}
	podIPs := make(map[string]string)
	for _, endpoint := range snapshot.Endpoints {
		for _, info := range endpoint.IfnameToIPMap {
			if info == nil || !info.NICType.IsInfraOrLegacy() {
				continue
			}
			for _, prefix := range info.IPv4 {
				podIPs[prefix.IP.String()] = endpoint.PodName
			}
			for _, prefix := range info.IPv6 {
				podIPs[prefix.IP.String()] = endpoint.PodName
			}
		}
	}
	return podIPs, nil
}

func cnsPersistentSnapshotDualStackIPs(raw []byte) (map[string]string, error) {
	snapshot, err := decodePersistentSnapshot(raw)
	if err != nil {
		return nil, err
	}
	podIPs := make(map[string]string)
	for _, endpoint := range snapshot.Endpoints {
		for ifName, info := range endpoint.IfnameToIPMap {
			if ifName != "eth0" || info == nil || !info.NICType.IsInfraOrLegacy() {
				continue
			}
			if len(info.IPv4) == 0 || len(info.IPv6) == 0 {
				return nil, errors.Errorf("malformed dualstack persistent endpoint for pod %q", endpoint.PodName)
			}
			podIPs[info.IPv4[0].IP.String()] = endpoint.PodName
			podIPs[info.IPv6[0].IP.String()] = endpoint.PodName
		}
	}
	return podIPs, nil
}
