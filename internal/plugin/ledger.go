package plugin

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/Nwflower/reims-go/internal/plugin/launch"
)

// PermRawLaunchArgs gates exact QEMU token groups independently of vm:intent.
const PermRawLaunchArgs = "vm:raw-args"

const ArgLedgerFileName = launch.ArgLedgerFileName

type ArgFragment = launch.ArgFragment
type StartIntent = launch.StartIntent
type PortForward = launch.PortForward
type ArgLedger = launch.ArgLedger
type PostStartAction = launch.PostStartAction
type ReconcileResult = launch.ReconcileResult

func ValidateEnvKey(id, key string) bool             { return launch.ValidateEnvKey(id, key) }
func ValidateArgFragment(f ArgFragment) error        { return launch.ValidateArgFragment(f) }
func LoadArgLedger(dir string) (*ArgLedger, error)   { return launch.LoadArgLedger(dir) }
func SaveArgLedger(dir string, l *ArgLedger) error   { return launch.SaveArgLedger(dir, l) }
func UserExtraArgs(args string, l *ArgLedger) string { return launch.UserExtraArgs(args, l) }
func ReconcileStartIntentsForDriver(args string, l *ArgLedger, active map[string]bool, owner string, intents []StartIntent) ReconcileResult {
	return launch.ReconcileStartIntentsForDriver(args, l, active, owner, intents)
}

// Sidecars may select only predeclared token groups. L1 rules declare theirs inline.
func (m Manifest) rawGroups() [][]string {
	groups := slices.Clone(m.Contributes.RawLaunchArgs)
	for _, rule := range m.Contributes.RuleHooks {
		for _, a := range rule.Actions {
			if a.Kind == "append_args" {
				groups = append(groups, a.Tokens)
			}
		}
	}
	return groups
}

func (m Manifest) rawStrings() []string {
	var out []string
	for _, g := range m.rawGroups() {
		out = append(out, strings.Join(g, " "))
	}
	return out
}

func (m Manifest) rawHash() string {
	groups := m.rawGroups()
	if len(groups) == 0 {
		return ""
	}
	// JSON preserves token and group boundaries, order and multiplicity.
	data, _ := json.Marshal(groups)
	return fmt.Sprintf("%x", sha256.Sum256(data))
}

func (m Manifest) validateLaunchPolicy() error {
	if len(m.Contributes.PortForwards) > 0 && !slices.Contains(m.Permissions, "vm:intent") {
		return fmt.Errorf("portForwards requires vm:intent")
	}
	for _, p := range m.Contributes.PortForwards {
		if err := p.Validate(); err != nil {
			return err
		}
	}
	for _, g := range m.rawGroups() {
		if len(g) == 0 {
			return fmt.Errorf("empty raw launch argument group")
		}
		if err := ValidateArgFragment(ArgFragment{Tokens: g}); err != nil {
			return err
		}
		if !slices.Contains(m.Permissions, PermRawLaunchArgs) {
			return fmt.Errorf("raw launch arguments require %s", PermRawLaunchArgs)
		}
	}
	for _, h := range m.Contributes.Hooks {
		if h.OnFailure != "" && h.OnFailure != "ignore" && h.OnFailure != "block" {
			return fmt.Errorf("unsupported hook onFailure %q", h.OnFailure)
		}
		if h.OnFailure == "block" && !h.Blocking {
			return fmt.Errorf("onFailure block requires blocking")
		}
		if h.Blocking && (h.Event != EventVMBeforeStart || !slices.Contains(m.Permissions, "vm:intent")) {
			return fmt.Errorf("blocking requires vm.beforeStart and vm:intent")
		}
	}
	return nil
}

func (b *HookBus) authorizeIntent(hr *HookRegistration, in *StartIntent) error {
	if hr.Builtin {
		return nil
	}
	if b.reg == nil {
		return fmt.Errorf("no plugin registry")
	}
	b.reg.mu.RLock()
	defer b.reg.mu.RUnlock()
	entry := b.reg.entries[hr.PluginID]
	if entry == nil || entry.def.NeedsApproval {
		return fmt.Errorf("plugin not authorized")
	}
	def := entry.def
	if len(in.Env)+len(in.PostStart)+len(in.ClearKeys)+len(in.PortForwards) > 0 || in.BlockReason != "" {
		if !slices.Contains(def.Manifest.Permissions, "vm:intent") {
			return fmt.Errorf("missing vm:intent")
		}
	}
	for _, p := range in.PortForwards {
		if err := p.Validate(); err != nil {
			return err
		}
	}
	if len(in.Args) == 0 {
		return nil
	}
	if !slices.Contains(def.Manifest.Permissions, PermRawLaunchArgs) || !slices.Contains(def.ApprovedPermissions, PermRawLaunchArgs) || def.ApprovedRawArgsHash != def.Manifest.rawHash() {
		return fmt.Errorf("unapproved %s", PermRawLaunchArgs)
	}
	groups := def.Manifest.rawGroups()
	for i := range in.Args {
		f := &in.Args[i]
		f.Builtin = false
		f.PluginID = hr.PluginID
		if err := ValidateArgFragment(*f); err != nil {
			return err
		}
		idx := slices.IndexFunc(groups, func(g []string) bool { return slices.Equal(g, f.Tokens) })
		if idx < 0 {
			return fmt.Errorf("undeclared raw launch arguments")
		}
		groups = slices.Delete(groups, idx, idx+1)
	}
	return nil
}
