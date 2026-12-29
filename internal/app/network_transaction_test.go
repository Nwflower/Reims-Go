package app

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Nwflower/reims-go/internal/i18n"
	"github.com/Nwflower/reims-go/internal/packetbridge"
	"github.com/Nwflower/reims-go/internal/plugin"
	"github.com/Nwflower/reims-go/internal/plugin/builtin"
)

func TestRunNetworkTransactionBranches(t *testing.T) {
	errPrep := errors.New("prep failed")
	errCommit := errors.New("commit failed")
	errRbHost := errors.New("rollback host failed")
	errRbCfg := errors.New("rollback config failed")

	tests := []struct {
		name         string
		tx           packetbridge.Transaction
		wantRestored bool
		wantErrCode  string
		wantErrSub   string
	}{
		{
			name: "happy path",
			tx: packetbridge.Transaction{
				PrepareHost:    func() error { return nil },
				CommitConfig:   func() error { return nil },
				RollbackConfig: func() error { t.Fatal("unexpected RollbackConfig"); return nil },
				RollbackHost:   func() error { t.Fatal("unexpected RollbackHost"); return nil },
			},
		},
		{
			name: "prepare fails rollback host succeeds",
			tx: packetbridge.Transaction{
				PrepareHost:    func() error { return errPrep },
				CommitConfig:   func() error { t.Fatal("unexpected CommitConfig"); return nil },
				RollbackConfig: func() error { t.Fatal("unexpected RollbackConfig"); return nil },
				RollbackHost:   func() error { return nil },
			},
			wantRestored: true,
			wantErrCode:  "E_NETWORK_SWITCH_UNCHANGED",
		},
		{
			name: "prepare fails rollback host fails",
			tx: packetbridge.Transaction{
				PrepareHost:    func() error { return errPrep },
				CommitConfig:   func() error { return nil },
				RollbackConfig: func() error { return nil },
				RollbackHost:   func() error { return errRbHost },
			},
			wantRestored: false,
			wantErrCode:  "E_NETWORK_HOST_ROLLBACK",
		},
		{
			name: "commit fails both rollbacks succeed",
			tx: packetbridge.Transaction{
				PrepareHost:    func() error { return nil },
				CommitConfig:   func() error { return errCommit },
				RollbackConfig: func() error { return nil },
				RollbackHost:   func() error { return nil },
			},
			wantRestored: true,
			wantErrCode:  "E_NETWORK_SWITCH_ROLLED_BACK",
		},
		{
			name: "commit fails rollback fails",
			tx: packetbridge.Transaction{
				PrepareHost:    func() error { return nil },
				CommitConfig:   func() error { return errCommit },
				RollbackConfig: func() error { return errRbCfg },
				RollbackHost:   func() error { return errRbHost },
			},
			wantRestored: false,
			wantErrSub:   "rollback config failed",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			restored, err := packetbridge.RunTransaction(tc.tx)
			if restored != tc.wantRestored {
				t.Fatalf("restored = %v, want %v (err=%v)", restored, tc.wantRestored, err)
			}
			if tc.wantErrCode == "" && tc.wantErrSub == "" {
				if err != nil {
					t.Fatalf("unexpected err: %v", err)
				}
				return
			}
			if err == nil {
				t.Fatal("expected error, got nil")
			}
			if tc.wantErrCode != "" {
				var coded *i18n.CodedError
				if !errors.As(err, &coded) || coded.Code != tc.wantErrCode {
					t.Fatalf("err = %v, want code %s", err, tc.wantErrCode)
				}
			}
			if tc.wantErrSub != "" && !strings.Contains(err.Error(), tc.wantErrSub) {
				t.Fatalf("err = %q, want substring %q", err.Error(), tc.wantErrSub)
			}
		})
	}
}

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
