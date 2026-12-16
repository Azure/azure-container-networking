//go:build linux
// +build linux

package networkutils

import (
	"strings"
	"testing"

	"github.com/Azure/azure-container-networking/netlink"
	"github.com/Azure/azure-container-networking/platform"
)

func TestSetInterfaceSysctl(t *testing.T) {
	var got string
	pl := platform.NewMockExecClient(false)
	pl.SetExecCommand(func(cmd string, args ...string) (string, error) {
		got = cmd + " " + strings.Join(args, " ")
		return "", nil
	})
	nu := NewNetworkUtils(netlink.NewMockNetlink(false, ""), pl)

	if _, err := nu.SetInterfaceSysctl("ipv4", "eth0.1", "rp_filter", "0"); err != nil {
		t.Fatal(err)
	}
	if want := "sysctl -w net/ipv4/conf/eth0.1/rp_filter=0"; got != want {
		t.Fatalf("got %q, want %q", got, want)
	}

	for _, name := range []string{"", "..", "a/../../x", "a=1", "a b", "a;reboot"} {
		got = ""
		_, err := nu.SetInterfaceSysctl("ipv4", name, "proxy_arp", "1")
		if name == "a;reboot" {
			// No shell runs, so ";" is only part of the sysctl key.
			if err != nil || got != "sysctl -w net/ipv4/conf/a;reboot/proxy_arp=1" {
				t.Fatalf("%q: got %q, err %v", name, got, err)
			}
			continue
		}
		if err == nil || got != "" {
			t.Fatalf("%q: expected rejection without exec, got %q, err %v", name, got, err)
		}
	}
}
