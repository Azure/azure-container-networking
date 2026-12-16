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

}
