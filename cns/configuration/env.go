package configuration

import (
	"fmt"
	"os"
	"strconv"
	"strings"

	"github.com/pkg/errors"
)

const (
	// EnvNodeName is the NODENAME env var string key.
	EnvNodeName = "NODENAME"
	// EnvNodeIP is the IP of the node running this CNS binary
	EnvNodeIP = "NODE_IP"
	// LabelNodeSwiftV2 is the Node label for Swift V2
	LabelNodeSwiftV2 = "kubernetes.azure.com/podnetwork-multi-tenancy-enabled"
	// LabelPodSwiftV2 is the Pod label for Swift V2
	LabelPodSwiftV2                = "kubernetes.azure.com/pod-network"
	LabelPodNetworkInstanceSwiftV2 = "kubernetes.azure.com/pod-network-instance"
	// LabelPodDefaultDeny, when set to "true" (or "True") on a Pod, causes CNS
	// (Windows) to attach the same default-deny ACL endpoint policies to the pod's
	// InfraNIC that SwiftV2's PNI.DefaultDenyACL path would attach, even for
	// non-SwiftV2 pods.
	LabelPodDefaultDeny = "kubernetes.azure.com/enable-default-deny"
	EnvPodCIDRs         = "POD_CIDRs"
	EnvServiceCIDRs     = "SERVICE_CIDRs"
	EnvInfraVNETCIDRs   = "INFRA_VNET_CIDRs"
	// EnvIPAMUnixSocket overrides the file setting for a specific CNS pod.
	EnvIPAMUnixSocket = "CNS_IPAM_UNIX_SOCKET_ENABLED"
	// EnvEnableBoltStateStore overrides EnableBoltStateStore for one CNS pod during online rollout.
	EnvEnableBoltStateStore = "CNS_ENABLE_BOLT_STATE_STORE"
	// EnvStateStoreBackend overrides StateStoreBackend for one CNS pod during online rollout.
	EnvStateStoreBackend = "CNS_STATE_STORE_BACKEND"
	// EnvStateStoreMode overrides StateStoreMode for one CNS pod during online rollout.
	EnvStateStoreMode = "CNS_STATE_STORE_MODE"
	// EnvPersistentStateDebug overrides EnablePersistentStateDebug for one CNS pod.
	EnvPersistentStateDebug = "CNS_PERSISTENT_STATE_DEBUG_ENABLED"
)

// ApplyStateStoreEnvOverrides applies pod-scoped environment overrides for persistent state rollout.
func ApplyStateStoreEnvOverrides(config *CNSConfig) error {
	if config == nil {
		return nil
	}
	if value, ok := os.LookupEnv(EnvEnableBoltStateStore); ok {
		enabled, err := strconv.ParseBool(strings.TrimSpace(value))
		if err != nil {
			return fmt.Errorf("%w: invalid %s %q: %w", ErrInvalidStateStoreConfig, EnvEnableBoltStateStore, value, err)
		}
		config.EnableBoltStateStore = enabled
	}
	if value, ok := os.LookupEnv(EnvStateStoreBackend); ok {
		trimmed := strings.TrimSpace(value)
		if trimmed == "" {
			return fmt.Errorf("%w: %s is empty", ErrInvalidStateStoreConfig, EnvStateStoreBackend)
		}
		config.StateStoreBackend = StateStoreBackend(trimmed)
	}
	if value, ok := os.LookupEnv(EnvStateStoreMode); ok {
		trimmed := strings.TrimSpace(value)
		if trimmed == "" {
			return fmt.Errorf("%w: %s is empty", ErrInvalidStateStoreConfig, EnvStateStoreMode)
		}
		config.StateStoreMode = StateStoreMode(trimmed)
	}
	if value, ok := os.LookupEnv(EnvPersistentStateDebug); ok {
		enabled, err := strconv.ParseBool(strings.TrimSpace(value))
		if err != nil {
			return fmt.Errorf("%w: invalid %s %q: %w", ErrInvalidStateStoreConfig, EnvPersistentStateDebug, value, err)
		}
		config.EnablePersistentStateDebug = enabled
	}
	return nil
}

// IPAMUnixSocketEnabled returns the pod override, or the file setting when the override is absent.
func IPAMUnixSocketEnabled(configured bool) (bool, error) {
	value, ok := os.LookupEnv(EnvIPAMUnixSocket)
	if !ok {
		return configured, nil
	}
	enabled, err := strconv.ParseBool(value)
	if err != nil {
		return false, errors.Wrapf(err, "invalid %s", EnvIPAMUnixSocket)
	}
	return enabled, nil
}

// ErrNodeNameUnset indicates the the $EnvNodeName variable is unset in the environment.
var ErrNodeNameUnset = errors.Errorf("must declare %s environment variable", EnvNodeName)

// ErrPodCIDRsUnset indicates the the $EnvPodCIDRs variable is unset in the environment.
var ErrPodCIDRsUnset = errors.Errorf("must declare %s environment variable", EnvPodCIDRs)

// ErrServiceCIDRsUnset indicates the the $EnvServiceCIDRs variable is unset in the environment.
var ErrServiceCIDRsUnset = errors.Errorf("must declare %s environment variable", EnvServiceCIDRs)

// ErrInfraVNETCIDRsUnset indicates the the $EnvInfraVNETCIDRs variable is unset in the environment.
var ErrInfraVNETCIDRsUnset = errors.Errorf("must declare %s environment variable", EnvInfraVNETCIDRs)

// NodeName checks the environment variables for the NODENAME and returns it or an error if unset.
func NodeName() (string, error) {
	nodeName := os.Getenv(EnvNodeName)
	if nodeName == "" {
		return "", ErrNodeNameUnset
	}
	return nodeName, nil
}

// NodeIP returns the value of the NODE_IP environment variable, or empty string if unset.
func NodeIP() string {
	return os.Getenv(EnvNodeIP)
}

func PodCIDRs() (string, error) {
	podCIDRs := os.Getenv(EnvPodCIDRs)
	if podCIDRs == "" {
		return "", ErrPodCIDRsUnset
	}
	return podCIDRs, nil
}

func ServiceCIDRs() (string, error) {
	serviceCIDRs := os.Getenv(EnvServiceCIDRs)
	if serviceCIDRs == "" {
		return "", ErrServiceCIDRsUnset
	}
	return serviceCIDRs, nil
}

func InfraVNETCIDRs() (string, error) {
	infraVNETCIDRs := os.Getenv(EnvInfraVNETCIDRs)
	if infraVNETCIDRs == "" {
		return "", ErrInfraVNETCIDRsUnset
	}
	return infraVNETCIDRs, nil
}
