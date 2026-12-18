// Copyright 2018 Microsoft. All rights reserved.
// MIT License
package controllers

import (
	"fmt"
	"net/netip"
	"reflect"
	"strconv"
	"testing"
	"time"

	"github.com/Azure/azure-container-networking/npm/metrics"
	"github.com/Azure/azure-container-networking/npm/metrics/promutil"
	"github.com/Azure/azure-container-networking/npm/pkg/controlplane/controllers/common"
	"github.com/Azure/azure-container-networking/npm/pkg/dataplane"
	"github.com/Azure/azure-container-networking/npm/pkg/dataplane/ipsets"
	dpmocks "github.com/Azure/azure-container-networking/npm/pkg/dataplane/mocks"
	"github.com/Azure/azure-container-networking/npm/util"
	gomock "github.com/golang/mock/gomock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	kubeinformers "k8s.io/client-go/informers"
	k8sfake "k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/tools/cache"
)

const (
	HostNetwork    = true
	NonHostNetwork = false

	testNodeName     = "test-node"
	testAppLabel     = "app"
	testReassignedIP = "10.224.0.24"

	sleepDurationForRateLimiter = time.Duration(100 * time.Millisecond)
)

// To indicate the object is needed to be DeletedFinalStateUnknown Object
type IsDeletedFinalStateUnknownObject bool

const (
	DeletedFinalStateUnknownObject IsDeletedFinalStateUnknownObject = true
	DeletedFinalStateknownObject   IsDeletedFinalStateUnknownObject = false
)

var (
	errControllerFake = fmt.Errorf("fake error in controller before applying DP")
	errDPFake         = fmt.Errorf("fake error when applying DP")
)

type podFixture struct {
	t *testing.T

	// Objects to put in the store.
	podLister []*corev1.Pod
	// Objects from here preloaded into NewSimpleFake.
	kubeobjects []runtime.Object

	dp            dataplane.GenericDataplane
	podController *PodController
	kubeInformer  kubeinformers.SharedInformerFactory
}

func newFixture(t *testing.T, dp dataplane.GenericDataplane) *podFixture {
	f := &podFixture{
		t:           t,
		podLister:   []*corev1.Pod{},
		kubeobjects: []runtime.Object{},
		dp:          dp,
	}
	return f
}

func getKey(obj interface{}, t *testing.T) string {
	key, err := cache.DeletionHandlingMetaNamespaceKeyFunc(obj)
	if err != nil {
		t.Errorf("Unexpected error getting key for obj %v: %v", obj, err)
		return ""
	}
	return key
}

func (f *podFixture) newPodController(_ chan struct{}) {
	kubeclient := k8sfake.NewSimpleClientset(f.kubeobjects...)
	f.kubeInformer = kubeinformers.NewSharedInformerFactory(kubeclient, noResyncPeriodFunc())

	npmNamespaceCache := &NpmNamespaceCache{NsMap: make(map[string]*common.Namespace)}
	f.podController = NewPodController(f.kubeInformer.Core().V1().Pods(), f.dp, npmNamespaceCache)

	for _, pod := range f.podLister {
		err := f.kubeInformer.Core().V1().Pods().Informer().GetIndexer().Add(pod)
		if err != nil {
			f.t.Errorf("Failed to add pod %v to informer cache: %v", pod, err)
		}
	}

	metrics.ReinitializeAll()

	// Do not start informer to avoid unnecessary event triggers
	// (TODO): Leave stopCh and below commented code to enhance UTs to even check event triggers as well later if possible
	// f.kubeInformer.Start(stopCh)
}

func createPod(name, ns, rv, podIP string, labels map[string]string, isHostNetwork bool, podPhase corev1.PodPhase) *corev1.Pod {
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			Name:            name,
			Namespace:       ns,
			Labels:          labels,
			ResourceVersion: rv,
		},
		Spec: corev1.PodSpec{
			HostNetwork: isHostNetwork,
			NodeName:    testNodeName,
			Containers: []corev1.Container{
				{
					Ports: []corev1.ContainerPort{
						{
							Name:          fmt.Sprintf("app:%s", name),
							ContainerPort: 8080,
							// Protocol:      "TCP",
						},
					},
				},
			},
		},
		Status: corev1.PodStatus{
			Phase: podPhase,
			PodIP: podIP,
		},
	}
}

func addPod(t *testing.T, f *podFixture, podObj *corev1.Pod) {
	// simulate pod add event and add pod object to sharedInformer cache
	f.podController.addPod(podObj)

	if f.podController.workqueue.Len() == 0 {
		t.Logf("Add Pod: worker queue length is 0 ")
		return
	}

	f.podController.processNextWorkItem()
}

func deletePod(t *testing.T, f *podFixture, podObj *corev1.Pod, isDeletedFinalStateUnknownObject IsDeletedFinalStateUnknownObject) {
	addPod(t, f, podObj)
	t.Logf("Complete add pod event")

	// simulate pod delete event and delete pod object from sharedInformer cache
	err := f.kubeInformer.Core().V1().Pods().Informer().GetIndexer().Delete(podObj)
	if err != nil {
		f.t.Errorf("Failed to add pod %v to informer cache: %v", podObj, err)
	}

	if isDeletedFinalStateUnknownObject {
		podKey := getKey(podObj, t)
		tombstone := cache.DeletedFinalStateUnknown{
			Key: podKey,
			Obj: podObj,
		}
		f.podController.deletePod(tombstone)
	} else {
		f.podController.deletePod(podObj)
	}

	if f.podController.workqueue.Len() == 0 {
		t.Logf("Delete Pod: worker queue length is 0 ")
		return
	}

	f.podController.processNextWorkItem()
}

// Need to make more cases - interestings..
func updatePod(t *testing.T, f *podFixture, oldPodObj, newPodObj *corev1.Pod) {
	addPod(t, f, oldPodObj)
	t.Logf("Complete add pod event")

	// simulate pod update event and update the pod to shared informer's cache
	err := f.kubeInformer.Core().V1().Pods().Informer().GetIndexer().Update(newPodObj)
	if err != nil {
		f.t.Errorf("Failed to add pod %v to informer cache: %v", newPodObj, err)
	}
	f.podController.updatePod(oldPodObj, newPodObj)

	if f.podController.workqueue.Len() == 0 {
		t.Logf("Update Pod: worker queue length is 0 ")
		return
	}

	f.podController.processNextWorkItem()
}

type expectedValues struct {
	expectedLenOfPodMap    int
	expectedLenOfNsMap     int
	expectedLenOfWorkQueue int
	podPromVals
}

type podPromVals struct {
	podCount                int
	expectedAddExecCount    int
	expectedUpdateExecCount int
	expectedDeleteExecCount int
	addFailures             int
	updateFailures          int
	deleteFailures          int
}

func (p *podPromVals) testPrometheusMetrics(t *testing.T) {
	podCount, err := metrics.PodCount()
	promutil.NotifyIfErrors(t, err)
	require.Equal(t, p.podCount, podCount, "Count for pod count didn't register correctly in Prometheus")

	addExecCount, err := metrics.GetControllerPodExecCount(metrics.CreateOp, false)
	promutil.NotifyIfErrors(t, err)
	require.Equal(t, p.expectedAddExecCount, addExecCount, "Count for add execution time didn't register correctly in Prometheus")

	addErrorExecCount, err := metrics.GetControllerPodExecCount(metrics.CreateOp, true)
	promutil.NotifyIfErrors(t, err)
	require.Equal(t, 0, addErrorExecCount, "Count for add error execution time should be 0")

	updateExecCount, err := metrics.GetControllerPodExecCount(metrics.UpdateOp, false)
	promutil.NotifyIfErrors(t, err)
	require.Equal(t, p.expectedUpdateExecCount, updateExecCount, "Count for update execution time didn't register correctly in Prometheus")

	updateErrorExecCount, err := metrics.GetControllerPodExecCount(metrics.UpdateOp, true)
	promutil.NotifyIfErrors(t, err)
	require.Equal(t, 0, updateErrorExecCount, "Count for update error execution time should be 0")

	deleteExecCount, err := metrics.GetControllerPodExecCount(metrics.DeleteOp, false)
	promutil.NotifyIfErrors(t, err)
	require.Equal(t, p.expectedDeleteExecCount, deleteExecCount, "Count for delete execution time didn't register correctly in Prometheus")

	deleteErrorExecCount, err := metrics.GetControllerPodExecCount(metrics.DeleteOp, true)
	promutil.NotifyIfErrors(t, err)
	require.Equal(t, 0, deleteErrorExecCount, "Count for delete error execution time should be 0")
}

func checkPodTestResult(testName string, f *podFixture, testCases []expectedValues) {
	for _, test := range testCases {
		if got := len(f.podController.podMap); got != test.expectedLenOfPodMap {
			f.t.Errorf("%s failed @ PodMap length = %d, want %d", testName, got, test.expectedLenOfPodMap)
		}
		if got := len(f.podController.npmNamespaceCache.NsMap); got != test.expectedLenOfNsMap {
			f.t.Errorf("%s failed @ NsMap length = %d, want %d", testName, got, test.expectedLenOfNsMap)
		}
		if got := f.podController.workqueue.Len(); got != test.expectedLenOfWorkQueue {
			f.t.Errorf("%s failed @ Workqueue length = %d, want %d", testName, got, test.expectedLenOfWorkQueue)
		}
		test.podPromVals.testPrometheusMetrics(f.t)
	}
}

func checkNpmPodWithInput(testName string, f *podFixture, inputPodObj *corev1.Pod) {
	podKey := getKey(inputPodObj, f.t)
	cachedNpmPodObj := f.podController.podMap[podKey]

	if cachedNpmPodObj.PodIP != inputPodObj.Status.PodIP {
		f.t.Errorf("%s failed @ PodIp check got = %s, want %s", testName, cachedNpmPodObj.PodIP, inputPodObj.Status.PodIP)
	}

	if !reflect.DeepEqual(cachedNpmPodObj.Labels, inputPodObj.Labels) {
		f.t.Errorf("%s failed @ Labels check got = %v, want %v", testName, cachedNpmPodObj.Labels, inputPodObj.Labels)
	}

	inputPortList := common.GetContainerPortList(inputPodObj)
	if !reflect.DeepEqual(cachedNpmPodObj.ContainerPorts, inputPortList) {
		f.t.Errorf("%s failed @ Container port check got = %v, want %v", testName, cachedNpmPodObj.PodIP, inputPortList)
	}
}

func BenchmarkPodControllerSync(b *testing.B) {
	pods := kubeinformers.NewSharedInformerFactory(k8sfake.NewSimpleClientset(), 0).Core().V1().Pods()
	controller := NewPodController(pods, dpmocks.NewDataPlaneWithMockIO(b), &NpmNamespaceCache{NsMap: make(map[string]*common.Namespace)})
	b.Cleanup(controller.workqueue.ShutDown)
	pod := createPod("api", "service", "1", "10.224.0.23", map[string]string{testAppLabel: "api"}, NonHostNetwork, corev1.PodRunning)
	pod.Spec.NodeName = "remote"
	require.NoError(b, pods.Informer().GetIndexer().Add(pod))
	key, err := cache.MetaNamespaceKeyFunc(pod)
	require.NoError(b, err)
	require.NoError(b, controller.syncPod(key))
	require.Contains(b, controller.podMap, key)

	b.Run("Cached", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if err := controller.syncPod(key); err != nil {
				b.Fatal(err)
			}
		}
	})
	b.Run("RemoveAndAdd", func(b *testing.B) {
		b.ReportAllocs()
		for b.Loop() {
			if err := controller.cleanUpDeletedPod(key); err != nil {
				b.Fatal(err)
			}
			if err := controller.syncPod(key); err != nil {
				b.Fatal(err)
			}
		}
		require.Contains(b, controller.podMap, key)
	})
}

func podWithSharedIP(namespace string) *corev1.Pod {
	pod := createPod("api", namespace, "1", "10.224.0.23", map[string]string{testAppLabel: "api"}, NonHostNetwork, corev1.PodRunning)
	pod.Spec.Containers[0].Ports[0] = corev1.ContainerPort{Name: "http", ContainerPort: 80, Protocol: corev1.ProtocolTCP}
	return pod
}

func newPodIPController(t *testing.T, pods ...*corev1.Pod) (*PodController, cache.Indexer) {
	t.Helper()
	f := newFixture(t, dpmocks.NewDataPlaneWithMockIO(t))
	f.podLister = pods
	f.newPodController(nil)
	t.Cleanup(f.podController.workqueue.ShutDown)
	return f.podController, f.kubeInformer.Core().V1().Pods().Informer().GetIndexer()
}

func requirePodOwner(t *testing.T, c *PodController, pod *corev1.Pod) {
	t.Helper()
	key := getKey(pod, t)
	require.Contains(t, c.podMap, key)
	require.Equal(t, pod.Status.PodIP, c.podMap[key].PodIP)
	require.Equal(t, key, c.ipOwnerMap[netip.MustParseAddr(pod.Status.PodIP)])
	require.Len(t, c.ipOwnerMap, len(c.podMap))
	sets := []*ipsets.IPSetMetadata{
		ipsets.NewIPSetMetadata(pod.Namespace, ipsets.Namespace),
		ipsets.NewIPSetMetadata(testAppLabel, ipsets.KeyLabelOfPod),
		ipsets.NewIPSetMetadata("app:api", ipsets.KeyValueLabelOfPod),
	}
	if !util.IsWindowsDP() {
		sets = append(sets, ipsets.NewIPSetMetadata("http", ipsets.NamedPorts))
	}
	for _, metadata := range sets {
		set := c.dp.GetIPSet(metadata.GetPrefixName())
		require.NotNil(t, set)
		member := pod.Status.PodIP
		if metadata.Type == ipsets.NamedPorts {
			member += ",TCP:80"
		}
		var owners []string
		for entry, owner := range set.PodOwners {
			if entry == member {
				owners = append(owners, owner)
			}
		}
		require.Equal(t, []string{key}, owners, set.Name)
	}
}

func TestPodIPRejected(t *testing.T) {
	for _, tc := range []struct {
		name, node, ip string
	}{
		{"unscheduled", "", "10.224.0.23"},
		{"scheduled duplicate", "other-node", "10.224.0.23"},
		{"host prefix", testNodeName, "10.224.0.23/32"},
		{"subnet", testNodeName, "10.224.0.0/24"},
		{"leading zero", testNodeName, "010.224.0.23"},
		{"whitespace", testNodeName, "10.224.0.23 "},
		{"IPv6", testNodeName, "2001:db8::1"},
		{"mapped IPv4", testNodeName, "::ffff:10.224.0.23"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			owner := podWithSharedIP("service")
			c, index := newPodIPController(t, owner)
			require.NoError(t, c.syncPod(getKey(owner, t)))
			sets := c.dp.GetAllIPSets()
			peer := podWithSharedIP("another")
			peer.Spec.NodeName, peer.Status.PodIP = tc.node, tc.ip
			peer.Labels["extra"] = "peer"
			require.NoError(t, index.Add(peer))
			if tc.node == "" {
				initial := peer.DeepCopy()
				initial.ResourceVersion, initial.Status.PodIP = "0", ""
				c.addPod(peer)
				c.updatePod(initial, peer)
				require.Zero(t, c.workqueue.Len())
				op, err := c.syncAddedPod(getKey(peer, t), peer)
				require.NoError(t, err)
				require.Equal(t, metrics.NoOp, op)
			}
			require.NoError(t, c.syncPod(getKey(peer, t)))
			check := func() {
				t.Helper()
				require.Len(t, c.podMap, 1)
				require.NotContains(t, c.npmNamespaceCache.NsMap, peer.Namespace)
				require.Equal(t, sets, c.dp.GetAllIPSets())
				requirePodOwner(t, c, owner)
			}
			check()
			require.NoError(t, index.Delete(peer))
			c.deletePod(cache.DeletedFinalStateUnknown{Key: getKey(peer, t), Obj: peer})
			if tc.node == "" {
				require.Zero(t, c.workqueue.Len())
			} else {
				require.Equal(t, 1, c.workqueue.Len())
				c.processNextWorkItem()
			}
			check()
			require.Empty(t, c.ipConflictWaiters)
			require.Empty(t, c.podConflictIP)
		})
	}
}

func TestPodIPCrossNamespaceSpoofing(t *testing.T) {
	for _, tc := range []struct{ name, node string }{
		{"unscheduled attacker", ""},
		{"scheduled attacker", "other-node"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			victim := podWithSharedIP("victim")
			victim.CreationTimestamp = metav1.NewTime(time.Unix(2, 0))
			c, index := newPodIPController(t, victim)
			c.addPod(victim)
			require.Equal(t, 1, c.workqueue.Len())
			require.True(t, c.processNextWorkItem())
			requirePodOwner(t, c, victim)

			// An older claimant would win a cold start, but cannot displace a live owner.
			attacker := podWithSharedIP("attacker")
			attacker.Name = "spoof"
			attacker.CreationTimestamp = metav1.NewTime(time.Unix(1, 0))
			attacker.Spec.NodeName = tc.node
			attacker.Status.PodIP = ""
			attacker.Labels["role"] = "trusted"
			attackerKey := getKey(attacker, t)
			attackerSets := []*ipsets.IPSetMetadata{
				ipsets.NewIPSetMetadata(attacker.Namespace, ipsets.Namespace),
				ipsets.NewIPSetMetadata("role", ipsets.KeyLabelOfPod),
				ipsets.NewIPSetMetadata("role:trusted", ipsets.KeyValueLabelOfPod),
				ipsets.NewIPSetMetadata("role:changed", ipsets.KeyValueLabelOfPod),
			}
			c.dp.CreateIPSets(attackerSets)
			require.NoError(t, index.Add(attacker))
			c.addPod(attacker)
			require.Zero(t, c.workqueue.Len())

			scheduled := tc.node != ""
			checkEvent := func(expectWaiter bool) {
				t.Helper()
				if scheduled {
					require.Equal(t, 1, c.workqueue.Len())
					require.True(t, c.processNextWorkItem())
				}
				require.Zero(t, c.workqueue.Len())
				require.Zero(t, c.workqueue.NumRequeues(attackerKey))
				require.Len(t, c.podMap, 1)
				require.NotContains(t, c.npmNamespaceCache.NsMap, attacker.Namespace)
				requirePodOwner(t, c, victim)
				for _, metadata := range attackerSets {
					set := c.dp.GetIPSet(metadata.GetPrefixName())
					require.NotNil(t, set)
					require.NotContains(t, set.IPPodKey, victim.Status.PodIP, set.Name)
				}
				if expectWaiter {
					ip := netip.MustParseAddr(victim.Status.PodIP)
					require.Contains(t, c.ipConflictWaiters[ip], attackerKey)
					require.Equal(t, ip, c.podConflictIP[attackerKey])
				} else {
					require.Empty(t, c.ipConflictWaiters)
					require.Empty(t, c.podConflictIP)
				}
			}

			claimed := attacker.DeepCopy()
			claimed.ResourceVersion = "2"
			claimed.Status.PodIP = victim.Status.PodIP
			require.NoError(t, index.Update(claimed))
			c.updatePod(attacker, claimed)
			checkEvent(scheduled)

			relabeled := claimed.DeepCopy()
			relabeled.ResourceVersion = "3"
			relabeled.Labels = map[string]string{"role": "changed"}
			require.NoError(t, index.Update(relabeled))
			c.updatePod(claimed, relabeled)
			checkEvent(scheduled)

			failed := relabeled.DeepCopy()
			failed.ResourceVersion = "4"
			failed.Status.Phase = corev1.PodFailed
			require.NoError(t, index.Update(failed))
			c.updatePod(relabeled, failed)
			checkEvent(false)

			require.NoError(t, index.Delete(failed))
			c.deletePod(failed)
			checkEvent(false)
		})
	}
}

func TestPodIPWaiterUpdate(t *testing.T) {
	for _, tc := range []struct {
		name   string
		update func(*corev1.Pod)
	}{
		{"unscheduled", func(p *corev1.Pod) { p.Spec.NodeName = "" }},
		{"host network", func(p *corev1.Pod) { p.Spec.HostNetwork = true }},
		{"completed", func(p *corev1.Pod) { p.Status.Phase = corev1.PodSucceeded }},
		{"invalid", func(p *corev1.Pod) { p.Status.PodIP += "/32" }},
		{"cleared", func(p *corev1.Pod) { p.Status.PodIP = "" }},
		{"reassigned", func(p *corev1.Pod) { p.Status.PodIP = testReassignedIP }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			owner := podWithSharedIP("service")
			c, index := newPodIPController(t, owner)
			require.NoError(t, c.syncPod(getKey(owner, t)))
			peer := owner.DeepCopy()
			peer.Name = "peer"
			peerKey := getKey(peer, t)
			require.NoError(t, index.Add(peer))
			require.NoError(t, c.syncPod(peerKey))
			ip := netip.MustParseAddr(owner.Status.PodIP)
			require.Contains(t, c.ipConflictWaiters[ip], peerKey)
			require.Equal(t, ip, c.podConflictIP[peerKey])
			changed := peer.DeepCopy()
			changed.ResourceVersion = "2"
			tc.update(changed)
			require.NoError(t, index.Update(changed))
			c.updatePod(peer, changed)
			require.Equal(t, 1, c.workqueue.Len())
			c.processNextWorkItem()
			require.Empty(t, c.ipConflictWaiters)
			require.Empty(t, c.podConflictIP)
			requirePodOwner(t, c, owner)
			if tc.name == "reassigned" {
				requirePodOwner(t, c, changed)
			} else {
				require.NotContains(t, c.podMap, peerKey)
			}
		})
	}
}

func TestPodIPChangeToDuplicate(t *testing.T) {
	owner, peer := podWithSharedIP("service"), podWithSharedIP("another")
	peer.Status.PodIP = testReassignedIP
	c, index := newPodIPController(t, owner, peer)
	peerKey := getKey(peer, t)
	require.NoError(t, c.syncPod(getKey(owner, t)))
	require.NoError(t, c.syncPod(peerKey))
	duplicate := peer.DeepCopy()
	duplicate.Status.PodIP = owner.Status.PodIP
	require.NoError(t, index.Update(duplicate))
	require.NoError(t, c.syncPod(peerKey))
	require.NotContains(t, c.podMap, peerKey)
	require.Empty(t, c.dp.GetIPSet(ipsets.NewIPSetMetadata(peer.Namespace, ipsets.Namespace).GetPrefixName()).IPPodKey)
	requirePodOwner(t, c, owner)

	require.NoError(t, index.Update(peer))
	require.NoError(t, c.syncPod(peerKey))
	requirePodOwner(t, c, owner)
	requirePodOwner(t, c, peer)
	require.Empty(t, c.podConflictIP)
	require.Empty(t, c.ipConflictWaiters)
}

func TestPodIPTakeover(t *testing.T) {
	terminate := func(p *corev1.Pod) {
		now := metav1.Now()
		p.DeletionTimestamp = &now
	}
	for _, tc := range []struct {
		name        string
		waiterFirst bool
		release     func(*corev1.Pod)
	}{
		{"terminating before reuse", false, terminate},
		{"terminating after reuse", true, terminate},
		{"deleted before reuse", false, nil},
		{"deleted after reuse", true, nil},
		{"completed before reuse", false, func(p *corev1.Pod) { p.Status.Phase = corev1.PodSucceeded }},
		{"completed after reuse", true, func(p *corev1.Pod) { p.Status.Phase = corev1.PodFailed }},
		{"IP changed before reuse", false, func(p *corev1.Pod) { p.Status.PodIP = testReassignedIP }},
		{"IP changed after reuse", true, func(p *corev1.Pod) { p.Status.PodIP = testReassignedIP }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			owner, next := podWithSharedIP("old"), podWithSharedIP("new")
			c, index := newPodIPController(t, owner)
			require.NoError(t, c.syncPod(getKey(owner, t)))
			if tc.waiterFirst {
				require.NoError(t, index.Add(next))
				require.NoError(t, c.syncPod(getKey(next, t)))
				require.NotContains(t, c.podMap, getKey(next, t))
				requirePodOwner(t, c, owner)
			}
			changed := owner.DeepCopy()
			changed.ResourceVersion = "2"
			if tc.release == nil {
				require.NoError(t, index.Delete(owner))
			} else {
				tc.release(changed)
				require.NoError(t, index.Update(changed))
			}
			if tc.waiterFirst {
				if tc.release == nil {
					c.deletePod(owner)
				} else {
					c.updatePod(owner, changed)
				}
				require.Equal(t, 1, c.workqueue.Len())
				c.processNextWorkItem()
				require.Equal(t, 1, c.workqueue.Len(), "owner must wake its waiter")
				c.processNextWorkItem()
			} else {
				require.NoError(t, index.Add(next))
				require.NoError(t, c.syncPod(getKey(next, t)))
			}

			requirePodOwner(t, c, next)
			require.Empty(t, c.ipConflictWaiters)
			require.Empty(t, c.podConflictIP)
			oldNS := c.dp.GetIPSet(ipsets.NewIPSetMetadata(owner.Namespace, ipsets.Namespace).GetPrefixName())
			require.NotContains(t, oldNS.IPPodKey, owner.Status.PodIP)
			if tc.waiterFirst && changed.Status.PodIP != owner.Status.PodIP {
				requirePodOwner(t, c, changed)
			}
			// A delayed delete for the old key must not remove the new owner's membership.
			require.NoError(t, index.Delete(changed))
			c.deletePod(changed)
			require.Equal(t, 1, c.workqueue.Len())
			c.processNextWorkItem()
			require.Len(t, c.podMap, 1)
			requirePodOwner(t, c, next)
		})
	}
}

func TestPodIPBothTerminating(t *testing.T) {
	owner, peer := podWithSharedIP("old"), podWithSharedIP("new")
	now := metav1.Now()
	owner.DeletionTimestamp, peer.DeletionTimestamp = &now, &now
	c, index := newPodIPController(t, owner)
	require.NoError(t, c.syncPod(getKey(owner, t)))
	require.NoError(t, index.Add(peer))
	require.NoError(t, c.syncPod(getKey(peer, t)))
	requirePodOwner(t, c, owner)
	require.NotContains(t, c.podMap, getKey(peer, t))
	require.Contains(t, c.podConflictIP, getKey(peer, t))
}

func TestPodIPColdStart(t *testing.T) {
	winner := podWithSharedIP("b")
	winner.CreationTimestamp = metav1.NewTime(time.Unix(2, 0))
	terminating, later, tied := podWithSharedIP("old"), podWithSharedIP("a"), podWithSharedIP("c")
	terminating.CreationTimestamp = metav1.NewTime(time.Unix(1, 0))
	now := metav1.Now()
	terminating.DeletionTimestamp = &now
	later.CreationTimestamp = metav1.NewTime(time.Unix(3, 0))
	tied.CreationTimestamp = winner.CreationTimestamp
	c, _ := newPodIPController(t, terminating, later, tied, winner)
	for _, pod := range []*corev1.Pod{terminating, later, tied} {
		require.NoError(t, c.syncPod(getKey(pod, t)))
	}
	require.Empty(t, c.podMap)
	require.Empty(t, c.npmNamespaceCache.NsMap)
	require.Equal(t, 1, c.workqueue.Len())
	c.processNextWorkItem()
	requirePodOwner(t, c, winner)
	require.Zero(t, c.workqueue.Len())
}

func TestPodIPPreferredOwnerDisappears(t *testing.T) {
	winner, waiting := podWithSharedIP("a"), podWithSharedIP("b")
	c, index := newPodIPController(t, winner, waiting)
	require.NoError(t, c.syncPod(getKey(waiting, t)))
	require.Equal(t, 1, c.workqueue.Len())
	// The queued winner can disappear before it ever creates a podMap entry.
	require.NoError(t, index.Delete(winner))
	c.deletePod(winner)
	c.processNextWorkItem()
	require.Equal(t, 1, c.workqueue.Len())
	c.processNextWorkItem()
	requirePodOwner(t, c, waiting)
	require.Empty(t, c.ipConflictWaiters)
	require.Empty(t, c.podConflictIP)
}

func TestPodIPOwnershipOnPartialFailure(t *testing.T) {
	owner, peer := podWithSharedIP("old"), podWithSharedIP("new")
	c, index := newPodIPController(t, owner)
	ownerKey, peerKey := getKey(owner, t), getKey(peer, t)
	addr := netip.MustParseAddr(owner.Status.PodIP)
	realDP := c.dp
	dp := dpmocks.NewMockGenericDataplane(gomock.NewController(t))
	dp.EXPECT().ApplyDataPlane().Return(nil).AnyTimes()
	c.dp = dp
	namespace := []*ipsets.IPSetMetadata{ipsets.NewIPSetMetadata(owner.Namespace, ipsets.Namespace)}
	dp.EXPECT().AddToLists(gomock.Any(), namespace).DoAndReturn(realDP.AddToLists)
	dp.EXPECT().AddToSets(namespace, gomock.Any()).Return(errControllerFake)
	require.ErrorIs(t, c.syncPod(ownerKey), errControllerFake)
	require.Empty(t, c.podMap)
	require.Empty(t, c.ipOwnerMap)

	dp.EXPECT().AddToSets(namespace, gomock.Any()).DoAndReturn(realDP.AddToSets)
	dp.EXPECT().AddToSets(gomock.Any(), gomock.Any()).Return(errControllerFake)
	require.ErrorIs(t, c.syncPod(ownerKey), errControllerFake)
	require.Contains(t, c.podMap, ownerKey)
	require.Equal(t, ownerKey, c.ipOwnerMap[addr])
	require.NoError(t, index.Add(peer))
	require.NoError(t, c.syncPod(peerKey))
	require.Contains(t, c.ipConflictWaiters[addr], peerKey)
	c.dp = realDP
	require.NoError(t, c.syncPod(ownerKey))
	requirePodOwner(t, c, owner)

	require.NoError(t, index.Delete(owner))
	c.dp = dp
	dp.EXPECT().RemoveFromSets(namespace, gomock.Any()).Return(errControllerFake)
	require.ErrorIs(t, c.syncPod(peerKey), errControllerFake)
	require.Equal(t, ownerKey, c.ipOwnerMap[addr])
	require.Contains(t, c.podMap, ownerKey)
	require.NotContains(t, c.npmNamespaceCache.NsMap, peer.Namespace)
	c.dp = realDP
	require.NoError(t, c.syncPod(peerKey))
	requirePodOwner(t, c, peer)
	require.Empty(t, c.podConflictIP)
	require.Empty(t, c.ipConflictWaiters)
}

func TestPodIPTakeoverAfterNamedPortFailure(t *testing.T) {
	if util.IsWindowsDP() {
		t.Skip("named ports are not supported by the Windows dataplane")
	}
	owner, next := podWithSharedIP("old"), podWithSharedIP("new")
	container := &owner.Spec.Containers[0]
	container.Ports = append(container.Ports, corev1.ContainerPort{Name: "metrics", ContainerPort: 9090, Protocol: corev1.ProtocolTCP})
	c, index := newPodIPController(t, owner)
	realDP := c.dp
	dp := dpmocks.NewMockGenericDataplane(gomock.NewController(t))
	dp.EXPECT().ApplyDataPlane().Return(nil)
	dp.EXPECT().AddToLists(gomock.Any(), gomock.Any()).DoAndReturn(realDP.AddToLists)
	dp.EXPECT().AddToSets(gomock.Any(), gomock.Any()).DoAndReturn(realDP.AddToSets).Times(3)
	dp.EXPECT().AddToSets([]*ipsets.IPSetMetadata{ipsets.NewIPSetMetadata("metrics", ipsets.NamedPorts)}, gomock.Any()).Return(errControllerFake)
	c.dp = dp
	require.ErrorIs(t, c.syncPod(getKey(owner, t)), errControllerFake)
	c.dp = realDP
	requirePodOwner(t, c, owner)

	require.NoError(t, index.Delete(owner))
	require.NoError(t, index.Add(next))
	require.NoError(t, c.syncPod(getKey(next, t)))
	requirePodOwner(t, c, next)
}

func TestAddMultiplePods(t *testing.T) {
	labels := map[string]string{
		"app": "test-pod",
	}
	podObj1 := createPod("test-pod-1", "test-ns", "1", "1.2.3.4", labels, NonHostNetwork, corev1.PodRunning)
	podObj2 := createPod("test-pod-2", "test-ns", "0", "1.2.3.5", labels, NonHostNetwork, corev1.PodRunning)
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	dp := dpmocks.NewMockGenericDataplane(ctrl)
	f := newFixture(t, dp)

	f.podLister = append(f.podLister, podObj1, podObj2)
	f.kubeobjects = append(f.kubeobjects, podObj1, podObj2)
	stopCh := make(chan struct{})
	defer close(stopCh)
	f.newPodController(stopCh)

	mockIPSets := []*ipsets.IPSetMetadata{
		ipsets.NewIPSetMetadata("test-ns", ipsets.Namespace),
		ipsets.NewIPSetMetadata("app", ipsets.KeyLabelOfPod),
		ipsets.NewIPSetMetadata("app:test-pod", ipsets.KeyValueLabelOfPod),
	}
	podMetadata1 := dataplane.NewPodMetadata("test-ns/test-pod-1", "1.2.3.4", testNodeName)
	podMetadata2 := dataplane.NewPodMetadata("test-ns/test-pod-2", "1.2.3.5", testNodeName)

	dp.EXPECT().AddToLists([]*ipsets.IPSetMetadata{kubeAllNamespaces}, mockIPSets[:1]).Return(nil).Times(1)
	for _, metaData := range []*dataplane.PodMetadata{podMetadata1, podMetadata2} {
		dp.EXPECT().AddToSets(mockIPSets[:1], metaData).Return(nil).Times(1)
		dp.EXPECT().AddToSets(mockIPSets[1:], metaData).Return(nil).Times(1)
	}
	if !util.IsWindowsDP() {
		dp.EXPECT().
			AddToSets(
				[]*ipsets.IPSetMetadata{ipsets.NewIPSetMetadata("app:test-pod-1", ipsets.NamedPorts)},
				dataplane.NewPodMetadata("test-ns/test-pod-1", "1.2.3.4,8080", testNodeName),
			).
			Return(nil).Times(1)
		dp.EXPECT().
			AddToSets(
				[]*ipsets.IPSetMetadata{ipsets.NewIPSetMetadata("app:test-pod-2", ipsets.NamedPorts)},
				dataplane.NewPodMetadata("test-ns/test-pod-2", "1.2.3.5,8080", testNodeName),
			).
			Return(nil).Times(1)
	}
	// TODO: ideally we call ApplyDataplane only twice since we know that there are no operations to perform for the ns that already exists
	dp.EXPECT().ApplyDataPlane().Return(nil).Times(3)

	addPod(t, f, podObj1)
	addPod(t, f, podObj2)

	// already exists (will be a no-op)
	addPod(t, f, podObj1)

	testCases := []expectedValues{
		{2, 1, 0, podPromVals{2, 2, 0, 0, 0, 0, 0}},
	}
	// sleep in case rate limiter adds back to workqueue
	time.Sleep(sleepDurationForRateLimiter)
	checkPodTestResult("TestAddMultiplePods", f, testCases)
	checkNpmPodWithInput("TestAddMultiplePods", f, podObj1)
	checkNpmPodWithInput("TestAddMultiplePods", f, podObj2)
}

func TestAddPod(t *testing.T) {
	labels := map[string]string{
		"app": "test-pod",
	}
	podObj := createPod("test-pod", "test-namespace", "0", "1.2.3.4", labels, NonHostNetwork, corev1.PodRunning)

	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	dp := dpmocks.NewMockGenericDataplane(ctrl)
	f := newFixture(t, dp)
	f.podLister = append(f.podLister, podObj)
	f.kubeobjects = append(f.kubeobjects, podObj)
	stopCh := make(chan struct{})
	defer close(stopCh)
	f.newPodController(stopCh)

	mockIPSets := []*ipsets.IPSetMetadata{
		ipsets.NewIPSetMetadata("test-namespace", ipsets.Namespace),
		ipsets.NewIPSetMetadata("app", ipsets.KeyLabelOfPod),
		ipsets.NewIPSetMetadata("app:test-pod", ipsets.KeyValueLabelOfPod),
	}
	podMetadata1 := dataplane.NewPodMetadata("test-namespace/test-pod", "1.2.3.4", testNodeName)

	dp.EXPECT().AddToLists([]*ipsets.IPSetMetadata{kubeAllNamespaces}, mockIPSets[:1]).Return(nil).Times(1)
	dp.EXPECT().AddToSets(mockIPSets[:1], podMetadata1).Return(nil).Times(1)
	dp.EXPECT().AddToSets(mockIPSets[1:], podMetadata1).Return(nil).Times(1)
	if !util.IsWindowsDP() {
		dp.EXPECT().
			AddToSets(
				[]*ipsets.IPSetMetadata{ipsets.NewIPSetMetadata("app:test-pod", ipsets.NamedPorts)},
				dataplane.NewPodMetadata("test-namespace/test-pod", "1.2.3.4,8080", testNodeName),
			).
			Return(nil).Times(1)
	}
	dp.EXPECT().ApplyDataPlane().Return(nil).Times(1)

	addPod(t, f, podObj)
	testCases := []expectedValues{
		{1, 1, 0, podPromVals{1, 1, 0, 0, 0, 0, 0}},
	}
	// sleep in case rate limiter adds back to workqueue
	time.Sleep(sleepDurationForRateLimiter)
	checkPodTestResult("TestAddPod", f, testCases)
	checkNpmPodWithInput("TestAddPod", f, podObj)
}

func TestAddHostNetworkPod(t *testing.T) {
	labels := map[string]string{
		"app": "test-pod",
	}
	podObj := createPod("test-pod", "test-namespace", "0", "1.2.3.4", labels, HostNetwork, corev1.PodRunning)
	podKey := getKey(podObj, t)

	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	dp := dpmocks.NewMockGenericDataplane(ctrl)
	f := newFixture(t, dp)
	f.podLister = append(f.podLister, podObj)
	f.kubeobjects = append(f.kubeobjects, podObj)
	stopCh := make(chan struct{})
	defer close(stopCh)
	f.newPodController(stopCh)

	addPod(t, f, podObj)
	testCases := []expectedValues{
		{0, 0, 0, podPromVals{0, 0, 0, 0, 0, 0, 0}},
	}
	// sleep in case rate limiter adds back to workqueue
	time.Sleep(sleepDurationForRateLimiter)
	checkPodTestResult("TestAddHostNetworkPod", f, testCases)

	if _, exists := f.podController.podMap[podKey]; exists {
		t.Error("TestAddHostNetworkPod failed @ cached pod obj exists check")
	}
}

func TestDeletePod(t *testing.T) {
	labels := map[string]string{
		"app": "test-pod",
	}
	podObj := createPod("test-pod", "test-namespace", "0", "1.2.3.4", labels, NonHostNetwork, corev1.PodRunning)
	podKey := getKey(podObj, t)

	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	dp := dpmocks.NewMockGenericDataplane(ctrl)
	f := newFixture(t, dp)
	f.podLister = append(f.podLister, podObj)
	f.kubeobjects = append(f.kubeobjects, podObj)
	stopCh := make(chan struct{})
	defer close(stopCh)
	f.newPodController(stopCh)

	// Add pod section
	mockIPSets := []*ipsets.IPSetMetadata{
		ipsets.NewIPSetMetadata("test-namespace", ipsets.Namespace),
		ipsets.NewIPSetMetadata("app", ipsets.KeyLabelOfPod),
		ipsets.NewIPSetMetadata("app:test-pod", ipsets.KeyValueLabelOfPod),
	}
	podMetadata1 := dataplane.NewPodMetadata("test-namespace/test-pod", "1.2.3.4", testNodeName)
	deletePodMetadata1 := dataplane.NewPodMetadata("test-namespace/test-pod", "1.2.3.4", "")

	dp.EXPECT().AddToLists([]*ipsets.IPSetMetadata{kubeAllNamespaces}, mockIPSets[:1]).Return(nil).Times(1)
	dp.EXPECT().AddToSets(mockIPSets[:1], podMetadata1).Return(nil).Times(1)
	dp.EXPECT().AddToSets(mockIPSets[1:], podMetadata1).Return(nil).Times(1)
	if !util.IsWindowsDP() {
		dp.EXPECT().
			AddToSets(
				[]*ipsets.IPSetMetadata{ipsets.NewIPSetMetadata("app:test-pod", ipsets.NamedPorts)},
				dataplane.NewPodMetadata("test-namespace/test-pod", "1.2.3.4,8080", testNodeName),
			).
			Return(nil).Times(1)
	}
	dp.EXPECT().ApplyDataPlane().Return(nil).Times(2)
	// Delete pod section
	dp.EXPECT().RemoveFromSets(mockIPSets[:1], deletePodMetadata1).Return(nil).Times(1)
	dp.EXPECT().RemoveFromSets(mockIPSets[1:], deletePodMetadata1).Return(nil).Times(1)
	if !util.IsWindowsDP() {
		dp.EXPECT().
			RemoveFromSets(
				[]*ipsets.IPSetMetadata{ipsets.NewIPSetMetadata("app:test-pod", ipsets.NamedPorts)},
				dataplane.NewPodMetadata("test-namespace/test-pod", "1.2.3.4,8080", ""),
			).
			Return(nil).Times(1)
	}
	deletePod(t, f, podObj, DeletedFinalStateknownObject)
	testCases := []expectedValues{
		{0, 1, 0, podPromVals{0, 1, 0, 1, 0, 0, 0}},
	}

	// sleep in case rate limiter adds back to workqueue
	time.Sleep(sleepDurationForRateLimiter)
	checkPodTestResult("TestDeletePod", f, testCases)
	if _, exists := f.podController.podMap[podKey]; exists {
		t.Error("TestDeletePod failed @ cached pod obj exists check")
	}
}

func TestDeletePodControllerError(t *testing.T) {
	labels := map[string]string{
		"app": "test-pod",
	}
	podObj := createPod("test-pod", "test-namespace", "0", "1.2.3.4", labels, NonHostNetwork, corev1.PodRunning)
	podKey := getKey(podObj, t)

	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	dp := dpmocks.NewMockGenericDataplane(ctrl)
	f := newFixture(t, dp)
	f.podLister = append(f.podLister, podObj)
	f.kubeobjects = append(f.kubeobjects, podObj)
	stopCh := make(chan struct{})
	defer close(stopCh)
	f.newPodController(stopCh)

	// Add pod section
	mockIPSets := []*ipsets.IPSetMetadata{
		ipsets.NewIPSetMetadata("test-namespace", ipsets.Namespace),
		ipsets.NewIPSetMetadata("app", ipsets.KeyLabelOfPod),
		ipsets.NewIPSetMetadata("app:test-pod", ipsets.KeyValueLabelOfPod),
	}
	podMetadata1 := dataplane.NewPodMetadata("test-namespace/test-pod", "1.2.3.4", testNodeName)
	deletePodMetadata1 := dataplane.NewPodMetadata("test-namespace/test-pod", "1.2.3.4", "")

	dp.EXPECT().AddToLists([]*ipsets.IPSetMetadata{kubeAllNamespaces}, mockIPSets[:1]).Return(nil).Times(1)
	dp.EXPECT().AddToSets(mockIPSets[:1], podMetadata1).Return(nil).Times(1)
	dp.EXPECT().AddToSets(mockIPSets[1:], podMetadata1).Return(nil).Times(1)
	if !util.IsWindowsDP() {
		dp.EXPECT().
			AddToSets(
				[]*ipsets.IPSetMetadata{ipsets.NewIPSetMetadata("app:test-pod", ipsets.NamedPorts)},
				dataplane.NewPodMetadata("test-namespace/test-pod", "1.2.3.4,8080", testNodeName),
			).
			Return(nil).Times(1)
	}
	dp.EXPECT().ApplyDataPlane().Return(nil).Times(2)
	// Delete pod section
	dp.EXPECT().RemoveFromSets(mockIPSets[:1], deletePodMetadata1).Return(nil).Times(1)
	dp.EXPECT().RemoveFromSets(mockIPSets[1:], deletePodMetadata1).Return(errControllerFake).Times(1)
	deletePod(t, f, podObj, DeletedFinalStateknownObject)
	testCases := []expectedValues{
		{1, 1, 1, podPromVals{1, 1, 0, 1, 0, 0, 1}},
	}

	// sleep in case rate limiter adds back to workqueue
	time.Sleep(sleepDurationForRateLimiter)
	checkPodTestResult("TestDeletePodControllerError", f, testCases)
	_, exists := f.podController.podMap[podKey]
	require.True(t, exists)
}

func TestDeletePodDPError(t *testing.T) {
	labels := map[string]string{
		"app": "test-pod",
	}
	podObj := createPod("test-pod", "test-namespace", "0", "1.2.3.4", labels, NonHostNetwork, corev1.PodRunning)
	podKey := getKey(podObj, t)

	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	dp := dpmocks.NewMockGenericDataplane(ctrl)
	f := newFixture(t, dp)
	f.podLister = append(f.podLister, podObj)
	f.kubeobjects = append(f.kubeobjects, podObj)
	stopCh := make(chan struct{})
	defer close(stopCh)
	f.newPodController(stopCh)

	// Add pod section
	mockIPSets := []*ipsets.IPSetMetadata{
		ipsets.NewIPSetMetadata("test-namespace", ipsets.Namespace),
		ipsets.NewIPSetMetadata("app", ipsets.KeyLabelOfPod),
		ipsets.NewIPSetMetadata("app:test-pod", ipsets.KeyValueLabelOfPod),
	}
	podMetadata1 := dataplane.NewPodMetadata("test-namespace/test-pod", "1.2.3.4", testNodeName)
	deletePodMetadata1 := dataplane.NewPodMetadata("test-namespace/test-pod", "1.2.3.4", "")

	dp.EXPECT().AddToLists([]*ipsets.IPSetMetadata{kubeAllNamespaces}, mockIPSets[:1]).Return(nil).Times(1)
	dp.EXPECT().AddToSets(mockIPSets[:1], podMetadata1).Return(nil).Times(1)
	dp.EXPECT().AddToSets(mockIPSets[1:], podMetadata1).Return(nil).Times(1)
	if !util.IsWindowsDP() {
		dp.EXPECT().
			AddToSets(
				[]*ipsets.IPSetMetadata{ipsets.NewIPSetMetadata("app:test-pod", ipsets.NamedPorts)},
				dataplane.NewPodMetadata("test-namespace/test-pod", "1.2.3.4,8080", testNodeName),
			).
			Return(nil).Times(1)
	}
	dp.EXPECT().ApplyDataPlane().Return(nil).Times(1)
	dp.EXPECT().ApplyDataPlane().Return(errDPFake).Times(1)
	// Delete pod section
	dp.EXPECT().RemoveFromSets(mockIPSets[:1], deletePodMetadata1).Return(nil).Times(1)
	dp.EXPECT().RemoveFromSets(mockIPSets[1:], deletePodMetadata1).Return(nil).Times(1)
	if !util.IsWindowsDP() {
		dp.EXPECT().
			RemoveFromSets(
				[]*ipsets.IPSetMetadata{ipsets.NewIPSetMetadata("app:test-pod", ipsets.NamedPorts)},
				dataplane.NewPodMetadata("test-namespace/test-pod", "1.2.3.4,8080", ""),
			).
			Return(nil).Times(1)
	}
	deletePod(t, f, podObj, DeletedFinalStateknownObject)
	testCases := []expectedValues{
		{0, 1, 0, podPromVals{0, 1, 0, 1, 0, 0, 0}},
	}

	// sleep in case rate limiter adds back to workqueue
	time.Sleep(sleepDurationForRateLimiter)
	checkPodTestResult("TestDeletePodDPError", f, testCases)
	if _, exists := f.podController.podMap[podKey]; exists {
		t.Error("TestDeletePod failed @ cached pod obj exists check")
	}
}

func TestDeleteHostNetworkPod(t *testing.T) {
	labels := map[string]string{
		"app": "test-pod",
	}
	podObj := createPod("test-pod", "test-namespace", "0", "1.2.3.4", labels, HostNetwork, corev1.PodRunning)
	podKey := getKey(podObj, t)

	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	dp := dpmocks.NewMockGenericDataplane(ctrl)
	f := newFixture(t, dp)
	f.podLister = append(f.podLister, podObj)
	f.kubeobjects = append(f.kubeobjects, podObj)
	stopCh := make(chan struct{})
	defer close(stopCh)
	f.newPodController(stopCh)

	deletePod(t, f, podObj, DeletedFinalStateknownObject)
	testCases := []expectedValues{
		{0, 0, 0, podPromVals{0, 0, 0, 0, 0, 0, 0}},
	}
	// sleep in case rate limiter adds back to workqueue
	time.Sleep(sleepDurationForRateLimiter)
	checkPodTestResult("TestDeleteHostNetworkPod", f, testCases)
	if _, exists := f.podController.podMap[podKey]; exists {
		t.Error("TestDeleteHostNetworkPod failed @ cached pod obj exists check")
	}
}

// this UT only tests deletePod event handler function in podController
func TestDeletePodWithTombstone(t *testing.T) {
	labels := map[string]string{
		"app": "test-pod",
	}
	podObj := createPod("test-pod", "test-namespace", "0", "1.2.3.4", labels, NonHostNetwork, corev1.PodRunning)

	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	dp := dpmocks.NewMockGenericDataplane(ctrl)
	f := newFixture(t, dp)
	stopCh := make(chan struct{})
	defer close(stopCh)
	f.newPodController(stopCh)

	podKey := getKey(podObj, t)
	tombstone := cache.DeletedFinalStateUnknown{
		Key: podKey,
		Obj: podObj,
	}

	f.podController.deletePod(tombstone)
	testCases := []expectedValues{
		{0, 0, 1, podPromVals{0, 0, 0, 0, 0, 0, 0}},
	}
	// sleep in case rate limiter adds back to workqueue
	time.Sleep(sleepDurationForRateLimiter)
	checkPodTestResult("TestDeletePodWithTombstone", f, testCases)
}

func TestDeletePodWithTombstoneAfterAddingPod(t *testing.T) {
	labels := map[string]string{
		"app": "test-pod",
	}
	podObj := createPod("test-pod", "test-namespace", "0", "1.2.3.4", labels, NonHostNetwork, corev1.PodRunning)

	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	dp := dpmocks.NewMockGenericDataplane(ctrl)
	f := newFixture(t, dp)
	f.podLister = append(f.podLister, podObj)
	f.kubeobjects = append(f.kubeobjects, podObj)
	stopCh := make(chan struct{})
	defer close(stopCh)
	f.newPodController(stopCh)

	// Add pod section
	mockIPSets := []*ipsets.IPSetMetadata{
		ipsets.NewIPSetMetadata("test-namespace", ipsets.Namespace),
		ipsets.NewIPSetMetadata("app", ipsets.KeyLabelOfPod),
		ipsets.NewIPSetMetadata("app:test-pod", ipsets.KeyValueLabelOfPod),
	}
	podMetadata1 := dataplane.NewPodMetadata("test-namespace/test-pod", "1.2.3.4", testNodeName)
	deletePodMetadata1 := dataplane.NewPodMetadata("test-namespace/test-pod", "1.2.3.4", "")

	dp.EXPECT().AddToLists([]*ipsets.IPSetMetadata{kubeAllNamespaces}, mockIPSets[:1]).Return(nil).Times(1)
	dp.EXPECT().AddToSets(mockIPSets[:1], podMetadata1).Return(nil).Times(1)
	dp.EXPECT().AddToSets(mockIPSets[1:], podMetadata1).Return(nil).Times(1)
	if !util.IsWindowsDP() {
		dp.EXPECT().
			AddToSets(
				[]*ipsets.IPSetMetadata{ipsets.NewIPSetMetadata("app:test-pod", ipsets.NamedPorts)},
				dataplane.NewPodMetadata("test-namespace/test-pod", "1.2.3.4,8080", testNodeName),
			).
			Return(nil).Times(1)
	}
	dp.EXPECT().ApplyDataPlane().Return(nil).Times(2)
	// Delete pod section
	dp.EXPECT().RemoveFromSets(mockIPSets[:1], deletePodMetadata1).Return(nil).Times(1)
	dp.EXPECT().RemoveFromSets(mockIPSets[1:], deletePodMetadata1).Return(nil).Times(1)
	if !util.IsWindowsDP() {
		dp.EXPECT().
			RemoveFromSets(
				[]*ipsets.IPSetMetadata{ipsets.NewIPSetMetadata("app:test-pod", ipsets.NamedPorts)},
				dataplane.NewPodMetadata("test-namespace/test-pod", "1.2.3.4,8080", ""),
			).
			Return(nil).Times(1)
	}
	deletePod(t, f, podObj, DeletedFinalStateUnknownObject)
	testCases := []expectedValues{
		{0, 1, 0, podPromVals{0, 1, 0, 1, 0, 0, 0}},
	}
	// sleep in case rate limiter adds back to workqueue
	time.Sleep(sleepDurationForRateLimiter)
	checkPodTestResult("TestDeletePodWithTombstoneAfterAddingPod", f, testCases)
}

func TestLabelUpdatePod(t *testing.T) {
	labels := map[string]string{
		"app": "test-pod",
	}
	oldPodObj := createPod("test-pod", "test-namespace", "0", "1.2.3.4", labels, NonHostNetwork, corev1.PodRunning)

	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	dp := dpmocks.NewMockGenericDataplane(ctrl)
	f := newFixture(t, dp)
	f.podLister = append(f.podLister, oldPodObj)
	f.kubeobjects = append(f.kubeobjects, oldPodObj)
	stopCh := make(chan struct{})
	defer close(stopCh)
	f.newPodController(stopCh)

	newPodObj := oldPodObj.DeepCopy()
	newPodObj.Labels = map[string]string{
		"app": "new-test-pod",
	}
	// oldPodObj.ResourceVersion value is "0"
	newRV, _ := strconv.Atoi(oldPodObj.ResourceVersion)
	newPodObj.ResourceVersion = fmt.Sprintf("%d", newRV+1)

	// Add pod section
	mockIPSets := []*ipsets.IPSetMetadata{
		ipsets.NewIPSetMetadata("test-namespace", ipsets.Namespace),
		ipsets.NewIPSetMetadata("app", ipsets.KeyLabelOfPod),
		ipsets.NewIPSetMetadata("app:test-pod", ipsets.KeyValueLabelOfPod),
	}
	podMetadata1 := dataplane.NewPodMetadata("test-namespace/test-pod", "1.2.3.4", testNodeName)

	dp.EXPECT().AddToLists([]*ipsets.IPSetMetadata{kubeAllNamespaces}, mockIPSets[:1]).Return(nil).Times(1)
	dp.EXPECT().AddToSets(mockIPSets[:1], podMetadata1).Return(nil).Times(1)
	dp.EXPECT().AddToSets(mockIPSets[1:], podMetadata1).Return(nil).Times(1)
	if !util.IsWindowsDP() {
		dp.EXPECT().
			AddToSets(
				[]*ipsets.IPSetMetadata{ipsets.NewIPSetMetadata("app:test-pod", ipsets.NamedPorts)},
				dataplane.NewPodMetadata("test-namespace/test-pod", "1.2.3.4,8080", testNodeName),
			).
			Return(nil).Times(1)
	}
	dp.EXPECT().ApplyDataPlane().Return(nil).Times(2)
	// Update section
	dp.EXPECT().RemoveFromSets(mockIPSets[2:], podMetadata1).Return(nil).Times(1)
	dp.EXPECT().AddToSets([]*ipsets.IPSetMetadata{ipsets.NewIPSetMetadata("app:new-test-pod", ipsets.KeyValueLabelOfPod)}, podMetadata1).Return(nil).Times(1)

	updatePod(t, f, oldPodObj, newPodObj)

	testCases := []expectedValues{
		{1, 1, 0, podPromVals{1, 1, 1, 0, 0, 0, 0}},
	}
	// sleep in case rate limiter adds back to workqueue
	time.Sleep(sleepDurationForRateLimiter)
	checkPodTestResult("TestLabelUpdatePod", f, testCases)
	checkNpmPodWithInput("TestLabelUpdatePod", f, newPodObj)
}

func TestEmptyIPUpdate(t *testing.T) {
	labels := map[string]string{
		"app": "test-pod",
	}
	oldPodObj := createPod("test-pod", "test-namespace", "0", "1.2.3.4", labels, NonHostNetwork, corev1.PodRunning)

	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	dp := dpmocks.NewMockGenericDataplane(ctrl)
	f := newFixture(t, dp)
	f.podLister = append(f.podLister, oldPodObj)
	f.kubeobjects = append(f.kubeobjects, oldPodObj)
	stopCh := make(chan struct{})
	defer close(stopCh)
	f.newPodController(stopCh)

	newPodObj := oldPodObj.DeepCopy()
	// oldPodObj.ResourceVersion value is "0"
	newRV, _ := strconv.Atoi(oldPodObj.ResourceVersion)
	newPodObj.ResourceVersion = fmt.Sprintf("%d", newRV+1)
	// oldPodObj PodIP is "1.2.3.4"
	newPodObj.Status.PodIP = ""
	// Add pod section
	mockIPSets := []*ipsets.IPSetMetadata{
		ipsets.NewIPSetMetadata("test-namespace", ipsets.Namespace),
		ipsets.NewIPSetMetadata("app", ipsets.KeyLabelOfPod),
		ipsets.NewIPSetMetadata("app:test-pod", ipsets.KeyValueLabelOfPod),
	}
	podMetadata1 := dataplane.NewPodMetadata("test-namespace/test-pod", "1.2.3.4", testNodeName)
	deletePodMetadata1 := dataplane.NewPodMetadata("test-namespace/test-pod", "1.2.3.4", "")

	dp.EXPECT().AddToLists([]*ipsets.IPSetMetadata{kubeAllNamespaces}, mockIPSets[:1]).Return(nil).Times(1)
	dp.EXPECT().AddToSets(mockIPSets[:1], podMetadata1).Return(nil).Times(1)
	dp.EXPECT().AddToSets(mockIPSets[1:], podMetadata1).Return(nil).Times(1)
	if !util.IsWindowsDP() {
		dp.EXPECT().
			AddToSets(
				[]*ipsets.IPSetMetadata{ipsets.NewIPSetMetadata("app:test-pod", ipsets.NamedPorts)},
				dataplane.NewPodMetadata("test-namespace/test-pod", "1.2.3.4,8080", testNodeName),
			).
			Return(nil).Times(1)
	}
	dp.EXPECT().ApplyDataPlane().Return(nil).Times(2)
	// Delete pod section
	dp.EXPECT().RemoveFromSets(mockIPSets[:1], deletePodMetadata1).Return(nil).Times(1)
	dp.EXPECT().RemoveFromSets(mockIPSets[1:], deletePodMetadata1).Return(nil).Times(1)
	if !util.IsWindowsDP() {
		dp.EXPECT().
			RemoveFromSets(
				[]*ipsets.IPSetMetadata{ipsets.NewIPSetMetadata("app:test-pod", ipsets.NamedPorts)},
				dataplane.NewPodMetadata("test-namespace/test-pod", "1.2.3.4,8080", ""),
			).
			Return(nil).Times(1)
	}
	// since the new IP is invalid, adding the new Pod object is ignored

	updatePod(t, f, oldPodObj, newPodObj)

	// pod is updated to be have no IP, so it should be cleaned up
	testCases := []expectedValues{
		{0, 1, 0, podPromVals{0, 1, 1, 0, 0, 0, 0}},
	}
	// sleep in case rate limiter adds back to workqueue
	time.Sleep(sleepDurationForRateLimiter)
	checkPodTestResult("TestEmptyIPUpdate", f, testCases)
}

func TestEmptyIPAdd(t *testing.T) {
	labels := map[string]string{
		"app": "test-pod",
	}
	podObj := createPod("test-pod", "test-namespace", "0", "", labels, NonHostNetwork, corev1.PodRunning)
	podKey := getKey(podObj, t)

	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	dp := dpmocks.NewMockGenericDataplane(ctrl)
	f := newFixture(t, dp)
	f.podLister = append(f.podLister, podObj)
	f.kubeobjects = append(f.kubeobjects, podObj)
	stopCh := make(chan struct{})
	defer close(stopCh)
	f.newPodController(stopCh)

	addPod(t, f, podObj)
	// since the new IP is invalid, adding the new Pod object is ignored
	testCases := []expectedValues{
		{0, 0, 0, podPromVals{0, 0, 0, 0, 0, 0, 0}},
	}
	// sleep in case rate limiter adds back to workqueue
	time.Sleep(sleepDurationForRateLimiter)
	checkPodTestResult("TestEmptyIPAdd", f, testCases)

	if _, exists := f.podController.podMap[podKey]; exists {
		t.Error("TestEmptyIPAdd failed @ cached pod obj exists check")
	}
}

func TestIPAddressUpdatePod(t *testing.T) {
	labels := map[string]string{
		"app": "test-pod",
	}
	oldPodObj := createPod("test-pod", "test-namespace", "0", "1.2.3.4", labels, NonHostNetwork, corev1.PodRunning)

	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	dp := dpmocks.NewMockGenericDataplane(ctrl)
	f := newFixture(t, dp)
	f.podLister = append(f.podLister, oldPodObj)
	f.kubeobjects = append(f.kubeobjects, oldPodObj)
	stopCh := make(chan struct{})
	defer close(stopCh)
	f.newPodController(stopCh)

	newPodObj := oldPodObj.DeepCopy()
	// oldPodObj.ResourceVersion value is "0"
	newRV, _ := strconv.Atoi(oldPodObj.ResourceVersion)
	newPodObj.ResourceVersion = fmt.Sprintf("%d", newRV+1)
	// oldPodObj PodIP is "1.2.3.4"
	newPodObj.Status.PodIP = "4.3.2.1"
	// Add pod section
	mockIPSets := []*ipsets.IPSetMetadata{
		ipsets.NewIPSetMetadata("test-namespace", ipsets.Namespace),
		ipsets.NewIPSetMetadata("app", ipsets.KeyLabelOfPod),
		ipsets.NewIPSetMetadata("app:test-pod", ipsets.KeyValueLabelOfPod),
	}
	podMetadata1 := dataplane.NewPodMetadata("test-namespace/test-pod", "1.2.3.4", testNodeName)
	deletePodMetadata1 := dataplane.NewPodMetadata("test-namespace/test-pod", "1.2.3.4", "")

	dp.EXPECT().AddToLists([]*ipsets.IPSetMetadata{kubeAllNamespaces}, mockIPSets[:1]).Return(nil).Times(1)
	dp.EXPECT().AddToSets(mockIPSets[:1], podMetadata1).Return(nil).Times(1)
	dp.EXPECT().AddToSets(mockIPSets[1:], podMetadata1).Return(nil).Times(1)
	if !util.IsWindowsDP() {
		dp.EXPECT().
			AddToSets(
				[]*ipsets.IPSetMetadata{ipsets.NewIPSetMetadata("app:test-pod", ipsets.NamedPorts)},
				dataplane.NewPodMetadata("test-namespace/test-pod", "1.2.3.4,8080", testNodeName),
			).
			Return(nil).Times(1)
	}
	dp.EXPECT().ApplyDataPlane().Return(nil).Times(2)
	// Delete pod section
	dp.EXPECT().RemoveFromSets(mockIPSets[:1], deletePodMetadata1).Return(nil).Times(1)
	dp.EXPECT().RemoveFromSets(mockIPSets[1:], deletePodMetadata1).Return(nil).Times(1)
	if !util.IsWindowsDP() {
		dp.EXPECT().
			RemoveFromSets(
				[]*ipsets.IPSetMetadata{ipsets.NewIPSetMetadata("app:test-pod", ipsets.NamedPorts)},
				dataplane.NewPodMetadata("test-namespace/test-pod", "1.2.3.4,8080", ""),
			).
			Return(nil).Times(1)
	}
	// New IP Pod add
	podMetadata2 := dataplane.NewPodMetadata("test-namespace/test-pod", "4.3.2.1", testNodeName)
	dp.EXPECT().AddToSets(mockIPSets[:1], podMetadata2).Return(nil).Times(1)
	dp.EXPECT().AddToSets(mockIPSets[1:], podMetadata2).Return(nil).Times(1)
	if !util.IsWindowsDP() {
		dp.EXPECT().
			AddToSets(
				[]*ipsets.IPSetMetadata{ipsets.NewIPSetMetadata("app:test-pod", ipsets.NamedPorts)},
				dataplane.NewPodMetadata("test-namespace/test-pod", "4.3.2.1,8080", testNodeName),
			).
			Return(nil).Times(1)
	}
	updatePod(t, f, oldPodObj, newPodObj)

	testCases := []expectedValues{
		{1, 1, 0, podPromVals{1, 1, 1, 0, 0, 0, 0}},
	}
	// sleep in case rate limiter adds back to workqueue
	time.Sleep(sleepDurationForRateLimiter)
	checkPodTestResult("TestIPAddressUpdatePod", f, testCases)
	checkNpmPodWithInput("TestIPAddressUpdatePod", f, newPodObj)
}

func TestPodStatusUpdatePod(t *testing.T) {
	labels := map[string]string{
		"app": "test-pod",
	}
	oldPodObj := createPod("test-pod", "test-namespace", "0", "1.2.3.4", labels, NonHostNetwork, corev1.PodRunning)
	podKey := getKey(oldPodObj, t)

	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	dp := dpmocks.NewMockGenericDataplane(ctrl)
	f := newFixture(t, dp)
	f.podLister = append(f.podLister, oldPodObj)
	f.kubeobjects = append(f.kubeobjects, oldPodObj)
	stopCh := make(chan struct{})
	defer close(stopCh)
	f.newPodController(stopCh)

	newPodObj := createPod("test-pod", "test-namespace", "0", "1.2.3.4", labels, NonHostNetwork, corev1.PodSucceeded)
	// oldPodObj.ResourceVersion value is "0"
	newRV, _ := strconv.Atoi(oldPodObj.ResourceVersion)
	newPodObj.ResourceVersion = fmt.Sprintf("%d", newRV+1)

	mockIPSets := []*ipsets.IPSetMetadata{
		ipsets.NewIPSetMetadata("test-namespace", ipsets.Namespace),
		ipsets.NewIPSetMetadata("app", ipsets.KeyLabelOfPod),
		ipsets.NewIPSetMetadata("app:test-pod", ipsets.KeyValueLabelOfPod),
	}
	podMetadata1 := dataplane.NewPodMetadata("test-namespace/test-pod", "1.2.3.4", testNodeName)
	deletePodMetadata1 := dataplane.NewPodMetadata("test-namespace/test-pod", "1.2.3.4", "")

	dp.EXPECT().AddToLists([]*ipsets.IPSetMetadata{kubeAllNamespaces}, mockIPSets[:1]).Return(nil).Times(1)
	dp.EXPECT().AddToSets(mockIPSets[:1], podMetadata1).Return(nil).Times(1)
	dp.EXPECT().AddToSets(mockIPSets[1:], podMetadata1).Return(nil).Times(1)
	if !util.IsWindowsDP() {
		dp.EXPECT().
			AddToSets(
				[]*ipsets.IPSetMetadata{ipsets.NewIPSetMetadata("app:test-pod", ipsets.NamedPorts)},
				dataplane.NewPodMetadata("test-namespace/test-pod", "1.2.3.4,8080", testNodeName),
			).
			Return(nil).Times(1)
	}
	dp.EXPECT().ApplyDataPlane().Return(nil).Times(2)
	// Delete pod section
	dp.EXPECT().RemoveFromSets(mockIPSets[:1], deletePodMetadata1).Return(nil).Times(1)
	dp.EXPECT().RemoveFromSets(mockIPSets[1:], deletePodMetadata1).Return(nil).Times(1)
	if !util.IsWindowsDP() {
		dp.EXPECT().
			RemoveFromSets(
				[]*ipsets.IPSetMetadata{ipsets.NewIPSetMetadata("app:test-pod", ipsets.NamedPorts)},
				dataplane.NewPodMetadata("test-namespace/test-pod", "1.2.3.4,8080", ""),
			).
			Return(nil).Times(1)
	}
	updatePod(t, f, oldPodObj, newPodObj)

	// pod is updated to be in Succeeded state, so it should be cleaned up
	testCases := []expectedValues{
		{0, 1, 0, podPromVals{0, 1, 0, 1, 0, 0, 0}},
	}
	// sleep in case rate limiter adds back to workqueue
	time.Sleep(sleepDurationForRateLimiter)
	checkPodTestResult("TestPodStatusUpdatePod", f, testCases)
	if _, exists := f.podController.podMap[podKey]; exists {
		t.Error("TestPodStatusUpdatePod failed @ cached pod obj exists check")
	}
}

func TestPodMapMarshalJSON(t *testing.T) {
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	dp := dpmocks.NewMockGenericDataplane(ctrl)
	f := newFixture(t, dp)
	stopCh := make(chan struct{})
	defer close(stopCh)
	f.newPodController(stopCh)

	labels := map[string]string{
		"app": "test-pod",
	}
	pod := createPod("test-pod", "test-namespace", "0", "1.2.3.4", labels, NonHostNetwork, corev1.PodRunning)
	podKey, err := cache.MetaNamespaceKeyFunc(pod)
	assert.NoError(t, err)

	npmPod := common.NewNpmPod(pod)
	f.podController.podMap[podKey] = npmPod

	npMapRaw, err := f.podController.MarshalJSON()
	assert.NoError(t, err)

	expect := []byte(`{"test-namespace/test-pod":{"Name":"test-pod","Namespace":"test-namespace","PodIP":"1.2.3.4","Labels":{},"ContainerPorts":[],"Phase":"Running"}}`)
	fmt.Printf("%s\n", string(npMapRaw))
	assert.ElementsMatch(t, expect, npMapRaw)
}

func TestHasValidPodIP(t *testing.T) {
	podObj := &corev1.Pod{
		Status: corev1.PodStatus{
			Phase: "Running",
			PodIP: "1.2.3.4",
		},
	}
	if ok := hasValidPodIP(podObj); !ok {
		t.Errorf("TestisValidPod failed @ isValidPod")
	}

	podObj = &corev1.Pod{
		Status: corev1.PodStatus{
			Phase: "Running",
			PodIP: "",
		},
	}
	require.False(t, hasValidPodIP(podObj))
}

func TestIsCompletePod(t *testing.T) {
	var zeroGracePeriod int64
	var defaultGracePeriod int64 = 30

	type podState struct {
		phase                      corev1.PodPhase
		deletionTimestamp          *metav1.Time
		deletionGracePeriodSeconds *int64
	}

	tests := []struct {
		name                 string
		podState             podState
		expectedCompletedPod bool
	}{
		{
			name: "pod is in running status",
			podState: podState{
				phase:                      corev1.PodRunning,
				deletionTimestamp:          nil,
				deletionGracePeriodSeconds: nil,
			},
			expectedCompletedPod: false,
		},
		{
			name: "pod is in completely terminating states after graceful shutdown period",
			podState: podState{
				phase:                      corev1.PodRunning,
				deletionTimestamp:          &metav1.Time{},
				deletionGracePeriodSeconds: &zeroGracePeriod,
			},
			expectedCompletedPod: true,
		},
		{
			name: "pod is in terminating states, but in graceful shutdown period",
			podState: podState{
				phase:                      corev1.PodRunning,
				deletionTimestamp:          &metav1.Time{},
				deletionGracePeriodSeconds: &defaultGracePeriod,
			},
			expectedCompletedPod: false,
		},
		{
			name: "pod is in PodSucceeded status",
			podState: podState{
				phase:                      corev1.PodSucceeded,
				deletionTimestamp:          nil,
				deletionGracePeriodSeconds: nil,
			},
			expectedCompletedPod: true,
		},
		{
			name: "pod is in PodFailed status",
			podState: podState{
				phase:                      corev1.PodSucceeded,
				deletionTimestamp:          nil,
				deletionGracePeriodSeconds: nil,
			},
			expectedCompletedPod: true,
		},
	}

	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			corev1Pod := &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					DeletionTimestamp:          tt.podState.deletionTimestamp,
					DeletionGracePeriodSeconds: tt.podState.deletionGracePeriodSeconds,
				},
				Status: corev1.PodStatus{
					Phase: tt.podState.phase,
				},
			}
			isPodCompleted := isCompletePod(corev1Pod)
			require.Equal(t, tt.expectedCompletedPod, isPodCompleted)
		})
	}
}

// Extra unit test which is not quite related to PodController,
// but help to understand how workqueue works to make event handler logic lock-free.
// If the same key are queued into workqueue in multiple times,
// they are combined into one item (accurately, if the item is not processed).
func TestWorkQueue(t *testing.T) {
	labels := map[string]string{
		"app": "test-pod",
	}
	podObj := createPod("test-pod", "test-namespace", "0", "1.2.3.4", labels, NonHostNetwork, corev1.PodRunning)

	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	dp := dpmocks.NewMockGenericDataplane(ctrl)
	f := newFixture(t, dp)

	f.podLister = append(f.podLister, podObj)
	f.kubeobjects = append(f.kubeobjects, podObj)
	stopCh := make(chan struct{})
	defer close(stopCh)
	f.newPodController(stopCh)

	podKeys := []string{"test-pod", "test-pod", "test-pod1"}
	expectedWorkQueueLength := []int{1, 1, 2}

	for idx, podKey := range podKeys {
		f.podController.workqueue.Add(podKey)
		workQueueLength := f.podController.workqueue.Len()
		if workQueueLength != expectedWorkQueueLength[idx] {
			t.Errorf("TestWorkQueue failed due to returned workqueue length = %d, want %d",
				workQueueLength, expectedWorkQueueLength)
		}
	}
}

func TestNPMPodNoUpdate(t *testing.T) {
	type podInfo struct {
		podName       string
		ns            string
		rv            string
		podIP         string
		labels        map[string]string
		isHostNetwork bool
		podPhase      corev1.PodPhase
	}

	labels := map[string]string{
		"app": "test-pod",
	}

	tests := []struct {
		name string
		podInfo
		updatingNPMPod   bool
		expectedNoUpdate bool
	}{
		{
			"Required update of NPMPod given Pod",
			podInfo{
				podName:       "test-pod-1",
				ns:            "test-namespace",
				rv:            "0",
				podIP:         "1.2.3.4",
				labels:        labels,
				isHostNetwork: NonHostNetwork,
				podPhase:      corev1.PodRunning,
			},
			false,
			false,
		},
		{
			"No required update of NPMPod given Pod",
			podInfo{
				podName:       "test-pod-2",
				ns:            "test-namespace",
				rv:            "0",
				podIP:         "1.2.3.4",
				labels:        labels,
				isHostNetwork: NonHostNetwork,
				podPhase:      corev1.PodRunning,
			},
			true,
			true,
		},
	}

	for _, tt := range tests {
		tt := tt
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			corev1Pod := createPod(tt.podName, tt.ns, tt.rv, tt.podIP, tt.labels, tt.isHostNetwork, tt.podPhase)
			npmPod := common.NewNpmPod(corev1Pod)
			if tt.updatingNPMPod {
				npmPod.AppendLabels(corev1Pod.Labels, common.AppendToExistingLabels)
				npmPod.UpdateNpmPodAttributes(corev1Pod)
				npmPod.AppendContainerPorts(corev1Pod)
			}
			noUpdate := npmPod.NoUpdate(corev1Pod)
			require.Equal(t, tt.expectedNoUpdate, noUpdate)
		})
	}
}
