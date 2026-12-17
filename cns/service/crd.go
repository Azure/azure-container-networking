// Copyright 2017 Microsoft. All rights reserved.
// MIT License

package main

import (
	"context"
	"fmt"
	"os"
	"time"

	"github.com/Azure/azure-container-networking/cns"
	"github.com/Azure/azure-container-networking/cns/configuration"
	"github.com/Azure/azure-container-networking/cns/ipampool"
	"github.com/Azure/azure-container-networking/cns/ipampool/metrics"
	ipampoolv2 "github.com/Azure/azure-container-networking/cns/ipampool/v2"
	"github.com/Azure/azure-container-networking/cns/kubecontroller/ciliumnode"
	cssctrl "github.com/Azure/azure-container-networking/cns/kubecontroller/clustersubnetstate"
	mtpncctrl "github.com/Azure/azure-container-networking/cns/kubecontroller/multitenantpodnetworkconfig"
	nicncctrl "github.com/Azure/azure-container-networking/cns/kubecontroller/nicnetworkconfig"
	nncctrl "github.com/Azure/azure-container-networking/cns/kubecontroller/nodenetworkconfig"
	podctrl "github.com/Azure/azure-container-networking/cns/kubecontroller/pod"
	"github.com/Azure/azure-container-networking/cns/logger"
	"github.com/Azure/azure-container-networking/cns/middlewares"
	"github.com/Azure/azure-container-networking/cns/restserver"
	cnipodprovider "github.com/Azure/azure-container-networking/cns/stateprovider/cni"
	cnstypes "github.com/Azure/azure-container-networking/cns/types"
	"github.com/Azure/azure-container-networking/crd/clustersubnetstate"
	cssv1alpha1 "github.com/Azure/azure-container-networking/crd/clustersubnetstate/api/v1alpha1"
	"github.com/Azure/azure-container-networking/crd/multitenancy"
	mtv1alpha1 "github.com/Azure/azure-container-networking/crd/multitenancy/api/v1alpha1"
	"github.com/Azure/azure-container-networking/crd/nodenetworkconfig"
	"github.com/Azure/azure-container-networking/crd/nodenetworkconfig/api/v1alpha"
	"github.com/go-logr/zapr"
	"github.com/pkg/errors"
	"go.uber.org/zap"
	"golang.org/x/time/rate"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/fields"
	kuberuntime "k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"
	ctrllog "sigs.k8s.io/controller-runtime/pkg/log"
	ctrlmgr "sigs.k8s.io/controller-runtime/pkg/manager"
	ctrlmetrics "sigs.k8s.io/controller-runtime/pkg/metrics/server"
)

const (
	poolIPAMRefreshRateInMilliseconds = 1000
	kubeSystemNamespace               = "kube-system"
)

func initializeCRD(ctx context.Context, z *zap.Logger, service *restserver.HTTPRestService, cnsconfig *configuration.CNSConfig) error {
	logger.Log.SetAPIServer(os.Getenv("KUBERNETES_SERVICE_HOST"))
	ctrllog.SetLogger(zapr.NewLogger(z))

	if err := cnipodprovider.WriteObjectToCNIStatefile(); err != nil {
		return errors.Wrap(err, "Failed to write empty object to CNI state")
	}

	// CNI keys pods by interface ID. CNS keys them by container ID.
	cns.GlobalPodInfoScheme = cns.InterfaceIDPodInfoScheme
	if cnsconfig.ManageEndpointState {
		cns.GlobalPodInfoScheme = cns.InfraIDPodInfoScheme
	}
	logger.Log.Printf("Set GlobalPodInfoScheme %v (InitializeFromCNI=%t)", cns.GlobalPodInfoScheme, cnsconfig.InitializeFromCNI)

	if err := InitializeCRDState(ctx, z, service, cnsconfig); err != nil {
		return fmt.Errorf("Failed to start CRD Controller, err:%w.\n", err) //nolint:revive,staticcheck // Preserve the startup log message.
	}

	// InitializeCRDState can enable SwiftV2 from the node label.
	if cnsconfig.EnableSwiftV2 {
		// No-op for linux, mapping is set for windows in aks swiftv2 scenario
		logger.Log.Printf("Fetching backend nics for the node")
		if err := service.SavePnpIDMacaddressMapping(ctx); err != nil {
			logger.Log.Errorf("Failed to fetch PnpIDMacaddress mapping: %v", err)
		}

		// No-op for linux, setting primary macaddress if VF is enabled on the nics for aks swiftv2 windows
		logger.Log.Printf("Setting VF for accelnet nics if feature is enabled (only on windows VM & swiftV2 scenario)")
		if err := service.SetVFForAccelnetNICs(); err != nil { //nolint:contextcheck // The existing NIC API does not accept a context.
			logger.Log.Errorf("Failed to set VF for accelnet NICs: %v", err)
		}
	}
	return nil
}

type ipamStateReconciler interface {
	ReconcileIPAMStateForSwift(ncRequests []*cns.CreateNetworkContainerRequest, podInfoByIP map[string]cns.PodInfo, nnc *v1alpha.NodeNetworkConfig) cnstypes.ResponseCode
}

// TODO(rbtr) where should this live??
// reconcileInitialCNSState initializes cns by passing pods and a CreateNetworkContainerRequest
func reconcileInitialCNSState(
	nnc *v1alpha.NodeNetworkConfig, ipamReconciler ipamStateReconciler,
	podInfoByIPProvider cns.PodInfoByIPProvider, isSwiftV2 bool, ipv6PrefixClamp int,
) error {
	// if no NCs, nothing to do
	ncCount := len(nnc.Status.NetworkContainers)
	if ncCount == 0 {
		return errors.New("no network containers found in NNC status")
	}

	// Get previous PodInfo state from podInfoByIPProvider
	podInfoByIP, err := podInfoByIPProvider.PodInfoByIP()
	if err != nil {
		return errors.Wrap(err, "provider failed to provide PodInfoByIP")
	}

	ncReqs := make([]*cns.CreateNetworkContainerRequest, len(nnc.Status.NetworkContainers))

	// For each NC, we need to create a CreateNetworkContainerRequest and use it to rebuild our state.
	for i := range nnc.Status.NetworkContainers {
		var (
			ncRequest *cns.CreateNetworkContainerRequest
			err       error
		)
		switch nnc.Status.NetworkContainers[i].AssignmentMode { //nolint:exhaustive // skipping dynamic case
		case v1alpha.Static:
			ncRequest, err = nncctrl.CreateNCRequestFromStaticNC(nnc.Status.NetworkContainers[i], isSwiftV2, ipv6PrefixClamp)
		default: // For backward compatibility, default will be treated as Dynamic too.
			ncRequest, err = nncctrl.CreateNCRequestFromDynamicNC(nnc.Status.NetworkContainers[i])
		}

		if err != nil {
			return errors.Wrapf(err, "failed to convert NNC status to network container request, "+
				"assignmentMode: %s", nnc.Status.NetworkContainers[i].AssignmentMode)
		}

		ncReqs[i] = ncRequest
	}

	// Call cnsclient init cns passing those two things.
	if err := restserver.ResponseCodeToError(ipamReconciler.ReconcileIPAMStateForSwift(ncReqs, podInfoByIP, nnc)); err != nil {
		return errors.Wrap(err, "failed to reconcile CNS IPAM state")
	}

	return nil
}

// InitializeCRDState builds and starts the CRD controllers.
//
//nolint:gocyclo // legacy
func InitializeCRDState(ctx context.Context, z *zap.Logger, httpRestService *restserver.HTTPRestService, cnsconfig *configuration.CNSConfig) error {
	// Set orchestrator type
	orchestrator := cns.SetOrchestratorTypeRequest{
		OrchestratorType: cns.KubernetesCRD,
	}
	httpRestService.SetNodeOrchestrator(&orchestrator)

	// build default clientset.
	kubeConfig, err := ctrl.GetConfig()
	if err != nil {
		logger.Log.Errorf("[Azure CNS] Failed to get kubeconfig for request controller: %v", err)
		return errors.Wrap(err, "failed to get kubeconfig")
	}
	kubeConfig.UserAgent = "azure-cns-" + version

	clientset, err := kubernetes.NewForConfig(kubeConfig)
	if err != nil {
		return errors.Wrap(err, "failed to build clientset")
	}

	// get nodename for scoping kube requests to node.
	nodeName, err := configuration.NodeName()
	if err != nil {
		return errors.Wrap(err, "failed to get NodeName")
	}

	node, err := clientset.CoreV1().Nodes().Get(ctx, nodeName, metav1.GetOptions{})
	if err != nil {
		return errors.Wrapf(err, "failed to get node %s", nodeName)
	}

	// check the Node labels for Swift V2
	if _, ok := node.Labels[configuration.LabelNodeSwiftV2]; ok {
		cnsconfig.EnableSwiftV2 = true
		cnsconfig.WatchPods = true
	}

	// populate the NodeInfo CRD if any scenario requires it (SwiftV2, SwiftV1 DualStack, or HomeAz)
	if cnsconfig.EnableSwiftV2 || cnsconfig.EnableSwiftV1DualStack || cnsconfig.EnableHomeAZ {
		if nodeInfoErr := createOrUpdateNodeInfoCRD(ctx, kubeConfig, node); nodeInfoErr != nil {
			return errors.Wrap(nodeInfoErr, "error creating or updating nodeinfo crd")
		}
	}

	// perform state migration from CNI in case CNS is set to manage the endpoint state and has emty state
	if cnsconfig.EnableStateMigration && !httpRestService.EndpointStateStore.Exists() {
		if err = PopulateCNSEndpointState(httpRestService.EndpointStateStore); err != nil {
			return errors.Wrap(err, "failed to create CNS EndpointState From CNI")
		}
		// endpoint state needs to be loaded in memory so the subsequent Delete calls remove the state and release the IPs.
		if err = httpRestService.EndpointStateStore.Read(restserver.EndpointStoreKey, &httpRestService.EndpointState); err != nil {
			return errors.Wrap(err, "failed to restore endpoint state")
		}
	}

	podInfoByIPProvider, err := getPodInfoByIPProvider(cnsconfig.ManageEndpointState, httpRestService.EndpointStateStore)
	if err != nil {
		return errors.Wrap(err, "failed to initialize ip state")
	}

	initializerWrapper := func(nnc *v1alpha.NodeNetworkConfig) error {
		logger.Log.Printf("Reconciling initial CNS state")
		if initErr := reconcileInitialCNSState(nnc, httpRestService, podInfoByIPProvider, cnsconfig.EnableSwiftV2, cnsconfig.IPv6PrefixClamp); initErr != nil {
			return initErr
		}
		hasNNCInitialized.Set(1)
		return nil
	}

	scheme := kuberuntime.NewScheme()
	if err := corev1.AddToScheme(scheme); err != nil { //nolint:govet // intentional shadow
		return errors.Wrap(err, "failed to add corev1 to scheme")
	}
	if err = v1alpha.AddToScheme(scheme); err != nil {
		return errors.Wrap(err, "failed to add nodenetworkconfig/v1alpha to scheme")
	}
	if err = cssv1alpha1.AddToScheme(scheme); err != nil {
		return errors.Wrap(err, "failed to add clustersubnetstate/v1alpha1 to scheme")
	}
	if err = mtv1alpha1.AddToScheme(scheme); err != nil {
		return errors.Wrap(err, "failed to add multitenantpodnetworkconfig/v1alpha1 to scheme")
	}

	// Set Selector options on the Manager cache which are used
	// to perform *server-side* filtering of the cached objects. This is very important
	// for high node/pod count clusters, as it keeps us from watching objects at the
	// whole cluster scope when we are only interested in the Node's scope.
	cacheOpts := cache.Options{
		Scheme: scheme,
		ByObject: map[client.Object]cache.ByObject{
			&v1alpha.NodeNetworkConfig{}: {
				Namespaces: map[string]cache.Config{
					kubeSystemNamespace: {FieldSelector: fields.SelectorFromSet(fields.Set{"metadata.name": nodeName})},
				},
			},
			// NodeInfo is cluster-scoped and named after the node; CNS only reads
			// its own node's NodeInfo, so scope the informer to this node instead
			// of caching and watching every node's NodeInfo cluster-wide.
			&mtv1alpha1.NodeInfo{}: {
				Field: fields.SelectorFromSet(fields.Set{"metadata.name": nodeName}),
			},
		},
	}

	if cnsconfig.WatchPods {
		cacheOpts.ByObject[&corev1.Pod{}] = cache.ByObject{
			Field: fields.SelectorFromSet(fields.Set{"spec.nodeName": nodeName}),
		}
	}

	if cnsconfig.EnableSubnetScarcity {
		cacheOpts.ByObject[&cssv1alpha1.ClusterSubnetState{}] = cache.ByObject{
			Namespaces: map[string]cache.Config{
				kubeSystemNamespace: {},
			},
		}
	}

	managerOpts := ctrlmgr.Options{
		Scheme:  scheme,
		Metrics: ctrlmetrics.Options{BindAddress: "0"},
		Cache:   cacheOpts,
		Logger:  zapr.NewLogger(z),
	}

	manager, err := ctrl.NewManager(kubeConfig, managerOpts)
	if err != nil {
		return errors.Wrap(err, "failed to create manager")
	}

	// this cachedscopedclient is built using the Manager's cached client, which is
	// NOT SAFE TO USE UNTIL THE MANAGER IS STARTED!
	// This is okay because it is only used to build the IPAMPoolMonitor, which does not
	// attempt to use the client until it has received a NodeNetworkConfig to update, and
	// that can only happen once the Manager has started and the NodeNetworkConfig
	// reconciler has pushed the Monitor a NodeNetworkConfig.
	cachedscopedcli := nncctrl.NewScopedClient(nodenetworkconfig.NewClient(manager.GetClient()), types.NamespacedName{Namespace: kubeSystemNamespace, Name: nodeName})

	// Build the IPAM Pool monitor
	var poolMonitor cns.IPAMPoolMonitor
	cssCh := make(chan cssv1alpha1.ClusterSubnetState)
	ipDemandCh := make(chan int)
	if cnsconfig.EnableIPAMv2 {
		cssSrc := func(context.Context) ([]cssv1alpha1.ClusterSubnetState, error) { return nil, nil }
		if cnsconfig.EnableSubnetScarcity {
			cssSrc = clustersubnetstate.NewClient(manager.GetClient()).List
		}
		nncCh := make(chan v1alpha.NodeNetworkConfig)
		pmv2 := ipampoolv2.NewMonitor(z, httpRestService, cachedscopedcli, ipDemandCh, nncCh, cssCh)
		obs := metrics.NewLegacyMetricsObserver(httpRestService.GetPodIPConfigState, cachedscopedcli.Get, cssSrc)
		pmv2.WithLegacyMetricsObserver(obs)
		poolMonitor = pmv2.AsV1(nncCh)
	} else {
		poolOpts := ipampool.Options{
			RefreshDelay: poolIPAMRefreshRateInMilliseconds * time.Millisecond,
		}
		poolMonitor = ipampool.NewMonitor(httpRestService, cachedscopedcli, cssCh, &poolOpts)
	}

	// Start building the NNC Reconciler

	// get CNS Node IP to compare NC Node IP with this Node IP to ensure NCs were created for this node
	nodeIP := configuration.NodeIP()
	nncReconciler := nncctrl.NewReconciler(
		httpRestService, initializerWrapper, poolMonitor, nodeIP,
		cnsconfig.EnableSwiftV2, cnsconfig.IPv6PrefixClamp, cnsconfig.EnableOverlayBlackholeRoutes,
	)
	// Publish the overlay pod CIDRs to the CiliumNode in the background. Reads use the
	// uncached API reader: the CiliumNode CRD may not exist yet, and an informer on it
	// would fail the manager's cache sync.
	var ciliumNodePublisher *ciliumnode.Publisher
	if cnsconfig.EnableCiliumNodePodCIDRs {
		ciliumNodePublisher = ciliumnode.New(manager.GetAPIReader(), manager.GetClient(), nodeName, z)
		// SetPrefixes only records the prefixes and never fails, so the publisher
		// can't keep the reconciler from being Started.
		nncReconciler.WithPrefixSink(func(prefixes []string) error {
			ciliumNodePublisher.SetPrefixes(prefixes)
			return nil
		})
	}
	// pass Node to the Reconciler for Controller xref
	// IPAMv1 - reconcile only status changes (where generation doesn't change).
	// IPAMv2 - reconcile all updates.
	filterGenerationChange := !cnsconfig.EnableIPAMv2
	if err := nncReconciler.SetupWithManager(manager, node, filterGenerationChange); err != nil { //nolint:govet // intentional shadow
		return errors.Wrapf(err, "failed to setup nnc reconciler with manager")
	}

	if cnsconfig.EnableSubnetScarcity {
		// ClusterSubnetState reconciler
		cssReconciler := cssctrl.New(cssCh)
		if err := cssReconciler.SetupWithManager(manager); err != nil {
			return errors.Wrapf(err, "failed to setup css reconciler with manager")
		}
	}

	// TODO: add pod listeners based on Swift V1 vs MT/V2 configuration
	if cnsconfig.WatchPods {
		pw := podctrl.New(z)
		if cnsconfig.EnableIPAMv2 {
			hostNetworkListOpt := &client.ListOptions{FieldSelector: fields.SelectorFromSet(fields.Set{"spec.hostNetwork": "false"})} // filter only podsubnet pods
			// don't relist pods more than every 500ms
			limit := rate.NewLimiter(rate.Every(500*time.Millisecond), 1)
			pw.With(pw.NewNotifierFunc(hostNetworkListOpt, limit, ipampoolv2.PodIPDemandListener(ipDemandCh)))
		}
		if err := pw.SetupWithManager(ctx, manager); err != nil {
			return errors.Wrapf(err, "failed to setup pod watcher with manager")
		}
	}

	if cnsconfig.EnableSwiftV2 {
		if err := mtpncctrl.SetupWithManager(manager); err != nil {
			return errors.Wrapf(err, "failed to setup mtpnc reconciler with manager")
		}
		// if SWIFT v2 is enabled on CNS, attach multitenant middleware to rest service
		// switch here for AKS(K8s) swiftv2 middleware to process IP configs requests
		swiftV2Middleware := &middlewares.K8sSWIFTv2Middleware{Cli: manager.GetClient(), NodeName: nodeName, Logger: z.With(zap.String("component", "swiftv2-middleware"))}
		httpRestService.AttachIPConfigsHandlerMiddleware(swiftV2Middleware)

		// SWIFT v2 prefix-on-NIC allocation (delegated NIC sharing via DRA) is an
		// opt-in extension of SWIFT v2. Only when it is enabled do we warm the
		// NICNetworkConfig informer and wire up the clients that back the
		// NIC-resources APIs (getNICResources / requestClaimResourceInfo).
		if cnsconfig.EnableSwiftV2PrefixAllocation {
			// Register a noop NICNetworkConfig reconciler so the informer/cache is
			// warm before the middleware reads it via the cached client.
			if err := nicncctrl.SetupWithManager(manager); err != nil {
				return errors.Wrapf(err, "failed to setup nicnetworkconfig reconciler with manager")
			}
			httpRestService.AttachNICNCClient(swiftV2Middleware)
			httpRestService.AttachMTPNCClient(swiftV2Middleware)

			// Attach the NodeInfo client used to read NIC device info from the
			// NodeInfo CRD when serving the NIC-resources APIs.
			nodeInfoCli := &multitenancy.NodeInfoClient{Cli: manager.GetClient()}
			httpRestService.AttachNodeInfoClient(nodeInfoCli, nodeName)
		}
	}

	// start the pool Monitor before the Reconciler, since it needs to be ready to receive an
	// NodeNetworkConfig update by the time the Reconciler tries to send it.
	go func() {
		logger.Log.Printf("Starting IPAM Pool Monitor")
		if e := poolMonitor.Start(ctx); e != nil {
			logger.Log.Errorf("[Azure CNS] Failed to start pool monitor with err: %v", e)
		}
	}()
	logger.Log.Printf("initialized and started IPAM pool monitor")

	if ciliumNodePublisher != nil {
		go ciliumNodePublisher.Run(ctx)
		z.Info("started CiliumNode pod CIDR publisher")
	}

	// Start the Manager which starts the reconcile loop.
	// The Reconciler will send an initial NodeNetworkConfig update to the PoolMonitor, starting the
	// Monitor's internal loop.
	// Note: controller-runtime Managers are not restartable. The *first* thing that Start() does is
	// set the started semaphore, and *any* restart attempt will fail.
	// The Manager is permanently marked as started and subsequent calls will always fail with
	// "manager already started". If the Manager returns AT ALL, we must exit the process and
	// let the kubelet restart the pod (or rebuild world, but exiting is more reliable).
	go func() {
		logger.Log.Printf("Starting controller-manager.")
		if err := manager.Start(ctx); err != nil {
			logger.Log.Errorf("Failed to start controller-manager: %v", err)
			os.Exit(1)
		}
		logger.Log.Printf("Stopped controller-manager.")
	}()
	logger.Log.Printf("Initialized controller-manager.")
	for {
		logger.Log.Printf("Waiting for NodeNetworkConfig reconciler to start.")
		// wait for the Reconciler to run once on a NNC that was made for this Node.
		// the nncReadyCtx has a timeout of 15 minutes, after which we will consider
		// this false and the NNC Reconciler stuck/failed, log and retry.
		nncReadyCtx, cancel := context.WithTimeout(ctx, 15*time.Minute) // nolint // it will time out and not leak
		if started, err := nncReconciler.Started(nncReadyCtx); !started {
			logger.Log.Errorf("NNC reconciler has not started, does the NNC exist? err: %v", err)
			nncReconcilerStartFailures.Inc()
			continue
		}
		logger.Log.Printf("NodeNetworkConfig reconciler has started.")
		cancel()
		break
	}

	go func() {
		logger.Log.Printf("Starting SyncHostNCVersion loop.")
		// Periodically poll vfp programmed NC version from NMAgent
		tickerChannel := time.Tick(time.Duration(cnsconfig.SyncHostNCVersionIntervalMs) * time.Millisecond)
		for {
			select {
			case <-tickerChannel:
				timedCtx, cancel := context.WithTimeout(ctx, time.Duration(cnsconfig.SyncHostNCVersionIntervalMs)*time.Millisecond)
				httpRestService.SyncHostNCVersion(timedCtx, cnsconfig.ChannelMode)
				cancel()
			case <-ctx.Done():
				logger.Log.Printf("Stopping SyncHostNCVersion loop.")
				return
			}
		}
	}()
	logger.Log.Printf("Initialized SyncHostNCVersion loop.")
	return nil
}
