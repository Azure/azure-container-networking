package multitenantoperator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"reflect"
	"strings"

	"github.com/Azure/azure-container-networking/cns"
	"github.com/Azure/azure-container-networking/cns/logger"
	"github.com/Azure/azure-container-networking/cns/restserver"
	"github.com/Azure/azure-container-networking/cns/types"
	ncapi "github.com/Azure/azure-container-networking/crd/multitenantnetworkcontainer/api/v1alpha1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
)

const (
	// NCStateInitialized indicates the NC has been initialized by DNC.
	NCStateInitialized = "Initialized"
	// NCStateSucceeded indicates the NC has been persisted by CNS.
	NCStateSucceeded = "Succeeded"
	// NCStateTerminated indicates the NC has been terminated by CNS.
	NCStateTerminated = "Terminated"
)

var errInvalidIPv6Configuration = errors.New("multitenantoperator: invalid ipv6 configuration")

type cnsRESTservice interface {
	DeleteNetworkContainerInternal(cns.DeleteNetworkContainerRequest) types.ResponseCode
	GetNetworkContainerInternal(cns.GetNetworkContainerRequest) (cns.GetNetworkContainerResponse, types.ResponseCode)
	CreateOrUpdateNetworkContainerInternal(*cns.CreateNetworkContainerRequest) types.ResponseCode
	UpdateNetworkContainerIPv6Configuration(string, cns.IPSubnet, string) error
}

// multiTenantCrdReconciler reconciles multi-tenant network containers.
type multiTenantCrdReconciler struct {
	KubeClient     client.Client
	NodeName       string
	CNSRestService cnsRESTservice
	EnableIPv6     bool
}

// Reconcile is called on multi-tenant CRD status changes.
func (r *multiTenantCrdReconciler) Reconcile(ctx context.Context, request reconcile.Request) (reconcile.Result, error) {
	logger.Printf("Reconcling MultiTenantNetworkContainer %v", request.NamespacedName.String())

	var nc ncapi.MultiTenantNetworkContainer
	if err := r.KubeClient.Get(ctx, request.NamespacedName, &nc); err != nil {
		if apierrors.IsNotFound(err) {
			logger.Printf("MultiTenantNetworkContainer %s not found, skip reconciling", request.NamespacedName.String())
			return ctrl.Result{}, nil
		}

		logger.Errorf("Failed to fetch network container %s: %v", request.NamespacedName.String(), err)
		return ctrl.Result{}, err
	}

	if !nc.ObjectMeta.DeletionTimestamp.IsZero() {
		// Do nothing if the NC has already in Terminated state.
		if nc.Status.State == NCStateTerminated {
			logger.Printf("MultiTenantNetworkContainer %s already terminated, skip reconciling", request.NamespacedName.String())
			return ctrl.Result{}, nil
		}

		// Remove the deleted network container from CNS.
		responseCode := r.CNSRestService.DeleteNetworkContainerInternal(cns.DeleteNetworkContainerRequest{
			NetworkContainerid: nc.Spec.UUID,
		})
		err := restserver.ResponseCodeToError(responseCode)
		if err != nil {
			logger.Errorf("Failed to delete NC %s (UUID: %s) from CNS: %v", request.NamespacedName.String(), nc.Spec.UUID, err)
			return ctrl.Result{}, err
		}

		// Update NC state to Terminated.
		nc.Status.State = NCStateTerminated
		if err := r.KubeClient.Status().Update(ctx, &nc); err != nil {
			logger.Errorf("Failed to update network container state for %s (UUID: %s): %v", request.NamespacedName.String(), nc.Spec.UUID, err)
			return ctrl.Result{}, err
		}

		logger.Printf("NC has been terminated for %s (UUID: %s)", request.NamespacedName.String(), nc.Spec.UUID)
		return ctrl.Result{}, nil
	}

	// Skip reconciliation for CRs that are not yet initialized and not previously succeeded.
	// For "Succeeded" CRs, we must verify the NC still exists in CNS — it may have been lost
	// due to CNS restart or state file corruption. If missing, we fall through to reprogram it.
	if nc.Status.State != NCStateInitialized && nc.Status.State != NCStateSucceeded {
		logger.Printf("MultiTenantNetworkContainer %s in state %s, skip reconciling", request.NamespacedName.String(), nc.Status.State) //nolint:staticcheck // TODO: migrate to cns/logger/v2
		return ctrl.Result{}, nil
	}

	// Parse KubernetesPodInfo as orchestratorContext.
	podInfo := cns.KubernetesPodInfo{
		PodName:      nc.Name,
		PodNamespace: nc.Namespace,
	}
	orchestratorContext, err := json.Marshal(podInfo)
	if err != nil {
		logger.Errorf("Failed to marshal podInfo (%v): %v", podInfo, err)
		return ctrl.Result{}, err
	}

	// Check CNS NC states.
	_, returnCode := r.CNSRestService.GetNetworkContainerInternal(cns.GetNetworkContainerRequest{
		NetworkContainerid:  nc.Spec.UUID,
		OrchestratorContext: orchestratorContext,
	})
	err = restserver.ResponseCodeToError(returnCode)
	if err == nil {
		// Disabling IPv6 also clears configuration restored from a previously enabled run.
		var config cns.IPConfiguration
		if r.EnableIPv6 {
			config, err = ipv6Configuration(nc.Status.IPv6, nc.Status.IPv6Prefix, nc.Status.IPSubnetV6, nc.Status.GatewayV6)
			if err != nil {
				return ctrl.Result{}, fmt.Errorf("nc %s ipv6 configuration: %w", nc.Spec.UUID, err)
			}
		}
		if updateErr := r.CNSRestService.UpdateNetworkContainerIPv6Configuration(nc.Spec.UUID, config.IPSubnet, config.GatewayIPAddress); updateErr != nil {
			return ctrl.Result{}, fmt.Errorf("update nc %s ipv6 configuration: %w", nc.Spec.UUID, updateErr)
		}
		logger.Printf("NC %s (UUID: %s) has already been created in CNS", request.NamespacedName.String(), nc.Spec.UUID)
		return ctrl.Result{}, nil
	}

	// Reprogram the NC if CNS doesn't have it, or if its stored state fails validation (InvalidRequest);
	// return any other error.
	var cnsRESTErr *restserver.CNSRESTError
	if !errors.As(err, &cnsRESTErr) ||
		(cnsRESTErr.ResponseCode != types.UnknownContainerID && cnsRESTErr.ResponseCode != types.InvalidRequest) {
		logger.Errorf("Failed to fetch NC %s (UUID: %s) from CNS: %v", request.NamespacedName.String(), nc.Spec.UUID, err)
		return ctrl.Result{}, err
	}
	if cnsRESTErr.ResponseCode == types.InvalidRequest {
		logger.Warnf("NC %s (UUID: %s) has invalid stored state in CNS, reprogramming", request.NamespacedName.String(), nc.Spec.UUID) //nolint:staticcheck // TODO: migrate to cns/logger/v2
	} else if nc.Status.State == NCStateSucceeded {
		logger.Warnf("NC %s (UUID: %s) missing from CNS despite CR state Succeeded, reprogramming", request.NamespacedName.String(), nc.Spec.UUID) //nolint:staticcheck // TODO: migrate to cns/logger/v2
	}

	// Check that the MultiTenantInfo is set
	if reflect.DeepEqual(ncapi.MultiTenantInfo{}, nc.Status.MultiTenantInfo) {
		logger.Errorf("expected NC status multitenant info to not be empty for object %s", request.NamespacedName)
		// There is no reason to requeue since we will reconcile this object when the multitenant info is added
		return ctrl.Result{}, nil
	}

	// Persist NC states into CNS.
	_, ipNet, err := net.ParseCIDR(nc.Status.IPSubnet)
	if err != nil {
		logger.Errorf("Failed to parse IPSubnet %s for NC %s: %v", nc.Status.IPSubnet, nc.Spec.UUID, err)
		return ctrl.Result{}, err
	}
	prefixLength, _ := ipNet.Mask.Size()
	networkContainerRequest := &cns.CreateNetworkContainerRequest{
		NetworkContainerid:   nc.Spec.UUID,
		OrchestratorContext:  orchestratorContext,
		NetworkContainerType: cns.Kubernetes,
		Version:              "0",
		IPConfiguration: cns.IPConfiguration{
			IPSubnet: cns.IPSubnet{
				IPAddress:    nc.Status.IP,
				PrefixLength: uint8(prefixLength),
			},
			GatewayIPAddress: nc.Status.Gateway,
		},
		PrimaryInterfaceIdentifier: nc.Status.PrimaryInterfaceIdentifier,
		MultiTenancyInfo: cns.MultiTenancyInfo{
			EncapType: nc.Status.MultiTenantInfo.EncapType,
			ID:        int(nc.Status.MultiTenantInfo.ID),
		},
	}
	if r.EnableIPv6 {
		networkContainerRequest.IPv6Configuration, err = ipv6Configuration(nc.Status.IPv6, nc.Status.IPv6Prefix, nc.Status.IPSubnetV6, nc.Status.GatewayV6)
		if err != nil {
			return ctrl.Result{}, fmt.Errorf("nc %s ipv6 configuration: %w", nc.Spec.UUID, err)
		}
	}
	logger.Printf("CreateOrUpdateNC with networkContainerRequest: %#v", networkContainerRequest)
	responseCode := r.CNSRestService.CreateOrUpdateNetworkContainerInternal(networkContainerRequest)
	err = restserver.ResponseCodeToError(responseCode)
	if err != nil {
		logger.Errorf("Failed to persist state for NC %s (UUID: %s) to CNS: %v", request.NamespacedName.String(), nc.Spec.UUID, err)
		return ctrl.Result{}, err
	}

	// Update NC state to Succeeded.
	nc.Status.State = NCStateSucceeded
	if err := r.KubeClient.Status().Update(ctx, &nc); err != nil {
		logger.Errorf("Failed to update network container state for %s (UUID: %s): %v", request.NamespacedName.String(), nc.Spec.UUID, err)
		return ctrl.Result{}, err
	}

	logger.Printf("Reconciled NC %s (UUID: %s)", request.NamespacedName.String(), nc.Spec.UUID)
	return reconcile.Result{}, nil
}

func ipv6Configuration(address, allocationPrefix, subnetCIDR, gatewayAddress string) (cns.IPConfiguration, error) {
	if address == "" && allocationPrefix == "" && subnetCIDR == "" && gatewayAddress == "" {
		return cns.IPConfiguration{}, nil
	}
	ip, err := netip.ParseAddr(address)
	if err != nil || !ip.Is6() || ip.Is4In6() || ip.Zone() != "" ||
		ip.IsUnspecified() || ip.IsLoopback() || ip.IsMulticast() {
		return cns.IPConfiguration{}, fmt.Errorf("%w: invalid ipv6 address %q", errInvalidIPv6Configuration, address)
	}
	subnet, err := netip.ParsePrefix(subnetCIDR)
	if err != nil || !subnet.Addr().Is6() || subnet.Addr().Is4In6() {
		return cns.IPConfiguration{}, fmt.Errorf("%w: invalid ipSubnetV6 %q", errInvalidIPv6Configuration, subnetCIDR)
	}
	if !subnet.Contains(ip) {
		return cns.IPConfiguration{}, fmt.Errorf("%w: ipv6 %s is outside ipSubnetV6 %s", errInvalidIPv6Configuration, ip, subnet)
	}
	if allocationPrefix != "" {
		prefix, prefixErr := netip.ParsePrefix(allocationPrefix)
		if prefixErr != nil || !prefix.Addr().Is6() || prefix.Addr().Is4In6() {
			return cns.IPConfiguration{}, fmt.Errorf("%w: invalid ipv6Prefix %q", errInvalidIPv6Configuration, allocationPrefix)
		}
		if !prefix.Contains(ip) || prefix.Bits() < subnet.Bits() || !subnet.Contains(prefix.Addr()) {
			return cns.IPConfiguration{}, fmt.Errorf("%w: ipv6Prefix %s must contain ipv6 %s and fit within ipSubnetV6 %s", errInvalidIPv6Configuration, prefix, ip, subnet)
		}
	}
	gateway, err := netip.ParseAddr(gatewayAddress)
	if err != nil || !gateway.Is6() || gateway.Is4In6() || gateway.Zone() != "" ||
		gateway.IsUnspecified() || gateway.IsLoopback() || gateway.IsMulticast() {
		return cns.IPConfiguration{}, fmt.Errorf("%w: invalid gatewayV6 %q", errInvalidIPv6Configuration, gatewayAddress)
	}
	return cns.IPConfiguration{
		IPSubnet: cns.IPSubnet{
			IPAddress:    ip.String(),
			PrefixLength: uint8(subnet.Bits()), //nolint:gosec // ParsePrefix guarantees a prefix length in [0, 128].
		},
		GatewayIPAddress: gateway.String(),
	}, nil
}

// SetupWithManager Sets up the reconciler with a new manager, filtering using NodeNetworkConfigFilter
func (r *multiTenantCrdReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return ctrl.NewControllerManagedBy(mgr).
		For(&ncapi.MultiTenantNetworkContainer{}).
		WithEventFilter(r.predicate()).
		Complete(r)
}

func (r *multiTenantCrdReconciler) predicate() predicate.Predicate {
	return predicate.Funcs{
		CreateFunc: func(e event.CreateEvent) bool {
			return r.equalNode(e.Object)
		},
		GenericFunc: func(e event.GenericEvent) bool {
			return r.equalNode(e.Object)
		},
		UpdateFunc: func(e event.UpdateEvent) bool {
			return r.equalNode(e.ObjectNew)
		},
		DeleteFunc: func(e event.DeleteEvent) bool {
			return r.equalNode(e.Object)
		},
	}
}

func (r *multiTenantCrdReconciler) equalNode(o runtime.Object) bool {
	nc, ok := o.(*ncapi.MultiTenantNetworkContainer)
	if ok {
		return strings.EqualFold(nc.Spec.Node, r.NodeName)
	}

	return false
}
