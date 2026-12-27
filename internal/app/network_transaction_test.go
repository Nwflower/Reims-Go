package app

import (
	"path/filepath"
	"testing"

	"github.com/Nwflower/reims-go/internal/plugin"
	"github.com/Nwflower/reims-go/internal/plugin/builtin"
)

func TestClearManagedNetworkLedgerPreservesOtherFragments(t *testing.T) {
	vmDir := t.TempDir()
	ledger := &plugin.ArgLedger{
		Version: 1,
		Owners: map[string][]plugin.ArgFragment{
			builtin.IDNpcapBridge: {
				{PluginID: builtin.IDNpcapBridge, Key: "npcap-bridge", Tokens: []string{"-netdev", "stream,id=reimsbridge0"}},
			},
			builtin.IDGuestTools: {
				{PluginID: builtin.IDGuestTools, Key: "guest-tools-network", Tokens: []string{"-netdev", "user,id=reimstools-net"}},
				{PluginID: builtin.IDGuestTools, Key: "reimstools", Tokens: []string{"-drive", "id=reimstools"}},
			},
			"builtin.guest.macos": {
				{PluginID: "builtin.guest.macos", Key: "host-memory-smbios", Tokens: []string{"-smbios", "type=17,speed=4800"}},
			},
		},
	}
	if err := plugin.SaveArgLedger(vmDir, ledger); err != nil {
		t.Fatalf("SaveArgLedger: %v", err)
	}
	clearManagedNetworkLedger(vmDir)

	after, err := plugin.LoadArgLedger(vmDir)
	if err != nil {
		t.Fatalf("LoadArgLedger: %v", err)
	}
	if _, ok := after.Owners[builtin.IDNpcapBridge]; ok {
		t.Fatal("expected npcap-bridge owner removed from ledger")
	}
	gt := after.Owners[builtin.IDGuestTools]
	if len(gt) != 1 || gt[0].Key != "reimstools" {
		t.Fatalf("guest-tools fragments = %+v, want only reimstools", gt)
	}
	if len(after.Owners["builtin.guest.macos"]) != 1 {
		t.Fatalf("unrelated macOS fragments disturbed: %+v", after.Owners["builtin.guest.macos"])
	}
}

func TestSameSocketPathNormalizesSlashesAndCase(t *testing.T) {
	if filepath.Separator == '/' {
		if sameSocketPath("/Dir/a.sock", "/dir/a.sock") || sameSocketPath("/Dir/a.sock", `/Dir\a.sock`) || !sameSocketPath("/dir/./a.sock", "/dir/a.sock") {
			t.Fatal("Unix socket identity must preserve case and backslashes")
		}
	} else if !sameSocketPath(`E:/Data/vms/mac/bridge.sock`, `e:\Data\vms\mac\bridge.sock`) {
		t.Fatal("expected forward-slash QEMU path and Windows path to match")
	}
	if sameSocketPath(`E:/Data/vms/a/bridge.sock`, `E:/Data/vms/b/bridge.sock`) {
		t.Fatal("distinct socket paths must not match")
	}
	if !sameSocketPath("", "") || sameSocketPath("", `E:\a.sock`) {
		t.Fatal("empty socket path comparison mismatch")
	}
}
