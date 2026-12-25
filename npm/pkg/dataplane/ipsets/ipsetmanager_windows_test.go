package ipsets

import (
	"sort"
	"strings"
	"testing"

	"github.com/Azure/azure-container-networking/common"
	"github.com/Azure/azure-container-networking/network/hnswrapper"
	"github.com/Azure/azure-container-networking/npm/util"
	testutils "github.com/Azure/azure-container-networking/test/utils"
	"github.com/Microsoft/hcsshim/hcn"
	"github.com/stretchr/testify/require"
)

func TestGetIPsFromSelectorIPSets(t *testing.T) {
	iMgr := NewIPSetManager(applyOnNeedCfg, common.NewMockIOShim([]testutils.TestCmd{}))
	setsTocreate := []*IPSetMetadata{
		{
			Name: "setNs1",
			Type: Namespace,
		},
		{
			Name: "setpod1",
			Type: KeyLabelOfPod,
		},
		{
			Name: "setpod2",
			Type: KeyLabelOfPod,
		},
		{
			Name: "setpod3",
			Type: KeyValueLabelOfPod,
		},
	}

	iMgr.CreateIPSets(setsTocreate)

	err := iMgr.AddToSets(setsTocreate, "10.0.0.1", "test1")
	require.NoError(t, err)

	err = iMgr.AddToSets(setsTocreate, "10.0.0.2", "test2")
	require.NoError(t, err)

	err = iMgr.AddToSets([]*IPSetMetadata{setsTocreate[0], setsTocreate[2], setsTocreate[3]}, "10.0.0.3", "test3")
	require.NoError(t, err)

	kvl := []*IPSetMetadata{NewIPSetMetadata("kvl-1", KeyValueLabelOfPod)}
	require.NoError(t, iMgr.AddToLists([]*IPSetMetadata{nestedPodLabelList}, kvl))
	require.NoError(t, iMgr.AddToSets(kvl, "10.0.0.1", "test1"))
	require.NoError(t, iMgr.AddToSets(kvl, "10.0.0.2", "test2"))

	ipsetList := map[string]struct{}{}
	for _, v := range setsTocreate {
		ipsetList[v.GetPrefixName()] = struct{}{}
	}
	ipsetList[nestedPodLabelList.GetPrefixName()] = struct{}{}
	ips, err := iMgr.GetIPsFromSelectorIPSets(ipsetList)
	require.NoError(t, err)

	require.Equal(t, 2, len(ips))

	expectedintersection := map[string]string{
		"10.0.0.1": "test1",
		"10.0.0.2": "test2",
	}

	require.Equal(t, expectedintersection, ips)
}

func TestSharedIPSelectors(t *testing.T) {
	mgr := NewIPSetManager(applyOnNeedCfg, common.NewMockIOShim(nil))
	left := NewIPSetMetadata("left", KeyValueLabelOfPod)
	right := NewIPSetMetadata("right", KeyValueLabelOfPod)
	other := NewIPSetMetadata("other", KeyValueLabelOfPod)
	list1 := NewIPSetMetadata("list1", NestedLabelOfPod)
	list2 := NewIPSetMetadata("list2", NestedLabelOfPod)
	require.NoError(t, mgr.AddToLists([]*IPSetMetadata{list1}, []*IPSetMetadata{left, other}))
	require.NoError(t, mgr.AddToLists([]*IPSetMetadata{list2}, []*IPSetMetadata{right}))
	require.NoError(t, mgr.AddToSets([]*IPSetMetadata{left, right}, testPodIP, "ns/c"))
	require.NoError(t, mgr.AddToSets([]*IPSetMetadata{other, right}, testPodIP, "ns/b"))
	require.NoError(t, mgr.AddToSets([]*IPSetMetadata{left}, testPodIP, "ns/a"))
	require.NoError(t, mgr.AddToSets([]*IPSetMetadata{right}, testPodIP, "ns/d"))

	check := func(first, second *IPSetMetadata, want string) {
		t.Helper()
		selector := map[string]struct{}{first.GetPrefixName(): {}, second.GetPrefixName(): {}}
		got, err := mgr.GetIPsFromSelectorIPSets(selector)
		require.NoError(t, err)
		require.Equal(t, map[string]string{testPodIP: want}, got)
		ok, err := mgr.DoesIPSatisfySelectorIPSets(testPodIP+"/32", "ns/c", selector)
		require.NoError(t, err)
		require.True(t, ok)
		ok, err = mgr.DoesIPSatisfySelectorIPSets(testPodIP, "ns/a", selector)
		require.NoError(t, err)
		require.False(t, ok)
	}
	check(left, right, "ns/c")
	check(right, list1, "ns/b")
	check(list1, list2, "ns/b")
	require.NoError(t, mgr.RemoveFromSets([]*IPSetMetadata{right}, testPodIP, "ns/b"))
	check(list1, list2, "ns/c")
	require.NoError(t, mgr.RemoveFromSets([]*IPSetMetadata{right}, testPodIP, "ns/c"))
	got, err := mgr.GetIPsFromSelectorIPSets(map[string]struct{}{list1.GetPrefixName(): {}, list2.GetPrefixName(): {}})
	require.NoError(t, err)
	require.Empty(t, got)
}

func TestAddToSetWindows(t *testing.T) {
	hns := GetHNSFake(t, "azure")
	io := common.NewMockIOShimWithFakeHNS(hns)
	iMgr := NewIPSetManager(applyAlwaysCfg, io)

	setMetadata := NewIPSetMetadata(testSetName, Namespace)
	iMgr.CreateIPSets([]*IPSetMetadata{setMetadata})

	err := iMgr.AddToSets([]*IPSetMetadata{setMetadata}, testPodIP, testPodKey)
	require.NoError(t, err)

	err = iMgr.AddToSets([]*IPSetMetadata{setMetadata}, "2001:db8:0:0:0:0:2:1", "newpod")
	require.Error(t, err)

	// same IP changed podkey
	err = iMgr.AddToSets([]*IPSetMetadata{setMetadata}, testPodIP, "newpod")
	require.NoError(t, err)

	listMetadata := NewIPSetMetadata("testipsetlist", KeyLabelOfNamespace)
	iMgr.CreateIPSets([]*IPSetMetadata{listMetadata})
	err = iMgr.AddToSets([]*IPSetMetadata{listMetadata}, testPodIP, testPodKey)
	require.Error(t, err)

	err = iMgr.ApplyIPSets()
	require.NoError(t, err)
}

func TestDestroyNPMIPSets(t *testing.T) {
	iMgr := NewIPSetManager(applyAlwaysCfg, common.NewMockIOShim([]testutils.TestCmd{}))
	require.NoError(t, iMgr.resetIPSets())
}

// create all possible SetTypes
// FIXME because this can flake, commenting this out until we refactor with new windows testing framework
// func TestApplyCreationsAndAdds(t *testing.T) {
// 	hns := GetHNSFake(t, "azure")
// 	io := common.NewMockIOShimWithFakeHNS(hns)
// 	iMgr := NewIPSetManager(applyAlwaysCfg, io)

// 	iMgr.CreateIPSets([]*IPSetMetadata{TestNSSet.Metadata})
// 	require.NoError(t, iMgr.AddToSets([]*IPSetMetadata{TestNSSet.Metadata}, "10.0.0.0", "a"))
// 	require.NoError(t, iMgr.AddToSets([]*IPSetMetadata{TestNSSet.Metadata}, "10.0.0.1", "b"))
// 	iMgr.CreateIPSets([]*IPSetMetadata{TestKeyPodSet.Metadata})
// 	require.NoError(t, iMgr.AddToSets([]*IPSetMetadata{TestKeyPodSet.Metadata}, "10.0.0.5", "c"))
// 	iMgr.CreateIPSets([]*IPSetMetadata{TestKVPodSet.Metadata})
// 	iMgr.CreateIPSets([]*IPSetMetadata{TestNamedportSet.Metadata})
// 	iMgr.CreateIPSets([]*IPSetMetadata{TestCIDRSet.Metadata})
// 	iMgr.CreateIPSets([]*IPSetMetadata{TestKeyNSList.Metadata})
// 	require.NoError(t, iMgr.AddToLists([]*IPSetMetadata{TestKeyNSList.Metadata}, []*IPSetMetadata{TestNSSet.Metadata, TestKeyPodSet.Metadata}))
// 	iMgr.CreateIPSets([]*IPSetMetadata{TestKVNSList.Metadata})
// 	require.NoError(t, iMgr.AddToLists([]*IPSetMetadata{TestKVNSList.Metadata}, []*IPSetMetadata{TestKVPodSet.Metadata}))
// 	iMgr.CreateIPSets([]*IPSetMetadata{TestNestedLabelList.Metadata})
// 	toAddOrUpdateSetMap := map[string]hcn.SetPolicySetting{
// 		TestKeyPodSet.PrefixName: {
// 			Id:         TestKeyPodSet.HashedName,
// 			PolicyType: hcn.SetPolicyTypeIpSet,
// 			Name:       TestKeyPodSet.PrefixName,
// 			Values:     "10.0.0.5",
// 		},
// 		TestKVPodSet.PrefixName: {
// 			Id:         TestKVPodSet.HashedName,
// 			PolicyType: hcn.SetPolicyTypeIpSet,
// 			Name:       TestKVPodSet.PrefixName,
// 			Values:     "",
// 		},
// 		TestNamedportSet.PrefixName: {
// 			Id:         TestNamedportSet.HashedName,
// 			PolicyType: hcn.SetPolicyTypeIpSet,
// 			Name:       TestNamedportSet.PrefixName,
// 			Values:     "",
// 		},
// 		TestCIDRSet.PrefixName: {
// 			Id:         TestCIDRSet.HashedName,
// 			PolicyType: hcn.SetPolicyTypeIpSet,
// 			Name:       TestCIDRSet.PrefixName,
// 			Values:     "",
// 		},
// 		TestKeyNSList.PrefixName: {
// 			Id:         TestKeyNSList.HashedName,
// 			PolicyType: SetPolicyTypeNestedIPSet,
// 			Name:       TestKeyNSList.PrefixName,
// 			Values:     fmt.Sprintf("%s,%s", TestNSSet.HashedName, TestKeyPodSet.HashedName),
// 		},
// 		TestKVNSList.PrefixName: {
// 			Id:         TestKVNSList.HashedName,
// 			PolicyType: SetPolicyTypeNestedIPSet,
// 			Name:       TestKVNSList.PrefixName,
// 			Values:     TestKVPodSet.HashedName,
// 		},
// 		TestNestedLabelList.PrefixName: {
// 			Id:         TestNestedLabelList.HashedName,
// 			PolicyType: SetPolicyTypeNestedIPSet,
// 			Name:       TestNestedLabelList.PrefixName,
// 			Values:     "",
// 		},
// 	}
// 	err := iMgr.ApplyIPSets()
// 	require.NoError(t, err)
// 	verifyHNSCache(t, toAddOrUpdateSetMap, hns)

// 	// TODO change to use testutils instead
// 	// requires refactoring IPSEtmetadata, SetType, and SetKind to different types package
// 	// dptestutils.VerifySetPolicies(t, []*hcn.SetPolicySetting{
// 	// 	dptestutils.SetPolicy(TestNSSet.Metadata, "10.0.0.0", "10.0.0.1"),
// 	// 	dptestutils.SetPolicy(TestKeyPodSet.Metadata, "10.0.0.5"),
// 	// 	dptestutils.SetPolicy(TestKVPodSet.Metadata),
// 	// 	dptestutils.SetPolicy(TestNamedportSet.Metadata),
// 	// 	dptestutils.SetPolicy(TestCIDRSet.Metadata),
// 	// 	dptestutils.SetPolicy(TestKeyNSList.Metadata, TestNSSet.HashedName, TestKeyPodSet.HashedName),
// 	// 	dptestutils.SetPolicy(TestKVNSList.Metadata, TestKVPodSet.HashedName),
// 	// 	dptestutils.SetPolicy(TestNestedLabelList.Metadata),
// 	// })
// }

func TestApplyDeletions(t *testing.T) {
	hns := GetHNSFake(t, "azure")
	io := common.NewMockIOShimWithFakeHNS(hns)
	iMgr := NewIPSetManager(applyAlwaysCfg, io)

	// Remove members and delete others
	iMgr.CreateIPSets([]*IPSetMetadata{TestNSSet.Metadata})
	require.NoError(t, iMgr.AddToSets([]*IPSetMetadata{TestNSSet.Metadata}, "10.0.0.0", "a"))
	require.NoError(t, iMgr.AddToSets([]*IPSetMetadata{TestNSSet.Metadata}, "10.0.0.1", "b"))
	iMgr.CreateIPSets([]*IPSetMetadata{TestKeyPodSet.Metadata})
	iMgr.CreateIPSets([]*IPSetMetadata{TestKeyNSList.Metadata})
	require.NoError(t, iMgr.AddToLists([]*IPSetMetadata{TestKeyNSList.Metadata}, []*IPSetMetadata{TestNSSet.Metadata, TestKeyPodSet.Metadata}))
	require.NoError(t, iMgr.RemoveFromSets([]*IPSetMetadata{TestNSSet.Metadata}, "10.0.0.1", "b"))
	require.NoError(t, iMgr.RemoveFromList(TestKeyNSList.Metadata, []*IPSetMetadata{TestKeyPodSet.Metadata}))
	iMgr.CreateIPSets([]*IPSetMetadata{TestCIDRSet.Metadata})
	iMgr.DeleteIPSet(TestCIDRSet.PrefixName, util.SoftDelete)
	iMgr.CreateIPSets([]*IPSetMetadata{TestNestedLabelList.Metadata})
	iMgr.DeleteIPSet(TestNestedLabelList.PrefixName, util.SoftDelete)

	toDeleteSetNames := []string{TestCIDRSet.PrefixName, TestNestedLabelList.PrefixName}
	toAddOrUpdateSetMap := map[string]hcn.SetPolicySetting{
		TestNSSet.PrefixName: {
			Id:     TestNSSet.HashedName,
			Type:   hcn.SetPolicyTypeIpSet,
			Name:   TestNSSet.PrefixName,
			Values: "10.0.0.0",
		},
		TestKeyPodSet.PrefixName: {
			Id:     TestKeyPodSet.HashedName,
			Type:   hcn.SetPolicyTypeIpSet,
			Name:   TestKeyPodSet.PrefixName,
			Values: "",
		},
		TestKeyNSList.PrefixName: {
			Id:     TestKeyNSList.HashedName,
			Type:   SetPolicyTypeNestedIPSet,
			Name:   TestKeyNSList.PrefixName,
			Values: TestNSSet.HashedName,
		},
	}

	err := iMgr.ApplyIPSets()
	require.NoError(t, err)
	verifyHNSCache(t, toAddOrUpdateSetMap, hns)
	verifyDeletedHNSCache(t, toDeleteSetNames, hns)
}

// TODO test that a reconcile list is updated
func TestFailureOnCreation(t *testing.T) {
	hns := GetHNSFake(t, "azure")
	io := common.NewMockIOShimWithFakeHNS(hns)
	iMgr := NewIPSetManager(applyAlwaysCfg, io)

	iMgr.CreateIPSets([]*IPSetMetadata{TestNSSet.Metadata})
	require.NoError(t, iMgr.AddToSets([]*IPSetMetadata{TestNSSet.Metadata}, "10.0.0.0", "a"))
	require.NoError(t, iMgr.AddToSets([]*IPSetMetadata{TestNSSet.Metadata}, "10.0.0.1", "b"))
	iMgr.CreateIPSets([]*IPSetMetadata{TestKeyPodSet.Metadata})
	require.NoError(t, iMgr.AddToSets([]*IPSetMetadata{TestKeyPodSet.Metadata}, "10.0.0.5", "c"))
	iMgr.CreateIPSets([]*IPSetMetadata{TestCIDRSet.Metadata})
	iMgr.DeleteIPSet(TestCIDRSet.PrefixName, util.SoftDelete)

	toDeleteSetNames := []string{TestCIDRSet.PrefixName}
	toAddOrUpdateSetMap := map[string]hcn.SetPolicySetting{
		TestNSSet.PrefixName: {
			Id:     TestNSSet.HashedName,
			Type:   hcn.SetPolicyTypeIpSet,
			Name:   TestNSSet.PrefixName,
			Values: "10.0.0.0,10.0.0.1",
		},
		TestKeyPodSet.PrefixName: {
			Id:     TestKeyPodSet.HashedName,
			Type:   hcn.SetPolicyTypeIpSet,
			Name:   TestKeyPodSet.PrefixName,
			Values: "10.0.0.5",
		},
	}

	err := iMgr.ApplyIPSets()
	require.NoError(t, err)
	verifyHNSCache(t, toAddOrUpdateSetMap, hns)
	verifyDeletedHNSCache(t, toDeleteSetNames, hns)
}

// TODO test that a reconcile list is updated
// FIXME commenting this out until we refactor with new windows testing framework
// func TestFailureOnAddToList(t *testing.T) {
// 	// This exact scenario wouldn't occur. This error happens when the cache is out of date with the kernel.
// 	hns := GetHNSFake(t, "azure")
// 	io := common.NewMockIOShimWithFakeHNS(hns)
// 	iMgr := NewIPSetManager(applyAlwaysCfg, io)

// 	iMgr.CreateIPSets([]*IPSetMetadata{TestNSSet.Metadata})
// 	require.NoError(t, iMgr.AddToSets([]*IPSetMetadata{TestNSSet.Metadata}, "10.0.0.0", "a"))
// 	iMgr.CreateIPSets([]*IPSetMetadata{TestKeyPodSet.Metadata})
// 	iMgr.CreateIPSets([]*IPSetMetadata{TestKeyNSList.Metadata})
// 	require.NoError(t, iMgr.AddToLists([]*IPSetMetadata{TestKeyNSList.Metadata}, []*IPSetMetadata{TestNSSet.Metadata, TestKeyPodSet.Metadata}))
// 	iMgr.CreateIPSets([]*IPSetMetadata{TestKVNSList.Metadata})
// 	require.NoError(t, iMgr.AddToLists([]*IPSetMetadata{TestKVNSList.Metadata}, []*IPSetMetadata{TestNSSet.Metadata}))
// 	iMgr.CreateIPSets([]*IPSetMetadata{TestCIDRSet.Metadata})
// 	iMgr.DeleteIPSet(TestCIDRSet.PrefixName, util.SoftDelete)

// 	toDeleteSetNames := []string{TestCIDRSet.PrefixName}
// 	toAddOrUpdateSetMap := map[string]hcn.SetPolicySetting{
// 		TestNSSet.PrefixName: {
// 			Id:         TestNSSet.HashedName,
// 			PolicyType: hcn.SetPolicyTypeIpSet,
// 			Name:       TestNSSet.PrefixName,
// 			Values:     "10.0.0.0",
// 		},
// 		TestKeyPodSet.PrefixName: {
// 			Id:         TestKeyPodSet.HashedName,
// 			PolicyType: hcn.SetPolicyTypeIpSet,
// 			Name:       TestKeyPodSet.PrefixName,
// 			Values:     "",
// 		},
// 		TestKeyNSList.PrefixName: {
// 			Id:         TestKeyNSList.HashedName,
// 			PolicyType: SetPolicyTypeNestedIPSet,
// 			Name:       TestKeyNSList.PrefixName,
// 			Values:     fmt.Sprintf("%s,%s", TestNSSet.HashedName, TestKeyPodSet.HashedName),
// 		},
// 		TestKVNSList.PrefixName: {
// 			Id:         TestKVNSList.HashedName,
// 			PolicyType: SetPolicyTypeNestedIPSet,
// 			Name:       TestKVNSList.PrefixName,
// 			Values:     TestNSSet.HashedName,
// 		},
// 	}

// 	err := iMgr.ApplyIPSets()
// 	require.NoError(t, err)
// 	verifyHNSCache(t, toAddOrUpdateSetMap, hns)
// 	verifyDeletedHNSCache(t, toDeleteSetNames, hns)
// }

// TODO test that a reconcile list is updated
func TestFailureOnFlush(t *testing.T) {
	// This exact scenario wouldn't occur. This error happens when the cache is out of date with the kernel.
	hns := GetHNSFake(t, "azure")
	io := common.NewMockIOShimWithFakeHNS(hns)
	iMgr := NewIPSetManager(applyAlwaysCfg, io)

	iMgr.CreateIPSets([]*IPSetMetadata{TestNSSet.Metadata})
	require.NoError(t, iMgr.AddToSets([]*IPSetMetadata{TestNSSet.Metadata}, "10.0.0.0", "a"))
	iMgr.CreateIPSets([]*IPSetMetadata{TestKVPodSet.Metadata})
	iMgr.DeleteIPSet(TestKVPodSet.PrefixName, util.SoftDelete)
	iMgr.CreateIPSets([]*IPSetMetadata{TestCIDRSet.Metadata})
	iMgr.DeleteIPSet(TestCIDRSet.PrefixName, util.SoftDelete)

	toDeleteSetNames := []string{TestKVPodSet.PrefixName, TestCIDRSet.PrefixName}
	toAddOrUpdateSetMap := map[string]hcn.SetPolicySetting{
		TestNSSet.PrefixName: {
			Id:     TestNSSet.HashedName,
			Type:   hcn.SetPolicyTypeIpSet,
			Name:   TestNSSet.PrefixName,
			Values: "10.0.0.0",
		},
	}

	err := iMgr.ApplyIPSets()
	require.NoError(t, err)
	verifyHNSCache(t, toAddOrUpdateSetMap, hns)
	verifyDeletedHNSCache(t, toDeleteSetNames, hns)
}

// TODO test that a reconcile list is updated
func TestFailureOnDeletion(t *testing.T) {
	hns := GetHNSFake(t, "azure")
	io := common.NewMockIOShimWithFakeHNS(hns)
	iMgr := NewIPSetManager(applyAlwaysCfg, io)

	iMgr.CreateIPSets([]*IPSetMetadata{TestNSSet.Metadata})
	require.NoError(t, iMgr.AddToSets([]*IPSetMetadata{TestNSSet.Metadata}, "10.0.0.0", "a"))
	iMgr.CreateIPSets([]*IPSetMetadata{TestKVPodSet.Metadata})
	iMgr.DeleteIPSet(TestKVPodSet.PrefixName, util.SoftDelete)
	iMgr.CreateIPSets([]*IPSetMetadata{TestCIDRSet.Metadata})
	iMgr.DeleteIPSet(TestCIDRSet.PrefixName, util.SoftDelete)

	toDeleteSetNames := []string{TestKVPodSet.PrefixName, TestCIDRSet.PrefixName}
	toAddOrUpdateSetMap := map[string]hcn.SetPolicySetting{
		TestNSSet.PrefixName: {
			Id:     TestNSSet.HashedName,
			Type:   hcn.SetPolicyTypeIpSet,
			Name:   TestNSSet.PrefixName,
			Values: "10.0.0.0",
		},
	}

	err := iMgr.ApplyIPSets()
	require.NoError(t, err)
	verifyHNSCache(t, toAddOrUpdateSetMap, hns)
	verifyDeletedHNSCache(t, toDeleteSetNames, hns)
}

// sorts the Values field of the hcn set policy setting and returns a copy with sorted values
func getSortedHnsPolicySetting(setting *hcn.SetPolicySetting) hcn.SetPolicySetting {
	members := strings.Split(setting.Values, ",")
	sort.Strings(members)
	copyOfSetting := *setting
	copyOfSetting.Values = strings.Join(members, ",")
	return copyOfSetting
}

func verifyHNSCache(t *testing.T, expected map[string]hcn.SetPolicySetting, hns *hnswrapper.Hnsv2wrapperFake) {
	for setName, setObj := range expected {
		cacheObj := hns.Cache.SetPolicy(setObj.Id)
		require.NotNil(t, cacheObj)

		// make values always sorted for testing consistency
		copyOfCachedObj := getSortedHnsPolicySetting(cacheObj)
		copyOfExpectedObj := getSortedHnsPolicySetting(&setObj)

		require.Equal(t, copyOfExpectedObj, copyOfCachedObj, setName+" mismatch in cache")
	}
}

func verifyDeletedHNSCache(t *testing.T, deleted []string, hns *hnswrapper.Hnsv2wrapperFake) {
	for _, setName := range deleted {
		cacheObj := hns.Cache.SetPolicy(setName)
		require.Nil(t, cacheObj)
	}
}
