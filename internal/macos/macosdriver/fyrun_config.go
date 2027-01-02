package macosdriver

import (
	"context"
	"errors"
	"log"
	"os"
	"path/filepath"
	"strings"

	"github.com/Nwflower/reims-go/internal/macos/registry"
	"github.com/Nwflower/reims-go/internal/macos/reims"
	"github.com/Nwflower/reims-go/internal/plugin"
	"github.com/Nwflower/reims-go/internal/plugin/builtin"
	"github.com/Nwflower/reims-go/pkg/atomicfile"
)

var (
	ErrFyRunVMRunning     = errors.New("stop VM before changing FyRun network settings")
	ErrFyRunCustomNetwork = errors.New("custom network topology cannot be managed automatically")
)

func fyDocExtraArgs(doc registry.VMConfig) string {
	tokens, _ := doc["extra_args"].([]any)
	args := make([]string, 0, len(tokens))
	for _, token := range tokens {
		if s, ok := token.(string); ok {
			args = append(args, s)
		}
	}
	return reims.JoinShellArgs(args)
}

func setFyDocExtraArgs(doc registry.VMConfig, extra string) error {
	tokens, err := reims.ShellArgs(extra)
	if err != nil {
		return err
	}
	if len(tokens) == 0 {
		delete(doc, "extra_args")
		return nil
	}
	anyTokens := make([]any, len(tokens))
	for i, token := range tokens {
		anyTokens[i] = token
	}
	doc["extra_args"] = anyTokens
	return nil
}

// ClearManagedNetworkLedger strips bridge and guest-tools network entries from
// the VM's plugin arg ledger without touching unrelated plugin contributions.
func ClearManagedNetworkLedger(vmDir string) {
	if strings.TrimSpace(vmDir) == "" {
		return
	}
	ledger, err := plugin.LoadArgLedger(vmDir)
	if err != nil || ledger == nil || len(ledger.Owners) == 0 {
		return
	}
	changed := false
	if _, ok := ledger.Owners[builtin.IDNpcapBridge]; ok {
		delete(ledger.Owners, builtin.IDNpcapBridge)
		changed = true
	}
	if frags, ok := ledger.Owners[builtin.IDGuestTools]; ok {
		kept := frags[:0]
		for _, f := range frags {
			if f.Key == "guest-tools-network" {
				changed = true
				continue
			}
			kept = append(kept, f)
		}
		if len(kept) == 0 {
			delete(ledger.Owners, builtin.IDGuestTools)
		} else {
			ledger.Owners[builtin.IDGuestTools] = kept
		}
	}
	if changed {
		if err := plugin.SaveArgLedger(vmDir, ledger); err != nil {
			log.Printf("[macosdriver] save plugin arg ledger failed (%s): %v", vmDir, err)
		}
	}
}

// ApplyFyRunNetworkConfig updates vm.toml networking fields, persists the FyRun
// bridge record inside the same VM lock (rolling back if vm.toml publish fails),
// and clears legacy QEMU transport ledger entries.
func ApplyFyRunNetworkConfig(ctx context.Context, dataRoot, vmDir, mode, uplinkGUID string, isBusy func() bool) error {
	if mode == "bridge" {
		if _, err := reims.ReadVMNetworkMAC(vmDir); err != nil {
			return err
		}
	}
	prevRecord, err := reims.ReadNetworkRecord(vmDir)
	if err != nil {
		return err
	}
	recordPath := filepath.Join(vmDir, reims.NetworkRecordFile)
	prevRaw, prevReadErr := os.ReadFile(recordPath)
	hadPrevFile := prevReadErr == nil
	if prevReadErr != nil && !errors.Is(prevReadErr, os.ErrNotExist) {
		return prevReadErr
	}
	recordMutated := false
	store := registry.Store{Dir: registry.Dir(dataRoot)}
	err = store.UpdateFyRunConfig(ctx, vmDir, func(doc registry.VMConfig) error {
		if isBusy != nil && isBusy() {
			return ErrFyRunVMRunning
		}
		extraArgs := fyDocExtraArgs(doc)
		if prevRecord.Corrupt {
			extraArgs = reims.StripGuestToolsNetworkArgs(reims.StripPacketBridgeArgs(extraArgs))
		}
		netTable := fyTable(doc, "network")
		if reims.NetworkMode(netTable["enabled"] == true, extraArgs) == "custom" {
			return ErrFyRunCustomNetwork
		}
		cleanedExtra, err := reims.BuildNetworkExtra(extraArgs, "off")
		if err != nil {
			return err
		}
		if err := setFyDocExtraArgs(doc, cleanedExtra); err != nil {
			return err
		}
		netTable["enabled"] = mode == "nat"
		if mode != "nat" {
			delete(netTable, "ssh_port")
		}
		if mode == "bridge" {
			if err := reims.SaveNetworkRecord(vmDir, reims.NetworkRecord{Version: 1, Mode: "bridge", UplinkGUID: uplinkGUID}); err != nil {
				return err
			}
		} else {
			if err := reims.RemoveNetworkRecord(vmDir); err != nil {
				return err
			}
		}
		recordMutated = true
		return nil
	})
	if err != nil {
		if recordMutated {
			var rollbackErr error
			if hadPrevFile {
				rollbackErr = atomicfile.Write(recordPath, prevRaw, 0o600)
			} else {
				rollbackErr = reims.RemoveNetworkRecord(vmDir)
			}
			if rollbackErr != nil {
				log.Printf("[macosdriver] rollback network record failed (%s): %v", vmDir, rollbackErr)
			}
		}
		if errors.Is(err, registry.ErrActiveVM) || errors.Is(err, registry.ErrSuspended) {
			return ErrFyRunVMRunning
		}
		return err
	}
	ClearManagedNetworkLedger(vmDir)
	return nil
}

// UpdateFyRunExtraArgs atomically rewrites vm.toml extra_args via transform.
func UpdateFyRunExtraArgs(ctx context.Context, dataRoot, vmDir string, transform func(string) string) (bool, error) {
	store := registry.Store{Dir: registry.Dir(dataRoot)}
	changed := false
	err := store.UpdateFyRunConfig(ctx, vmDir, func(doc registry.VMConfig) error {
		cur := fyDocExtraArgs(doc)
		next := transform(cur)
		if next == cur {
			return nil
		}
		changed = true
		return setFyDocExtraArgs(doc, next)
	})
	return changed, err
}
