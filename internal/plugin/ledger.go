package plugin

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

const ArgLedgerFileName = ".reims-go-arg-ledger.json"

// AllowedQEMUOptionFamilies lists the QEMU argument families external plugins
// are allowed to contribute via StartIntent. File/socket/host-memory
// options (-drive, -chardev, -qmp, -fw_cfg, -object, -global) are restricted to
// compiled-in builtins via BuiltinOnlyQEMUOptionFamilies.
var AllowedQEMUOptionFamilies = map[string]bool{
	"-device":    true,
	"-machine":   true,
	"-no-reboot": true,
	"-netdev":    true,
	"-audiodev":  true,
	"-display":   true,
	"-usb":       true,
	"-smbios":    false, // never allow overriding SMBIOS
	"-rtc":       true,
}

// BuiltinOnlyQEMUOptionFamilies lists QEMU option families permitted ONLY for
// compiled-in builtins.
var BuiltinOnlyQEMUOptionFamilies = map[string]bool{
	"-cpu":     true,
	"-drive":   true,
	"-chardev": true,
	"-qmp":     true,
	"-fw_cfg":  true,
	"-global":  true,
	"-object":  true,
}

// AllowedHostEnvVars lists non-namespaced environment variables permitted in
// builtin/plugin StartIntents.
var AllowedHostEnvVars = map[string]bool{
	"REIMS_GO_DROP_URL":            true,
	"REIMS_GO_DROP_TOKEN":          true,
	"REIMS_GO_INPUT_URL":           true,
	"REIMS_GO_INPUT_TOKEN":         true,
	"REIMS_VGPU_LOG":               true,
	"REIMS_VGPU_WINDOW_FIXED_MODE": true,
	"VK_ICD_FILENAMES":             true,
	"SDL_VIDEODRIVER":              true,
}

// ArgFragment is one QEMU argument group contributed by a plugin.
type ArgFragment struct {
	PluginID string   `json:"plugin_id"`
	Key      string   `json:"key"`      // logical group key (e.g. "reimshelp", "reimstools", "kernel-irqchip", "win10-reboot")
	Tokens   []string `json:"tokens"`   // tokenized QEMU args (e.g. ["-machine", "kernel-irqchip=off"])
	Priority int      `json:"priority"` // higher priority wins conflicts
	Builtin  bool     `json:"builtin,omitempty"`
}

// PostStartAction represents a host-controlled action requested by vm.beforeStart.
type PostStartAction struct {
	PluginID string         `json:"plugin_id"`
	Kind     string         `json:"kind"` // e.g. "qmp.watch_cold_reboot", "guesttools.sync", "notify"
	Params   map[string]any `json:"params,omitempty"`
}

// StartIntent is the structured output of a vm.beforeStart hook.
// Plugins never call `reims-ctl` directly; they return intents merged by host.
type StartIntent struct {
	PluginID    string            `json:"plugin_id"`
	Args        []ArgFragment     `json:"args,omitempty"`
	ClearKeys   []string          `json:"clear_keys,omitempty"` // explicitly clear owned fragments
	Env         map[string]string `json:"env,omitempty"`
	Warnings    []string          `json:"warnings,omitempty"`
	BlockReason string            `json:"block_reason,omitempty"`
	PostStart   []PostStartAction `json:"post_start,omitempty"`
}

// MergeOwners moves the fragments recorded for each ID in from over to owner
// to, so fragments written by plugins that were merged into another one are
// carried forward instead of being stripped as belonging to a gone plugin.
// It reports whether anything moved.
func (l *ArgLedger) MergeOwners(from []string, to string) bool {
	if l == nil || l.Owners == nil {
		return false
	}
	moved := false
	for _, id := range from {
		frags, ok := l.Owners[id]
		if !ok || id == to {
			continue
		}
		have := map[string]bool{}
		for _, f := range l.Owners[to] {
			have[f.Key] = true
		}
		for _, f := range frags {
			if have[f.Key] {
				continue
			}
			f.PluginID = to
			l.Owners[to] = append(l.Owners[to], f)
		}
		delete(l.Owners, id)
		moved = true
	}
	return moved
}

// MoveOwnerKeys moves only the named fragments from one owner to another.
// Unlike MergeOwners it leaves unrelated fragments with their original owner.
func (l *ArgLedger) MoveOwnerKeys(from, to string, keys []string) bool {
	if l == nil || l.Owners == nil || from == to {
		return false
	}
	wanted := make(map[string]bool, len(keys))
	for _, key := range keys {
		wanted[key] = true
	}
	var remain, move []ArgFragment
	for _, f := range l.Owners[from] {
		if wanted[f.Key] {
			move = append(move, f)
		} else {
			remain = append(remain, f)
		}
	}
	if len(move) == 0 {
		return false
	}
	have := map[string]bool{}
	for _, f := range l.Owners[to] {
		have[f.Key] = true
	}
	for _, f := range move {
		if have[f.Key] {
			continue
		}
		f.PluginID = to
		l.Owners[to] = append(l.Owners[to], f)
	}
	if len(remain) == 0 {
		delete(l.Owners, from)
	} else {
		l.Owners[from] = remain
	}
	return true
}

// ArgLedger persists plugin-owned QEMU arg fragments in a VM directory so that
// disabling/uninstalling a plugin strips its exact fragments while NEVER
// touching unowned user `--extra-args`.
type ArgLedger struct {
	Version int                      `json:"version"`
	Owners  map[string][]ArgFragment `json:"owners"` // pluginID -> fragments
}

// LoadArgLedger reads `<vmDir>/.reims-go-arg-ledger.json`. Missing file returns empty ledger.
func LoadArgLedger(vmDir string) (*ArgLedger, error) {
	if strings.TrimSpace(vmDir) == "" {
		return &ArgLedger{Version: 1, Owners: map[string][]ArgFragment{}}, nil
	}
	p := filepath.Join(vmDir, ArgLedgerFileName)
	raw, err := os.ReadFile(p)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return &ArgLedger{Version: 1, Owners: map[string][]ArgFragment{}}, nil
		}
		return nil, err
	}
	var ledger ArgLedger
	if err := json.Unmarshal(raw, &ledger); err != nil {
		return nil, fmt.Errorf("parse arg ledger: %w", err)
	}
	if ledger.Owners == nil {
		ledger.Owners = map[string][]ArgFragment{}
	}
	if ledger.Version == 0 {
		ledger.Version = 1
	}
	return &ledger, nil
}

// SaveArgLedger atomically writes `<vmDir>/.reims-go-arg-ledger.json`.
func SaveArgLedger(vmDir string, ledger *ArgLedger) error {
	if strings.TrimSpace(vmDir) == "" || ledger == nil {
		return nil
	}
	if err := os.MkdirAll(vmDir, 0o755); err != nil {
		return err
	}
	ledger.Version = 1
	raw, err := json.MarshalIndent(ledger, "", "  ")
	if err != nil {
		return err
	}
	target := filepath.Join(vmDir, ArgLedgerFileName)
	f, err := os.CreateTemp(vmDir, ArgLedgerFileName+".*.tmp")
	if err != nil {
		return err
	}
	tmp := f.Name()
	if _, err := f.Write(append(raw, '\n')); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := f.Sync(); err != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, target); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

// ReconcileResult holds the merged extra-args, env vars, warnings, and post-start actions.
type ReconcileResult struct {
	ExtraArgs string
	Changed   bool
	Env       []string
	Warnings  []string
	PostStart []PostStartAction
}

// validateSingleShellToken ensures a fragment token cannot split into multiple
// QEMU arguments when joined with spaces (blocking whitespace/quote injection).
func validateSingleShellToken(tok string) error {
	if tok == "" {
		return errors.New("empty QEMU argument token")
	}
	if strings.ContainsAny(tok, "\r\n\x00") {
		return fmt.Errorf("QEMU argument token %q contains control characters", tok)
	}
	first := tok[0]
	if first == '"' || first == '\'' {
		if len(tok) < 2 || tok[len(tok)-1] != first {
			return fmt.Errorf("QEMU argument token %q has unbalanced quotes", tok)
		}
		inner := tok[1 : len(tok)-1]
		if first == '\'' {
			if strings.ContainsRune(inner, '\'') {
				return fmt.Errorf("QEMU argument token %q contains nested single quote", tok)
			}
		} else {
			escaped := false
			for i := 0; i < len(inner); i++ {
				if escaped {
					escaped = false
					continue
				}
				if inner[i] == '\\' {
					escaped = true
					continue
				}
				if inner[i] == '"' {
					return fmt.Errorf("QEMU argument token %q contains unescaped double quote", tok)
				}
			}
			if escaped {
				return fmt.Errorf("QEMU argument token %q ends with dangling escape", tok)
			}
		}
	} else {
		if strings.ContainsAny(tok, " \t\"'") {
			return fmt.Errorf("QEMU argument token %q contains unquoted whitespace or quotes", tok)
		}
	}
	resplit := SplitShellTokens(tok)
	if len(resplit) != 1 || resplit[0] != tok {
		return fmt.Errorf("QEMU argument token %q does not round-trip as a single token", tok)
	}
	return nil
}

// ValidateArgFragment checks that every token is a single shell-safe token and
// every flag belongs to the host allowlist.
func ValidateArgFragment(frag ArgFragment) error {
	if len(frag.Tokens) == 0 {
		return nil
	}
	for _, tok := range frag.Tokens {
		if err := validateSingleShellToken(tok); err != nil {
			return err
		}
	}
	for i := 0; i < len(frag.Tokens); i++ {
		tok := frag.Tokens[i]
		if !strings.HasPrefix(tok, "-") {
			return fmt.Errorf("unexpected positional QEMU argument %q", tok)
		}
		flagName := tok
		hasEq := false
		var inlineVal string
		if eq := strings.IndexByte(flagName, '='); eq > 0 {
			inlineVal = flagName[eq+1:]
			flagName = flagName[:eq]
			hasEq = true
		}
		if flagName == "-smbios" {
			if !frag.Builtin {
				return fmt.Errorf("QEMU option %q is not in plugin allowlist", flagName)
			}
			val := inlineVal
			if !hasEq {
				if i+1 >= len(frag.Tokens) || strings.HasPrefix(frag.Tokens[i+1], "-") {
					return fmt.Errorf("QEMU option %q requires a value token", flagName)
				}
				val = frag.Tokens[i+1]
				i++
			}
			if err := validateBuiltinSMBIOSType17(val); err != nil {
				return err
			}
			continue
		}
		allowed, exists := AllowedQEMUOptionFamilies[flagName]
		if (!exists || !allowed) && !(frag.Builtin && BuiltinOnlyQEMUOptionFamilies[flagName]) {
			return fmt.Errorf("QEMU option %q is not in plugin allowlist", flagName)
		}
		// Value-taking flags without '=' must carry their argument value in this fragment.
		if flagName != "-no-reboot" && flagName != "-usb" && !hasEq {
			if i+1 >= len(frag.Tokens) || strings.HasPrefix(frag.Tokens[i+1], "-") {
				return fmt.Errorf("QEMU option %q requires a value token", flagName)
			}
			i++
		}
	}
	return nil
}

// validateBuiltinSMBIOSType17 enforces that compiled-in builtins may only pass
// `-smbios type=17,speed=<1..65535>[,memory_type=<1..255>]` — never Type 1/2/3
// or sensitive identity fields such as serial/uuid/manufacturer.
func validateBuiltinSMBIOSType17(val string) error {
	if val == "" || strings.ContainsAny(val, " \t\"'\r\n\x00") {
		return fmt.Errorf("disallowed -smbios value %q", val)
	}
	var sawType17, sawSpeed bool
	seen := map[string]bool{}
	for _, part := range strings.Split(val, ",") {
		k, v, ok := strings.Cut(part, "=")
		if !ok || k == "" || v == "" || seen[k] {
			return fmt.Errorf("invalid -smbios type=17 option %q", part)
		}
		seen[k] = true
		switch k {
		case "type":
			if v != "17" {
				return fmt.Errorf("builtin -smbios only allows type=17, got %q", part)
			}
			sawType17 = true
		case "speed":
			n, err := strconv.Atoi(v)
			if err != nil || n <= 0 || n > 65535 {
				return fmt.Errorf("invalid -smbios speed %q", v)
			}
			sawSpeed = true
		case "memory_type":
			n, err := strconv.Atoi(v)
			if err != nil || n <= 0 || n > 255 {
				return fmt.Errorf("invalid -smbios memory_type %q", v)
			}
		default:
			return fmt.Errorf("disallowed -smbios field %q", k)
		}
	}
	if !sawType17 || !sawSpeed {
		return fmt.Errorf("builtin -smbios requires type=17 and speed, got %q", val)
	}
	return nil
}

// ValidateEnvKey checks whether pluginID is allowed to set envKey.
// Shared host env vars (e.g. VK_ICD_FILENAMES, REIMS_GO_INPUT_*) are restricted
// to built-in plugins; external plugins may only set their own REIMS_PLUGIN_<ID>_* namespace.
func ValidateEnvKey(pluginID, envKey string) bool {
	if envKey == "" || strings.ContainsAny(envKey, "=\r\n\x00") {
		return false
	}
	if strings.HasPrefix(pluginID, "builtin.") && AllowedHostEnvVars[envKey] {
		return true
	}
	prefix := "REIMS_PLUGIN_" + sanitizeEnvPrefix(pluginID) + "_"
	return strings.HasPrefix(envKey, prefix)
}

func sanitizeEnvPrefix(pluginID string) string {
	var b strings.Builder
	for _, r := range strings.ToUpper(pluginID) {
		if (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	return b.String()
}

// UserExtraArgs returns the portion of currentExtraArgs that is NOT owned by
// any fragment currently recorded in ledger.
func UserExtraArgs(currentExtraArgs string, ledger *ArgLedger) string {
	return strings.Join(stripOwnedTokens(SplitShellTokens(currentExtraArgs), ledger), " ")
}

// ReconcileStartIntents strips previously owned fragments from currentExtraArgs
// (preserving ALL unowned user args), arbitrates conflicts across new intents,
// validates option allowlists & env prefixes, updates the ledger, and returns
// the single merged extra-args string ready for one `reims-ctl set` call (§4.4).
func ReconcileStartIntents(currentExtraArgs string, ledger *ArgLedger, activePlugins map[string]bool, intents []StartIntent) ReconcileResult {
	return reconcileStartIntents(currentExtraArgs, ledger, activePlugins, "", intents)
}

// ReconcileStartIntentsForDriver additionally grants the owning driver control
// of its own VM, without trusting other external plugins by ID prefix.
func ReconcileStartIntentsForDriver(currentExtraArgs string, ledger *ArgLedger, activePlugins map[string]bool, driverOwner string, intents []StartIntent) ReconcileResult {
	return reconcileStartIntents(currentExtraArgs, ledger, activePlugins, driverOwner, intents)
}

func reconcileStartIntents(currentExtraArgs string, ledger *ArgLedger, activePlugins map[string]bool, driverOwner string, intents []StartIntent) ReconcileResult {
	if ledger == nil {
		ledger = &ArgLedger{Version: 1, Owners: map[string][]ArgFragment{}}
	}
	if ledger.Owners == nil {
		ledger.Owners = map[string][]ArgFragment{}
	}

	userTokens := stripOwnedTokens(SplitShellTokens(currentExtraArgs), ledger)

	if activePlugins != nil {
		for pid := range ledger.Owners {
			if !activePlugins[pid] {
				delete(ledger.Owners, pid)
			}
		}
	}

	var res ReconcileResult
	// Track chosen fragments per logical key for conflict arbitration.
	type winner struct {
		frag ArgFragment
	}
	byKey := make(map[string]winner)
	envMap := make(map[string]string)

	// Carry forward existing active plugins' fragments unless replaced/cleared.
	newOwners := make(map[string][]ArgFragment)
	for pid, frags := range ledger.Owners {
		cp := make([]ArgFragment, len(frags))
		copy(cp, frags)
		newOwners[pid] = cp
	}

	for _, intent := range intents {
		pid := intent.PluginID
		isOwner := driverOwner != "" && pid == driverOwner
		isBuiltin := isOwner || strings.HasPrefix(pid, "builtin.")
		res.Warnings = append(res.Warnings, intent.Warnings...)
		for _, ps := range intent.PostStart {
			if !isBuiltin && (ps.Kind == "qmp.watch_cold_reboot" || ps.Kind == "guesttools.sync") {
				res.Warnings = append(res.Warnings, fmt.Sprintf("plugin %s post-start action %q rejected (builtin only)", pid, ps.Kind))
				continue
			}
			ps.PluginID = pid
			res.PostStart = append(res.PostStart, ps)
		}

		if len(intent.ClearKeys) > 0 {
			clearSet := make(map[string]bool, len(intent.ClearKeys))
			for _, k := range intent.ClearKeys {
				clearSet[k] = true
			}
			kept := newOwners[pid][:0]
			for _, f := range newOwners[pid] {
				if !clearSet[f.Key] {
					kept = append(kept, f)
				}
			}
			if len(kept) == 0 {
				delete(newOwners, pid)
			} else {
				newOwners[pid] = kept
			}
		}

		if len(intent.Args) > 0 {
			// Replace keys provided by this intent for pid.
			providedKeys := make(map[string]bool, len(intent.Args))
			var valid []ArgFragment
			for _, frag := range intent.Args {
				frag.PluginID = pid
				if isOwner {
					frag.Builtin = true
				} else if !isBuiltin {
					frag.Builtin = false
				}
				if err := ValidateArgFragment(frag); err != nil {
					res.Warnings = append(res.Warnings, fmt.Sprintf("plugin %s arg rejected: %v", pid, err))
					continue
				}
				providedKeys[frag.Key] = true
				valid = append(valid, frag)
			}
			var mergedOwner []ArgFragment
			for _, existing := range newOwners[pid] {
				if !providedKeys[existing.Key] {
					mergedOwner = append(mergedOwner, existing)
				}
			}
			mergedOwner = append(mergedOwner, valid...)
			if len(mergedOwner) > 0 {
				newOwners[pid] = mergedOwner
			}
		}

		for k, v := range intent.Env {
			if !ValidateEnvKey(pid, k) && !(isOwner && AllowedHostEnvVars[k]) {
				res.Warnings = append(res.Warnings, fmt.Sprintf("plugin %s env %q rejected (outside namespace/allowlist)", pid, k))
				continue
			}
			envMap[k] = v
		}
	}

	// Arbitrate conflicts across plugins for the same logical key (builtin or higher priority wins).
	pluginIDs := make([]string, 0, len(newOwners))
	for pid := range newOwners {
		pluginIDs = append(pluginIDs, pid)
	}
	sort.Strings(pluginIDs)

	var unkeyed []ArgFragment
	for _, pid := range pluginIDs {
		for _, frag := range newOwners[pid] {
			if frag.Key == "" {
				unkeyed = append(unkeyed, frag)
				continue
			}
			prev, exists := byKey[frag.Key]
			if !exists {
				byKey[frag.Key] = winner{frag: frag}
				continue
			}
			if fragWins(frag, prev.frag) {
				res.Warnings = append(res.Warnings, fmt.Sprintf("QEMU option conflict on %q: %s overrode %s", frag.Key, frag.PluginID, prev.frag.PluginID))
				byKey[frag.Key] = winner{frag: frag}
			} else {
				res.Warnings = append(res.Warnings, fmt.Sprintf("QEMU option conflict on %q: %s kept over %s", frag.Key, prev.frag.PluginID, frag.PluginID))
			}
		}
	}

	ledger.Owners = make(map[string][]ArgFragment)
	keys := make([]string, 0, len(byKey))
	for k := range byKey {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	finalTokens := append([]string(nil), userTokens...)
	for _, k := range keys {
		w := byKey[k].frag
		ledger.Owners[w.PluginID] = append(ledger.Owners[w.PluginID], w)
		finalTokens = append(finalTokens, w.Tokens...)
	}
	for _, f := range unkeyed {
		ledger.Owners[f.PluginID] = append(ledger.Owners[f.PluginID], f)
		finalTokens = append(finalTokens, f.Tokens...)
	}

	if len(envMap) > 0 {
		envKeys := make([]string, 0, len(envMap))
		for k := range envMap {
			envKeys = append(envKeys, k)
		}
		sort.Strings(envKeys)
		for _, k := range envKeys {
			res.Env = append(res.Env, k+"="+envMap[k])
		}
	}

	res.ExtraArgs = strings.TrimSpace(strings.Join(finalTokens, " "))
	res.Changed = strings.TrimSpace(currentExtraArgs) != res.ExtraArgs
	return res
}

// StripPluginFromArgs removes all fragments owned by pluginID from currentExtraArgs
// and updates ledger, leaving user args and other plugins' args intact.
func StripPluginFromArgs(currentExtraArgs string, ledger *ArgLedger, pluginID string) (string, bool) {
	if ledger == nil || len(ledger.Owners[pluginID]) == 0 {
		return strings.TrimSpace(currentExtraArgs), false
	}
	sub := &ArgLedger{Owners: map[string][]ArgFragment{pluginID: ledger.Owners[pluginID]}}
	tokens := stripOwnedTokens(SplitShellTokens(currentExtraArgs), sub)
	delete(ledger.Owners, pluginID)
	next := strings.TrimSpace(strings.Join(tokens, " "))
	return next, next != strings.TrimSpace(currentExtraArgs)
}

func fragWins(candidate, existing ArgFragment) bool {
	if candidate.Builtin != existing.Builtin {
		return candidate.Builtin
	}
	if candidate.Priority != existing.Priority {
		return candidate.Priority > existing.Priority
	}
	return candidate.PluginID < existing.PluginID
}

func stripOwnedTokens(tokens []string, ledger *ArgLedger) []string {
	if len(tokens) == 0 || ledger == nil || len(ledger.Owners) == 0 {
		return tokens
	}
	// Collect all owned token sequences to remove.
	var seqs [][]string
	for _, frags := range ledger.Owners {
		for _, f := range frags {
			if len(f.Tokens) > 0 {
				seqs = append(seqs, f.Tokens)
			}
		}
	}
	if len(seqs) == 0 {
		return tokens
	}
	// Match longest sequences first so composite fragments don't partially match.
	// Remove at most one occurrence per recorded fragment so a user's hand-written
	// duplicate flag (e.g. `-no-reboot`) is preserved.
	sort.Slice(seqs, func(i, j int) bool {
		return len(seqs[i]) > len(seqs[j])
	})
	used := make([]bool, len(seqs))
	out := make([]string, 0, len(tokens))
	for i := 0; i < len(tokens); {
		matched := false
		for idx, seq := range seqs {
			if used[idx] {
				continue
			}
			if i+len(seq) <= len(tokens) && tokensEqual(tokens[i:i+len(seq)], seq) {
				used[idx] = true
				i += len(seq)
				matched = true
				break
			}
		}
		if !matched {
			out = append(out, tokens[i])
			i++
		}
	}
	return out
}

func tokensEqual(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] && unquoteShellToken(a[i]) != unquoteShellToken(b[i]) {
			return false
		}
	}
	return true
}

// reims-ctl can add shell quotes when it renders stored arguments. Compare
// their contents without changing the original spelling of unowned tokens.
func unquoteShellToken(token string) string {
	if len(token) < 2 || token[0] != token[len(token)-1] {
		return token
	}
	quote, value := token[0], token[1:len(token)-1]
	switch quote {
	case '\'':
		if !strings.ContainsRune(value, '\'') {
			return value
		}
	case '"':
		if !strings.ContainsAny(value, "\\\"") {
			return value
		}
	}
	return token
}

// SplitShellTokens splits a QEMU extra-args string preserving quoted tokens.
func SplitShellTokens(s string) []string {
	var out []string
	var cur strings.Builder
	var quote byte
	for i := 0; i < len(s); i++ {
		c := s[i]
		if quote != 0 {
			cur.WriteByte(c)
			if c == quote {
				quote = 0
			}
			continue
		}
		if c == '\'' || c == '"' {
			quote = c
			cur.WriteByte(c)
			continue
		}
		if c == ' ' || c == '\t' || c == '\n' || c == '\r' {
			if cur.Len() > 0 {
				out = append(out, cur.String())
				cur.Reset()
			}
			continue
		}
		cur.WriteByte(c)
	}
	if cur.Len() > 0 {
		out = append(out, cur.String())
	}
	return out
}
