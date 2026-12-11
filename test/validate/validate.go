package validate

import (
	"context"
	"encoding/json"
	"log"
	"net/netip"
	"sort"
	"time"

	acnk8s "github.com/Azure/azure-container-networking/test/internal/kubernetes"
	"github.com/pkg/errors"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
)

var privilegedDaemonSetPathMap = map[string]string{
	windowsOS: "../manifests/load/privileged-daemonset-windows.yaml",
	linuxOS:   "../manifests/load/privileged-daemonset.yaml",
}

var nodeSelectorMap = map[string]string{
	windowsOS: "kubernetes.io/os=windows",
	linuxOS:   "kubernetes.io/os=linux",
}

// IPv4 overlay Linux and windows nodes must have this label
var v4OverlayNodeLabels = map[string]string{
	"kubernetes.azure.com/podnetwork-type": "overlay",
}

// dualstack overlay Linux and windows nodes must have these labels
var dualstackOverlayNodeLabels = map[string]string{
	"kubernetes.azure.com/podnetwork-type":   "overlay",
	"kubernetes.azure.com/podv6network-type": "overlay",
}

const (
	windowsOS                = "windows"
	linuxOS                  = "linux"
	privilegedLabelSelector  = "app=privileged-daemonset"
	privilegedNamespace      = "kube-system"
	IPv4ExpectedIPCount      = 1
	DualstackExpectedIPCount = 2
	stateValidationAttempts  = 3
	stateValidationInterval  = 2 * time.Second
)

type Validator struct {
	clientset         *kubernetes.Clientset
	config            *rest.Config
	checks            []check
	namespace         string
	cni               string
	restartCase       bool
	os                string
	poolLabelSelector string
	summaries         []ValidationCheckSummary
}

type check struct {
	name             string
	stateFileIPs     func([]byte) (map[string]string, error)
	podLabelSelector string
	podNamespace     string
	containerName    string
	cmd              []string
}

func CreateValidator(ctx context.Context, clientset *kubernetes.Clientset, config *rest.Config, namespace, cni string, restartCase bool, os, poolLabelSelector string) (*Validator, error) {
	// deploy privileged pod
	privilegedDaemonSet := acnk8s.MustParseDaemonSet(privilegedDaemonSetPathMap[os])
	daemonsetClient := clientset.AppsV1().DaemonSets(privilegedNamespace)
	acnk8s.MustCreateDaemonset(ctx, daemonsetClient, privilegedDaemonSet)

	// Ensures that pods have been replaced if test is re-run after failure
	if err := acnk8s.WaitForPodDaemonset(ctx, clientset, privilegedNamespace, privilegedDaemonSet.Name, privilegedLabelSelector); err != nil {
		return nil, errors.Wrap(err, "unable to wait for daemonset")
	}

	var checks []check
	switch os {
	case windowsOS:
		checks = windowsChecksMap[cni]
		if !restartCase {
			err := acnk8s.RestartKubeProxyService(ctx, clientset, privilegedNamespace, privilegedLabelSelector, config)
			if err != nil {
				return nil, errors.Wrapf(err, "failed to restart kubeproxy")
			}
		}
	case linuxOS:
		checks = linuxChecksMap[cni]
	default:
		return nil, errors.Errorf("unsupported os: %s", os)
	}

	return &Validator{
		clientset:         clientset,
		config:            config,
		namespace:         namespace,
		cni:               cni,
		restartCase:       restartCase,
		checks:            checks,
		os:                os,
		poolLabelSelector: poolLabelSelector,
	}, nil
}

func canSkipEmptyRestartState(os string, restartCase bool) bool {
	return restartCase && os != windowsOS
}

// nodeSelector returns the label selector used to pick candidate nodes. It
// always constrains by OS; when a pool label selector is configured (via
// POOL_LABEL_SELECTOR) it is ANDed in so validation targets a single pool.
// An empty poolLabelSelector reproduces the previous OS-only behavior.
func (v *Validator) nodeSelector() string {
	selector := nodeSelectorMap[v.os]
	if v.poolLabelSelector != "" {
		selector += "," + v.poolLabelSelector
	}
	return selector
}

func (v *Validator) Validate(ctx context.Context) error {
	log.Printf("Validating State File")
	err := v.ValidateStateFile(ctx)
	if err != nil {
		return errors.Wrapf(err, "failed to validate state file")
	}

	if v.os == linuxOS {
		// We are restarting the systmemd network and checking that the connectivity works after the restart. For more details: https://github.com/cilium/cilium/issues/18706
		log.Printf("Validating the restart network scenario")
		err = v.validateRestartNetwork(ctx)
		if err != nil {
			return errors.Wrapf(err, "failed to validate restart network scenario")
		}
	}
	return nil
}

func (v *Validator) ValidateStateFile(ctx context.Context) error {
	v.summaries = []ValidationCheckSummary{}
	for _, check := range v.checks {
		err := v.validateIPs(ctx, check.stateFileIPs, check.cmd, check.name, check.podNamespace, check.podLabelSelector, check.containerName)
		if err != nil {
			return err
		}
	}
	return nil
}

func (v *Validator) validateIPs(ctx context.Context, stateFileIps stateFileIpsFunc, cmd []string, checkType, namespace, labelSelector, containerName string) error {
	log.Printf("Validating %s state file for %s on %s", checkType, v.cni, v.os)
	nodes, err := acnk8s.GetNodeListByLabelSelector(ctx, v.clientset, v.nodeSelector())
	if err != nil {
		return errors.Wrapf(err, "failed to get node list")
	}

	for index := range nodes.Items {
		node := nodes.Items[index]
		var comparisonErr error
		observedState := map[string]string{}
		var livePodIPs []string
		_, converged, validationErr := runValidationAttempts(ctx, stateValidationAttempts, stateValidationInterval, func() (bool, error) {
			pod, err := acnk8s.GetPodsByNode(ctx, v.clientset, namespace, labelSelector, node.Name)
			if err != nil {
				return false, errors.Wrap(err, "failed to get privileged pod")
			}
			if len(pod.Items) == 0 {
				return false, errors.Errorf("there are no privileged pods on node - %v", node.Name)
			}
			podName := pod.Items[0].Name
			log.Printf("Executing command %s on pod %s, container %s", cmd, podName, containerName)
			result, _, err := acnk8s.ExecCmdOnPod(ctx, v.clientset, namespace, podName, containerName, cmd, v.config, true)
			if err != nil {
				return false, errors.Wrapf(err, "failed to exec into privileged pod - %s", podName)
			}
			filePodIps, err := stateFileIps(result)
			if err != nil {
				return false, errors.Wrapf(err, "failed to get pod ips from state file on node %v", node.Name)
			}
			if len(filePodIps) == 0 && canSkipEmptyRestartState(v.os, v.restartCase) {
				log.Printf("No pods found on node %s", node.Name)
				observedState = map[string]string{}
				livePodIPs = nil
				return true, nil
			}

			podIps := getPodIPsWithoutNodeIP(ctx, v.clientset, node)
			if hasL7PolicyEnabled(ctx, v.clientset, node.Name) {
				podIps = append(podIps, getCiliumInternalEndpointIPs(ctx, v.clientset, v.config, node.Name)...)
			}
			if err := validateLivePodsHaveState(len(filePodIps), len(podIps)); err != nil {
				comparisonErr = errors.Wrapf(err, "invalid state on node %s", node.Name)
				return retryValidationAttempt()
			}

			state := make(map[string]string, len(filePodIps))
			for ip, owner := range filePodIps {
				state[ip] = owner
			}
			comparisonErr = compareIPs(filePodIps, podIps)
			if comparisonErr != nil {
				return retryValidationAttempt()
			}
			observedState = state
			livePodIPs = podIps
			return true, nil
		})
		if validationErr != nil {
			return validationErr
		}
		if !converged {
			return errors.Wrapf(comparisonErr, "State file validation failed for %s on node %s", checkType, node.Name)
		}
		summary, err := buildValidationCheckSummary(checkType, node.Name, observedState, livePodIPs)
		if err != nil {
			return errors.Wrapf(err, "failed to summarize %s state on node %s", checkType, node.Name)
		}
		v.summaries = append(v.summaries, summary)
	}
	log.Printf("State file validation for %s passed", checkType)
	return nil
}

func validateLivePodsHaveState(stateIPCount, livePodIPCount int) error {
	if stateIPCount == 0 && livePodIPCount > 0 {
		return errors.Errorf("state is empty with %d live pod IPs", livePodIPCount)
	}
	return nil
}

func retryValidationAttempt() (bool, error) {
	return false, nil
}

func runValidationAttempts(
	ctx context.Context,
	maxAttempts int,
	interval time.Duration,
	validate func() (bool, error),
) (attempts int, converged bool, validationErr error) {
	if maxAttempts < 1 {
		return 0, false, errors.New("validation attempts must be positive")
	}

	var lastErr error
	for attempts = 1; ; attempts++ {
		converged, validationErr = validate()
		if converged {
			if validationErr != nil {
				return attempts, false, validationErr
			}
			return attempts, true, nil
		}
		lastErr = validationErr
		if attempts >= maxAttempts {
			return attempts, false, lastErr
		}
		if err := ctx.Err(); err != nil {
			return attempts, false, errors.Wrap(err, "waiting to retry state validation")
		}
		if interval <= 0 {
			continue
		}

		timer := time.NewTimer(interval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return attempts, false, errors.Wrap(ctx.Err(), "waiting to retry state validation")
		case <-timer.C:
		}
	}
}

// Summary returns the exact state identities observed by the latest validation.
func (v *Validator) Summary(backend StateBackend) ValidationSummary {
	checks := make([]ValidationCheckSummary, len(v.summaries))
	copy(checks, v.summaries)
	return ValidationSummary{
		StateBackend: backend,
		Checks:       checks,
	}
}

func buildValidationCheckSummary(
	checkName string,
	nodeName string,
	state map[string]string,
	actualIPs []string,
) (ValidationCheckSummary, error) {
	expected := make([]PodIPIdentity, 0, len(state))
	actual := make([]PodIPIdentity, 0, len(actualIPs))
	owners := make(map[string]struct{}, len(state))
	ownerByIP := make(map[netip.Addr]string, len(state))

	for rawIP, owner := range state {
		ip, err := netip.ParseAddr(rawIP)
		if err != nil {
			return ValidationCheckSummary{}, errors.Wrapf(err, "invalid state IP %q", rawIP)
		}
		ip = ip.Unmap()
		if _, exists := ownerByIP[ip]; exists {
			return ValidationCheckSummary{}, errors.Errorf("duplicate state IP %q", ip)
		}
		ownerByIP[ip] = owner
		expected = append(expected, PodIPIdentity{PodID: owner, IP: ip})
		owners[owner] = struct{}{}
	}
	for _, rawIP := range actualIPs {
		ip, err := netip.ParseAddr(rawIP)
		if err != nil {
			return ValidationCheckSummary{}, errors.Wrapf(err, "invalid live pod IP %q", rawIP)
		}
		ip = ip.Unmap()
		owner, ok := ownerByIP[ip]
		if !ok {
			return ValidationCheckSummary{}, errors.Errorf("live pod IP %q has no validated state owner", rawIP)
		}
		actual = append(actual, PodIPIdentity{PodID: owner, IP: ip})
	}
	sort.Slice(expected, func(i, j int) bool {
		if expected[i].PodID == expected[j].PodID {
			return expected[i].IP.Less(expected[j].IP)
		}
		return expected[i].PodID < expected[j].PodID
	})
	sort.Slice(actual, func(i, j int) bool {
		if actual[i].PodID == actual[j].PodID {
			return actual[i].IP.Less(actual[j].IP)
		}
		return actual[i].PodID < actual[j].PodID
	})

	return ValidationCheckSummary{
		CheckName:    checkName,
		NodeName:     nodeName,
		LivePodCount: len(owners),
		Expected:     expected,
		Actual:       actual,
	}, nil
}

func validateNodeProperties(nodes *corev1.NodeList, labels map[string]string, expectedIPCount int) error {
	log.Print("Validating Node properties")

	for index := range nodes.Items {
		nodeName := nodes.Items[index].ObjectMeta.Name
		// check nodes status;
		// nodes status should be ready after cluster is created
		nodeConditions := nodes.Items[index].Status.Conditions
		if nodeConditions[len(nodeConditions)-1].Type != corev1.NodeReady {
			return errors.Errorf("node %s status is not ready", nodeName)
		}

		// get node labels
		nodeLabels := nodes.Items[index].ObjectMeta.GetLabels()
		for key := range nodeLabels {
			if label, ok := labels[key]; ok {
				log.Printf("label %s is correctly shown on the node %+v", key, nodeName)
				if label != overlayClusterLabelName {
					return errors.Errorf("node %s overlay label name is wrong; expected label:%s but actual label:%s", nodeName, overlayClusterLabelName, label)
				}
			}
		}

		// check if node has correct number of internal IPs
		internalIPCount := 0
		for _, address := range nodes.Items[index].Status.Addresses {
			if address.Type == "InternalIP" {
				internalIPCount++
			}
		}
		if internalIPCount != expectedIPCount {
			return errors.Errorf("number of node internal IPs: %d does not match expected number of IPs %d", internalIPCount, expectedIPCount)
		}
	}
	return nil
}

func (v *Validator) ValidateV4OverlayControlPlane(ctx context.Context) error {
	nodes, err := acnk8s.GetNodeListByLabelSelector(ctx, v.clientset, v.nodeSelector())
	if err != nil {
		return errors.Wrap(err, "failed to get node list")
	}

	if err := validateNodeProperties(nodes, v4OverlayNodeLabels, IPv4ExpectedIPCount); err != nil {
		return errors.Wrap(err, "failed to validate IPv4 overlay node properties")
	}

	if v.os == windowsOS {
		if err := validateHNSNetworkState(ctx, nodes, v.clientset, v.config); err != nil {
			return errors.Wrap(err, "failed to validate IPv4 overlay HNS network state")
		}
	}

	return nil
}

func (v *Validator) ValidateDualStackControlPlane(ctx context.Context) error {
	nodes, err := acnk8s.GetNodeListByLabelSelector(ctx, v.clientset, v.nodeSelector())
	if err != nil {
		return errors.Wrap(err, "failed to get node list")
	}

	if err := validateNodeProperties(nodes, dualstackOverlayNodeLabels, DualstackExpectedIPCount); err != nil {
		return errors.Wrap(err, "failed to validate dualstack overlay node properties")
	}

	if v.os == windowsOS {
		if err := validateHNSNetworkState(ctx, nodes, v.clientset, v.config); err != nil {
			return errors.Wrap(err, "failed to validate dualstack overlay HNS network state")
		}
	}

	return nil
}

func (v *Validator) Cleanup(ctx context.Context) {
	// deploy privileged pod
	privilegedDaemonSet := acnk8s.MustParseDaemonSet(privilegedDaemonSetPathMap[v.os])
	daemonsetClient := v.clientset.AppsV1().DaemonSets(privilegedNamespace)
	acnk8s.MustDeleteDaemonset(ctx, daemonsetClient, privilegedDaemonSet)
}

func cnsCacheStateFileIps(result []byte) (map[string]string, error) {
	var cnsLocalCache CNSLocalCache

	err := json.Unmarshal(result, &cnsLocalCache)
	if err != nil {
		return nil, errors.Wrapf(err, "failed to unmarshal cns local cache")
	}

	cnsPodIps := make(map[string]string)
	for index := range cnsLocalCache.IPConfigurationStatus {
		cnsPodIps[cnsLocalCache.IPConfigurationStatus[index].IPAddress] = cnsLocalCache.IPConfigurationStatus[index].PodInfo.Name()
	}
	return cnsPodIps, nil
}

func cnsManagedStateFileIps(result []byte) (map[string]string, error) {
	var cnsResult CnsManagedState
	err := json.Unmarshal(result, &cnsResult)
	if err != nil {
		return nil, errors.Wrapf(err, "failed to unmarshal cns endpoint list")
	}

	cnsPodIps := make(map[string]string)
	for _, v := range cnsResult.Endpoints {
		for ifName, ip := range v.IfnameToIPMap {
			if ifName == "eth0" {
				cnsPodIps[ip.IPv4[0].IP.String()] = v.PodName
			}
		}
	}
	return cnsPodIps, nil
}
