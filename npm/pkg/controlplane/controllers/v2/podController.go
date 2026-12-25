// Copyright 2018 Microsoft. All rights reserved.
// MIT License
package controllers

import (
	"encoding/json"
	"fmt"
	"net/netip"
	"reflect"
	"sync"
	"time"

	"github.com/Azure/azure-container-networking/npm/metrics"
	"github.com/Azure/azure-container-networking/npm/pkg/controlplane/controllers/common"
	"github.com/Azure/azure-container-networking/npm/pkg/dataplane"
	"github.com/Azure/azure-container-networking/npm/pkg/dataplane/ipsets"
	"github.com/Azure/azure-container-networking/npm/util"
	"github.com/pkg/errors"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	utilruntime "k8s.io/apimachinery/pkg/util/runtime"
	"k8s.io/apimachinery/pkg/util/wait"
	coreinformer "k8s.io/client-go/informers/core/v1"
	corelisters "k8s.io/client-go/listers/core/v1"
	"k8s.io/client-go/tools/cache"
	"k8s.io/client-go/util/workqueue"
	"k8s.io/klog"
)

// NamedPortOperation decides opeartion (e.g., delete or add) for named port ipset in manageNamedPortIpsets
type NamedPortOperation string

const (
	deleteNamedPort NamedPortOperation = "del"
	addNamedPort    NamedPortOperation = "add"

	addEvent    string = "ADD"
	updateEvent string = "UPDATE"

	podIPIndexName = "podIP"
)

var (
	kubeAllNamespaces      = &ipsets.IPSetMetadata{Name: util.KubeAllNamespacesFlag, Type: ipsets.KeyLabelOfNamespace}
	errUnexpectedPodObject = errors.New("controllers: unexpected pod informer object")
)

type PodController struct {
	podLister corelisters.PodLister
	workqueue workqueue.RateLimitingInterface
	dp        dataplane.GenericDataplane
	podMap    map[string]*common.NpmPod // Key is <nsname>/<podname>
	sync.RWMutex
	npmNamespaceCache *NpmNamespaceCache

	podIndexer        cache.Indexer
	ipOwnerMap        map[netip.Addr]string
	ipConflictWaiters map[netip.Addr]map[string]struct{}
	podConflictIP     map[string]netip.Addr
}

func NewPodController(podInformer coreinformer.PodInformer, dp dataplane.GenericDataplane, npmNamespaceCache *NpmNamespaceCache) *PodController {
	informer := podInformer.Informer()
	indexer := informer.GetIndexer()
	if _, exists := indexer.GetIndexers()[podIPIndexName]; !exists {
		// The controller cannot safely choose an owner without the initial informer snapshot.
		utilruntime.Must(informer.AddIndexers(cache.Indexers{podIPIndexName: podIPIndexFunc}))
	}
	podController := &PodController{
		podLister:         podInformer.Lister(),
		podIndexer:        indexer,
		workqueue:         workqueue.NewNamedRateLimitingQueue(workqueue.DefaultControllerRateLimiter(), "Pods"),
		dp:                dp,
		podMap:            make(map[string]*common.NpmPod),
		ipOwnerMap:        make(map[netip.Addr]string),
		ipConflictWaiters: make(map[netip.Addr]map[string]struct{}),
		podConflictIP:     make(map[string]netip.Addr),
		npmNamespaceCache: npmNamespaceCache,
	}

	_, err := informer.AddEventHandler(
		cache.ResourceEventHandlerFuncs{
			AddFunc:    podController.addPod,
			UpdateFunc: podController.updatePod,
			DeleteFunc: podController.deletePod,
		},
	)
	utilruntime.Must(err)
	return podController
}

func (c *PodController) MarshalJSON() ([]byte, error) {
	c.Lock()
	defer c.Unlock()

	podMapRaw, err := json.Marshal(c.podMap)
	if err != nil {
		return nil, errors.Errorf("failed to marshal podMap due to %v", err)
	}

	return podMapRaw, nil
}

func (c *PodController) LengthOfPodMap() int {
	return len(c.podMap)
}

// needSync filters the event if the event is not required to handle
func (c *PodController) needSync(eventType string, obj interface{}) (string, bool) {
	needSync := false
	var key string

	podObj, ok := obj.(*corev1.Pod)
	if !ok {
		metrics.SendErrorLogAndMetric(util.PodID, "ADD Pod: Received unexpected object type: %v", obj)
		return key, needSync
	}

	if !isScheduledPod(podObj) || isHostNetworkPod(podObj) || !hasValidPodIP(podObj) {
		return key, needSync
	}

	var err error
	if key, err = cache.MetaNamespaceKeyFunc(obj); err != nil {
		utilruntime.HandleError(err)
		metrics.SendErrorLogAndMetric(util.PodID, "[POD %s EVENT] Error: podKey is empty for %s pod in %s with UID %s",
			eventType, podObj.Name, util.GetNSNameWithPrefix(podObj.Namespace), podObj.UID)
		return key, needSync
	}

	needSync = true
	return key, needSync
}

func (c *PodController) addPod(obj interface{}) {
	key, needSync := c.needSync(addEvent, obj)
	if !needSync {
		return
	}
	podObj, _ := obj.(*corev1.Pod)

	// To check whether this pod is needed to queue or not.
	// If the pod are in completely terminated states, the pod is not enqueued to avoid unnecessary computation.
	if isCompletePod(podObj) {
		return
	}

	c.workqueue.Add(key)
}

func (c *PodController) updatePod(old, newp interface{}) {
	oldPod, oldOK := old.(*corev1.Pod)
	newPod, newOK := newp.(*corev1.Pod)
	if oldOK && newOK && oldPod.ResourceVersion == newPod.ResourceVersion {
		// Periodic resync sends updates for all known pods.
		return
	}

	key, enqueue := c.needSync(updateEvent, newp)
	if !enqueue && oldOK && newOK {
		// A previously eligible pod may have an old membership or a pending claim to release.
		key, enqueue = c.needSync(updateEvent, oldPod)
	}
	if enqueue {
		c.workqueue.Add(key)
	}
}

func (c *PodController) deletePod(obj interface{}) {
	podObj, ok := obj.(*corev1.Pod)
	// DeleteFunc gets the final state of the resource (if it is known).
	// Otherwise, it gets an object of type DeletedFinalStateUnknown.
	// This can happen if the watch is closed and misses the delete event and
	// the controller doesn't notice the deletion until the subsequent re-list
	if !ok {
		tombstone, ok := obj.(cache.DeletedFinalStateUnknown)
		if !ok {
			metrics.SendErrorLogAndMetric(util.PodID, "[POD DELETE EVENT] Pod: Received unexpected object type: %v", obj)
			return
		}

		if podObj, ok = tombstone.Obj.(*corev1.Pod); !ok {
			metrics.SendErrorLogAndMetric(util.PodID, "[POD DELETE EVENT] Pod: Received unexpected object type (error decoding object tombstone, invalid type): %v", obj)
			return
		}
	}

	// TODO: Refactor non-error/warning klogs with Zap and set the following logs to "debug" level
	// klog.Infof("[POD DELETE EVENT] for %s in %s", podObj.Name, podObj.Namespace)
	if !isScheduledPod(podObj) || isHostNetworkPod(podObj) {
		return
	}

	var err error
	var key string
	if key, err = cache.MetaNamespaceKeyFunc(podObj); err != nil {
		utilruntime.HandleError(err)
		metrics.SendErrorLogAndMetric(util.PodID, "[POD DELETE EVENT] Error: podKey is empty for %s pod in %s with UID %s",
			podObj.ObjectMeta.Name, util.GetNSNameWithPrefix(podObj.Namespace), podObj.UID)
		return
	}

	c.workqueue.Add(key)
}

func (c *PodController) Run(stopCh <-chan struct{}) {
	defer utilruntime.HandleCrash()
	defer c.workqueue.ShutDown()

	// TODO: Refactor non-error/warning klogs with Zap and set the following logs to "debug" level
	// klog.Infof("Starting Pod worker")
	go wait.Until(c.runWorker, time.Second, stopCh)

	// TODO: Refactor non-error/warning klogs with Zap and set the following logs to "debug" level
	// klog.Info("Started Pod workers")
	<-stopCh
	// TODO: Refactor non-error/warning klogs with Zap and set the following logs to "debug" level
	// klog.Info("Shutting down Pod workers")
}

func (c *PodController) runWorker() {
	for c.processNextWorkItem() {
	}
}

func (c *PodController) processNextWorkItem() bool {
	obj, shutdown := c.workqueue.Get()

	if shutdown {
		return false
	}

	err := func(obj interface{}) error {
		defer c.workqueue.Done(obj)
		var key string
		var ok bool
		if key, ok = obj.(string); !ok {
			// As the item in the workqueue is actually invalid, we call
			// Forget here else we'd go into a loop of attempting to
			// process a work item that is invalid.
			c.workqueue.Forget(obj)
			utilruntime.HandleError(fmt.Errorf("expected string in workqueue got %#v, err %w", obj, errWorkqueueFormatting))
			return nil
		}
		// Run the syncPod, passing it the namespace/name string of the
		// Pod resource to be synced.
		if err := c.syncPod(key); err != nil {
			// Put the item back on the workqueue to handle any transient errors.
			c.workqueue.AddRateLimited(key)
			metrics.SendErrorLogAndMetric(util.PodID, "[podController processNextWorkItem] Error: failed to syncPod %s. Requeuing with err: %v", key, err)
			return fmt.Errorf("error syncing '%s': %w, requeuing", key, err)
		}
		// Finally, if no error occurs we Forget this item so it does not
		// get queued again until another change happens.
		c.workqueue.Forget(obj)
		// TODO: Refactor non-error/warning klogs with Zap and set the following logs to "debug" level
		// klog.Infof("Successfully synced '%s'", key)
		return nil
	}(obj)
	if err != nil {
		utilruntime.HandleError(err)
		return true
	}

	return true
}

// syncPod compares the actual state with the desired, and attempts to converge the two.
func (c *PodController) syncPod(key string) error {
	// timer for recording execution times
	timer := metrics.StartNewTimer()

	// The queue already contains the informer's key. Avoid splitting and rebuilding it on each sync.
	obj, exists, err := c.podIndexer.GetByKey(key)
	if err != nil {
		return fmt.Errorf("getting pod %s: %w", key, err)
	}
	pod, ok := obj.(*corev1.Pod)
	if exists && !ok {
		return fmt.Errorf("%w for %s: %T", errUnexpectedPodObject, key, obj)
	}

	// apply dataplane and record exec time after syncing
	operationKind := metrics.NoOp
	defer func() {
		if err != nil {
			klog.Infof("[syncPod] failed to sync pod, but will apply any changes to the dataplane. err: %s", err.Error())
		}

		dperr := c.dp.ApplyDataPlane()

		// can't record this in another deferred func since deferred funcs are processed in LIFO order
		metrics.RecordControllerPodExecTime(timer, operationKind, err != nil && dperr != nil)

		if dperr != nil {
			klog.Errorf("failed to apply dataplane changes while syncing pod. err: %s", dperr.Error())
			metrics.SendErrorLogAndMetric(util.PodID, "[syncPod] failed to apply dataplane changes while syncing pod. err: %s", dperr.Error())

			// Seems like setting err below does nothing.
			// The return value of syncPod is fixed before this deferred func is called,
			// so modifications to err here do nothing.
			// As a result, the controller will not requeue if there is an error applying the dataplane.
			// However, a subsequent controller event should Apply Dataplane soon after.
			if err == nil {
				err = fmt.Errorf("failed to apply dataplane changes while syncing pod. err: %w", dperr)
			} else {
				err = fmt.Errorf("failed to sync pod and apply dataplane changes. sync err: [%w], apply err: [%v]", err, dperr)
			}
		}
	}()

	c.Lock()
	defer c.Unlock()

	if !exists || !isScheduledPod(pod) || isHostNetworkPod(pod) || isCompletePod(pod) {
		if _, ok := c.podMap[key]; ok {
			// record time to delete pod if it exists (can't call within cleanUpDeletedPod because this can be called by a pod update)
			operationKind = metrics.DeleteOp
		}
		if err = c.cleanUpDeletedPod(key); err != nil {
			return fmt.Errorf("cleaning up pod %s: %w", key, err)
		}
		return nil
	}

	if ip, waiting := c.podConflictIP[key]; waiting && ip.String() != pod.Status.PodIP {
		c.clearConflictWaiter(key)
	}
	cachedNpmPod, npmPodExists := c.podMap[key]
	if npmPodExists {
		// DeletionTimestamp is not part of NoUpdate. CNI can reuse the IP during the grace period.
		if pod.DeletionTimestamp != nil {
			if cachedIP, ok := parsePodIPv4(cachedNpmPod.PodIP); ok {
				c.requeueConflictWaiters(cachedIP)
			}
		}
		// if pod does not have different states against lastly applied states stored in cachedNpmPod,
		// podController does not need to reconcile this update.
		// in this updatePod event, newPod was updated with states which PodController does not need to reconcile.
		if cachedNpmPod.NoUpdate(pod) {
			return nil
		}
	}

	operationKind, err = c.syncAddAndUpdatePod(key, pod)
	if err != nil {
		return fmt.Errorf("failed to sync pod due to %w", err)
	}

	return nil
}

func (c *PodController) ensureNamespaceInCache(namespace string) error {
	c.npmNamespaceCache.Lock()
	defer c.npmNamespaceCache.Unlock()
	if _, exists := c.npmNamespaceCache.NsMap[namespace]; exists {
		return nil
	}
	sets := []*ipsets.IPSetMetadata{ipsets.NewIPSetMetadata(namespace, ipsets.Namespace)}
	if err := c.dp.AddToLists([]*ipsets.IPSetMetadata{kubeAllNamespaces}, sets); err != nil {
		return fmt.Errorf("adding %s to all-namespace ipset list: %w", namespace, err)
	}
	c.npmNamespaceCache.NsMap[namespace] = common.NewNs(namespace)
	return nil
}

func (c *PodController) syncAddedPod(podKey string, podObj *corev1.Pod) (metrics.OperationKind, error) {
	if !isScheduledPod(podObj) || isHostNetworkPod(podObj) || isCompletePod(podObj) {
		c.clearConflictWaiter(podKey)
		return metrics.NoOp, nil
	}
	podIP, valid := parsePodIPv4(podObj.Status.PodIP)
	if !valid {
		// Wait for a valid status update rather than retrying a running pod with no IP.
		c.clearConflictWaiter(podKey)
		return metrics.NoOp, nil
	}
	canOwn, err := c.resolveIPOwnership(podKey, podObj, podIP)
	if err != nil || !canOwn {
		return metrics.NoOp, err
	}
	if nsErr := c.ensureNamespaceInCache(podObj.Namespace); nsErr != nil {
		return metrics.CreateOp, nsErr
	}

	podMetadata := dataplane.NewPodMetadata(podKey, podObj.Status.PodIP, podObj.Spec.NodeName)

	namespaceSet := []*ipsets.IPSetMetadata{ipsets.NewIPSetMetadata(podObj.Namespace, ipsets.Namespace)}

	// Add the pod ip information into namespace's ipset.
	// TODO: Refactor non-error/warning klogs with Zap and set the following logs to "debug" level
	// klog.Infof("Adding pod %s (ip : %s) to ipset %s", podKey, podObj.Status.PodIP, podObj.Namespace)
	if err = c.dp.AddToSets(namespaceSet, podMetadata); err != nil {
		return metrics.CreateOp, fmt.Errorf("adding pod to namespace ipset: %w", err)
	}

	// Reserve the IP with the first membership, even if later label or port updates need a retry.
	npmPodObj := common.NewNpmPod(podObj)
	c.podMap[podKey] = npmPodObj
	c.ipOwnerMap[podIP] = podKey
	c.clearConflictWaiter(podKey)
	metrics.AddPod()

	// Get lists of podLabelKey and podLabelKey + podLavelValue ,and then start adding them to ipsets.
	for labelKey, labelVal := range podObj.Labels {
		labelKeyValue := util.GetIpSetFromLabelKV(labelKey, labelVal)

		targetSetKey := ipsets.NewIPSetMetadata(labelKey, ipsets.KeyLabelOfPod)
		targetSetKeyValue := ipsets.NewIPSetMetadata(labelKeyValue, ipsets.KeyValueLabelOfPod)
		allSets := []*ipsets.IPSetMetadata{targetSetKey, targetSetKeyValue}

		// TODO: Refactor non-error/warning klogs with Zap and set the following logs to "debug" level
		// klog.Infof("Creating ipsets %+v and %+v if they do not exist", targetSetKey, targetSetKeyValue)
		// klog.Infof("Adding pod %s (ip : %s) to ipset %s and %s", podKey, npmPodObj.PodIP, labelKey, labelKeyValue)
		if err = c.dp.AddToSets(allSets, podMetadata); err != nil {
			return metrics.CreateOp, fmt.Errorf("adding pod to label ipset: %w", err)
		}
		npmPodObj.Labels[labelKey] = labelVal
	}

	// Add pod's named ports from its ipset.
	// TODO: Refactor non-error/warning klogs with Zap and set the following logs to "debug" level
	// klog.Infof("Adding named port ipsets")
	containerPorts := common.GetContainerPortList(podObj)
	npmPodObj.ContainerPorts, err = c.manageNamedPortIpsets(containerPorts, podKey, npmPodObj.PodIP, podObj.Spec.NodeName, addNamedPort)
	if err != nil {
		return metrics.CreateOp, fmt.Errorf("adding pod to named port ipset: %w", err)
	}

	return metrics.CreateOp, nil
}

// syncAddAndUpdatePod handles updating pod ip in its label's ipset.
func (c *PodController) syncAddAndUpdatePod(podKey string, newPodObj *corev1.Pod) (metrics.OperationKind, error) {
	var err error
	cachedNpmPod, exists := c.podMap[podKey]
	if !exists {
		return c.syncAddedPod(podKey, newPodObj)
	}
	// now we know this is an update event, and we'll return metrics.UpdateOp

	// Dealing with "updatePod" event - Compare last applied states against current Pod states
	// There are two possibilities for npmPodObj and newPodObj
	// #1 case The same object with the same UID and the same key (namespace + name)
	// #2 case Different objects with different UID, but the same key (namespace + name) due to missing some events for the old object

	// Dealing with #2 pod update event, the IP addresses of cached npmPod and newPodObj are different
	// NPM should clean up existing references of cached pod obj and its IP.
	// then, re-add new pod obj.
	if cachedNpmPod.PodIP != newPodObj.Status.PodIP {
		// TODO: Refactor non-error/warning klogs with Zap and set the following logs to "debug" level
		// klog.Infof("Pod (Namespace:%s, Name:%s, newUid:%s), has cachedPodIp:%s which is different from PodIp:%s",
		// 	newPodObj.Namespace, newPodObj.Name, string(newPodObj.UID), cachedNpmPod.PodIP, newPodObj.Status.PodIP)

		// TODO: Refactor non-error/warning klogs with Zap and set the following logs to "debug" level
		// klog.Infof("Deleting cached Pod with key:%s first due to IP Mistmatch", podKey)
		if er := c.cleanUpDeletedPod(podKey); er != nil {
			return metrics.UpdateOp, er
		}

		// TODO: Refactor non-error/warning klogs with Zap and set the following logs to "debug" level
		// klog.Infof("Adding back Pod with key:%s after IP Mistmatch", podKey)
		_, err = c.syncAddedPod(podKey, newPodObj)
		return metrics.UpdateOp, err
	}

	if nsErr := c.ensureNamespaceInCache(newPodObj.Namespace); nsErr != nil {
		return metrics.UpdateOp, nsErr
	}

	// Dealing with #1 pod update event, the IP addresses of cached npmPod and newPodObj are same
	// If no change in labels, then GetIPSetListCompareLabels will return empty list.
	// Otherwise it returns list of deleted PodIP from cached pod's labels and list of added PodIp from new pod's labels
	addToIPSets, deleteFromIPSets := util.GetIPSetListCompareLabels(cachedNpmPod.Labels, newPodObj.Labels)

	newPodMetadata := dataplane.NewPodMetadata(podKey, newPodObj.Status.PodIP, newPodObj.Spec.NodeName)
	// should have newPodMetadata == cachedPodMetadata since from branch above, we have cachedNpmPod.PodIP == newPodObj.Status.PodIP
	cachedPodMetadata := dataplane.NewPodMetadata(podKey, cachedNpmPod.PodIP, newPodMetadata.NodeName)
	// Delete the pod from its label's ipset.
	for _, removeIPSetName := range deleteFromIPSets {
		// TODO: Refactor non-error/warning klogs with Zap and set the following logs to "debug" level
		// klog.Infof("Deleting pod %s (ip : %s) from ipset %s", podKey, cachedNpmPod.PodIP, removeIPSetName)

		var toRemoveSet *ipsets.IPSetMetadata
		if util.IsKeyValueLabelSetName(removeIPSetName) {
			toRemoveSet = ipsets.NewIPSetMetadata(removeIPSetName, ipsets.KeyValueLabelOfPod)
		} else {
			toRemoveSet = ipsets.NewIPSetMetadata(removeIPSetName, ipsets.KeyLabelOfPod)
		}
		if err = c.dp.RemoveFromSets([]*ipsets.IPSetMetadata{toRemoveSet}, cachedPodMetadata); err != nil {
			return metrics.UpdateOp, fmt.Errorf("[syncAddAndUpdatePod] Error: failed to delete pod from label ipset with err: %w", err)
		}
		// {IMPORTANT} The order of compared list will be key and then key+val. NPM should only append after both key
		// key + val ipsets are worked on. 0th index will be key and 1st index will be value of the label
		removedLabelKey, removedLabelValue := util.GetLabelKVFromSet(removeIPSetName)
		if removedLabelValue != "" {
			cachedNpmPod.RemoveLabelsWithKey(removedLabelKey)
		}
	}

	// Add the pod to its label's ipset.
	for _, addIPSetName := range addToIPSets {

		// TODO: Refactor non-error/warning klogs with Zap and set the following logs to "debug" level
		// klog.Infof("Creating ipset %s if it doesn't already exist", addIPSetName)

		var toAddSet *ipsets.IPSetMetadata
		if util.IsKeyValueLabelSetName(addIPSetName) {
			toAddSet = ipsets.NewIPSetMetadata(addIPSetName, ipsets.KeyValueLabelOfPod)
		} else {
			toAddSet = ipsets.NewIPSetMetadata(addIPSetName, ipsets.KeyLabelOfPod)
		}

		// TODO: Refactor non-error/warning klogs with Zap and set the following logs to "debug" level
		// klog.Infof("Adding pod %s (ip : %s) to ipset %s", podKey, newPodObj.Status.PodIP, addIPSetName)
		if err = c.dp.AddToSets([]*ipsets.IPSetMetadata{toAddSet}, newPodMetadata); err != nil {
			return metrics.UpdateOp, fmt.Errorf("[syncAddAndUpdatePod] Error: failed to add pod to label ipset with err: %w", err)
		}
		// {IMPORTANT} Same as above order is assumed to be key and then key+val. NPM should only append to existing labels
		// only after both ipsets for a given label's key value pair are added successfully
		// (TODO) will need to remove this ordering dependency
		addedLabelKey, addedLabelValue := util.GetLabelKVFromSet(addIPSetName)
		if addedLabelValue != "" {
			cachedNpmPod.AppendLabels(map[string]string{addedLabelKey: addedLabelValue}, common.AppendToExistingLabels)
		}
	}
	// This will ensure after all labels are worked on to overwrite. This way will reduce any bugs introduced above
	// If due to ordering issue the above deleted and added labels are not correct,
	// this below appendLabels will help ensure correct state in cache for all successful ops.
	cachedNpmPod.AppendLabels(newPodObj.Labels, common.ClearExistingLabels)

	// (TODO): optimize named port addition and deletions.
	// named ports are mostly static once configured in todays usage pattern
	// so keeping this simple by deleting all and re-adding
	newPodPorts := common.GetContainerPortList(newPodObj)
	if !reflect.DeepEqual(cachedNpmPod.ContainerPorts, newPodPorts) {
		// Delete cached pod's named ports from its ipset.
		if _, err = c.manageNamedPortIpsets(
			cachedNpmPod.ContainerPorts, podKey, cachedNpmPod.PodIP, "", deleteNamedPort); err != nil {
			return metrics.UpdateOp, fmt.Errorf("[syncAddAndUpdatePod] Error: failed to delete pod from named port ipset with err: %w", err)
		}

		// Add new pod's named ports from its ipset.
		cachedNpmPod.ContainerPorts, err = c.manageNamedPortIpsets(newPodPorts, podKey, newPodObj.Status.PodIP, newPodObj.Spec.NodeName, addNamedPort)
		if err != nil {
			return metrics.UpdateOp, fmt.Errorf("[syncAddAndUpdatePod] Error: failed to add pod to named port ipset with err: %w", err)
		}
	}
	cachedNpmPod.UpdateNpmPodAttributes(newPodObj)

	return metrics.UpdateOp, nil
}

// cleanUpDeletedPod cleans up all ipset associated with this pod
func (c *PodController) cleanUpDeletedPod(cachedNpmPodKey string) error {
	return c.cleanUpPod(cachedNpmPodKey, true)
}

func (c *PodController) cleanUpPod(cachedNpmPodKey string, notifyWaiters bool) error {
	c.clearConflictWaiter(cachedNpmPodKey)
	// TODO: Refactor non-error/warning klogs with Zap and set the following logs to "debug" level
	// klog.Infof("[cleanUpDeletedPod] deleting Pod with key %s", cachedNpmPodKey)
	// If cached npmPod does not exist, return nil
	cachedNpmPod, exist := c.podMap[cachedNpmPodKey]
	if !exist {
		return nil
	}

	var err error
	cachedPodMetadata := dataplane.NewPodMetadata(cachedNpmPodKey, cachedNpmPod.PodIP, "")
	// Delete the pod from its namespace's ipset.
	// note: NodeName empty is not going to call update pod
	if err = c.dp.RemoveFromSets(
		[]*ipsets.IPSetMetadata{ipsets.NewIPSetMetadata(cachedNpmPod.Namespace, ipsets.Namespace)},
		cachedPodMetadata); err != nil {
		return fmt.Errorf("[cleanUpDeletedPod] Error: failed to delete pod from namespace ipset with err: %w", err)
	}

	// Get lists of podLabelKey and podLabelKey + podLavelValue ,and then start deleting them from ipsets
	for labelKey, labelVal := range cachedNpmPod.Labels {
		labelKeyValue := util.GetIpSetFromLabelKV(labelKey, labelVal)
		// TODO: Refactor non-error/warning klogs with Zap and set the following logs to "debug" level
		// klog.Infof("Deleting pod %s (ip : %s) from ipsets %s and %s", cachedNpmPodKey, cachedNpmPod.PodIP, labelKey, labelKeyValue)
		if err = c.dp.RemoveFromSets(
			[]*ipsets.IPSetMetadata{
				ipsets.NewIPSetMetadata(labelKey, ipsets.KeyLabelOfPod),
				ipsets.NewIPSetMetadata(labelKeyValue, ipsets.KeyValueLabelOfPod),
			},
			cachedPodMetadata); err != nil {
			return fmt.Errorf("[cleanUpDeletedPod] Error: failed to delete pod from label ipset with err: %w", err)
		}
		cachedNpmPod.RemoveLabelsWithKey(labelKey)
	}

	// Delete pod's named ports from its ipset. Need to pass true in the manageNamedPortIpsets function call
	if _, err = c.manageNamedPortIpsets(
		cachedNpmPod.ContainerPorts, cachedNpmPodKey, cachedNpmPod.PodIP, "", deleteNamedPort); err != nil {
		return fmt.Errorf("[cleanUpDeletedPod] Error: failed to delete pod from named port ipset with err: %w", err)
	}

	metrics.RemovePod()
	delete(c.podMap, cachedNpmPodKey)
	if ip, valid := parsePodIPv4(cachedNpmPod.PodIP); valid && c.ipOwnerMap[ip] == cachedNpmPodKey {
		delete(c.ipOwnerMap, ip)
		if notifyWaiters {
			c.requeueConflictWaiters(ip)
		}
	}
	return nil
}

// A live owner is sticky. Consult the informer when it may have released its IP
// before its own update or delete reached the workqueue.
func (c *PodController) resolveIPOwnership(podKey string, podObj *corev1.Pod, podIP netip.Addr) (bool, error) {
	ownerKey, owned := c.ipOwnerMap[podIP]
	if owned && ownerKey != podKey {
		ns, name, err := cache.SplitMetaNamespaceKey(ownerKey)
		if err != nil {
			return false, fmt.Errorf("splitting IP owner key %q: %w", ownerKey, err)
		}
		ownerPod, err := c.podLister.Pods(ns).Get(name)
		if err != nil && !apierrors.IsNotFound(err) {
			return false, fmt.Errorf("getting IP owner %s: %w", ownerKey, err)
		}
		if apierrors.IsNotFound(err) || !isActivePodWithIP(ownerPod, podIP) ||
			(ownerPod.DeletionTimestamp != nil && podObj.DeletionTimestamp == nil) {
			if err := c.cleanUpPod(ownerKey, false); err != nil {
				return false, fmt.Errorf("cleaning up previous owner %s of %s: %w", ownerKey, podIP, err)
			}
			owned = false
		}
	}

	if !owned {
		winner, err := c.findPreferredIPOwner(podKey, podObj, podIP)
		if err != nil {
			return false, err
		}
		ownerKey = winner
		// Until the first membership succeeds, the winner can disappear without a podMap entry.
		if winner != podKey || len(c.ipConflictWaiters[podIP]) != 0 {
			c.addConflictWaiter(podIP, winner)
		}
		if winner != podKey {
			c.workqueue.Add(winner)
		}
	}
	if ownerKey == podKey {
		return true, nil
	}
	if c.addConflictWaiter(podIP, podKey) {
		klog.Warningf("ignoring pod %s claiming IP %s owned by %s", podKey, podIP, ownerKey)
	}
	return false, nil
}

func (c *PodController) findPreferredIPOwner(podKey string, pod *corev1.Pod, ip netip.Addr) (string, error) {
	objects, err := c.podIndexer.ByIndex(podIPIndexName, pod.Status.PodIP)
	if err != nil {
		return "", fmt.Errorf("looking up pods for IP %s: %w", ip, err)
	}
	winner, winnerKey := pod, podKey
	for _, obj := range objects {
		candidate, ok := obj.(*corev1.Pod)
		if !ok || candidate == pod || !isActivePodWithIP(candidate, ip) {
			continue
		}
		key := cache.MetaObjectToName(candidate).String()
		if key != podKey && isPreferredIPOwner(candidate, winner, key, winnerKey) {
			winner, winnerKey = candidate, key
		}
	}
	return winnerKey, nil
}

func (c *PodController) addConflictWaiter(ip netip.Addr, key string) bool {
	if c.podConflictIP[key] == ip {
		return false
	}
	c.clearConflictWaiter(key)
	if c.ipConflictWaiters[ip] == nil {
		c.ipConflictWaiters[ip] = make(map[string]struct{})
	}
	c.ipConflictWaiters[ip][key] = struct{}{}
	c.podConflictIP[key] = ip
	return true
}

func (c *PodController) clearConflictWaiter(key string) {
	ip, exists := c.podConflictIP[key]
	if !exists {
		return
	}
	delete(c.podConflictIP, key)
	delete(c.ipConflictWaiters[ip], key)
	if len(c.ipConflictWaiters[ip]) == 0 {
		delete(c.ipConflictWaiters, ip)
	} else if _, owned := c.ipOwnerMap[ip]; !owned {
		c.requeueConflictWaiters(ip)
	}
}

func (c *PodController) requeueConflictWaiters(ip netip.Addr) {
	for key := range c.ipConflictWaiters[ip] {
		delete(c.podConflictIP, key)
		c.workqueue.Add(key)
	}
	delete(c.ipConflictWaiters, ip)
}

// Return the applied prefix so cleanup can remove earlier ports if a later addition fails.
func (c *PodController) manageNamedPortIpsets(
	portList []corev1.ContainerPort, podKey, podIP, nodeName string, namedPortOperation NamedPortOperation,
) ([]corev1.ContainerPort, error) {
	if util.IsWindowsDP() {
		// NOTE: if we support namedport operations, need to be careful of implications of including the node name in the pod metadata below
		// since we say the node name is "" in cleanUpDeletedPod
		klog.Warningf("Windows Dataplane does not support NamedPort operations. Operation: %s portList is %+v", namedPortOperation, portList)
		return portList, nil
	}
	for i, port := range portList {
		// TODO: Refactor non-error/warning klogs with Zap and set the following logs to "debug" level
		// klog.Infof("port is %+v", port)
		if port.Name == "" {
			continue
		}

		// K8s guarantees port.Protocol has "TCP", "UDP", or "SCTP" if the field exists.
		var protocol string
		if len(port.Protocol) != 0 {
			// without adding ":" after protocol, ipset complains.
			protocol = fmt.Sprintf("%s:", port.Protocol)
		}

		namedPortIpsetEntry := fmt.Sprintf("%s,%s%d", podIP, protocol, port.ContainerPort)

		// nodename in NewPodMetadata is nil so UpdatePod is ignored
		podMetadata := dataplane.NewPodMetadata(podKey, namedPortIpsetEntry, nodeName)
		switch namedPortOperation {
		case deleteNamedPort:
			if err := c.dp.RemoveFromSets([]*ipsets.IPSetMetadata{ipsets.NewIPSetMetadata(port.Name, ipsets.NamedPorts)}, podMetadata); err != nil {
				return portList[:i], fmt.Errorf("removing named port: %w", err)
			}
		case addNamedPort:
			if err := c.dp.AddToSets([]*ipsets.IPSetMetadata{ipsets.NewIPSetMetadata(port.Name, ipsets.NamedPorts)}, podMetadata); err != nil {
				return portList[:i], fmt.Errorf("adding named port: %w", err)
			}
		}
	}

	return portList, nil
}

// isCompletePod evaluates whether this pod is completely in terminated states,
// which means pod is gracefully shutdown.
func isCompletePod(podObj *corev1.Pod) bool {
	// DeletionTimestamp and DeletionGracePeriodSeconds in pod are not nil,
	// which means pod is expected to be deleted and
	// DeletionGracePeriodSeconds value is zero, which means the pod is gracefully terminated.
	if podObj.DeletionTimestamp != nil && podObj.DeletionGracePeriodSeconds != nil && *podObj.DeletionGracePeriodSeconds == 0 {
		return true
	}

	// K8s categorizes Succeeded and Failed pods as a terminated pod and will not restart them.
	// So NPM will ignorer adding these pods
	// TODO(jungukcho): what are the values of DeletionTimestamp and podObj.DeletionGracePeriodSeconds
	// in either below status?
	if podObj.Status.Phase == corev1.PodSucceeded || podObj.Status.Phase == corev1.PodFailed {
		return true
	}
	return false
}

func hasValidPodIP(podObj *corev1.Pod) bool {
	_, ok := parsePodIPv4(podObj.Status.PodIP)
	return ok
}

func isHostNetworkPod(podObj *corev1.Pod) bool {
	return podObj.Spec.HostNetwork
}

func isScheduledPod(pod *corev1.Pod) bool {
	return pod != nil && pod.Spec.NodeName != ""
}

func parsePodIPv4(ip string) (netip.Addr, bool) {
	addr, err := netip.ParseAddr(ip)
	return addr, err == nil && addr.Is4() && addr.String() == ip
}

func podIPIndexFunc(obj any) ([]string, error) {
	pod, ok := obj.(*corev1.Pod)
	if !ok || !isScheduledPod(pod) || isHostNetworkPod(pod) || isCompletePod(pod) || !hasValidPodIP(pod) {
		return nil, nil
	}
	return []string{pod.Status.PodIP}, nil
}

func isActivePodWithIP(pod *corev1.Pod, ip netip.Addr) bool {
	if !isScheduledPod(pod) || isHostNetworkPod(pod) || isCompletePod(pod) {
		return false
	}
	addr, ok := parsePodIPv4(pod.Status.PodIP)
	return ok && addr == ip
}

func isPreferredIPOwner(candidate, current *corev1.Pod, candidateKey, currentKey string) bool {
	if (candidate.DeletionTimestamp != nil) != (current.DeletionTimestamp != nil) {
		return candidate.DeletionTimestamp == nil
	}
	if !candidate.CreationTimestamp.Equal(&current.CreationTimestamp) {
		return candidate.CreationTimestamp.Before(&current.CreationTimestamp)
	}
	return candidateKey < currentKey
}
