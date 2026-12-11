package plugin

import (
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// LoadStaticRuntimeKinds performs a fast, side-effect-free scan of enabled,
// compatible, and approved plugins under dataRoot to collect declared runtime
// kinds for CLI commands without starting sidecars or the desktop plugin manager.
func LoadStaticRuntimeKinds(dataRoot, hostVersion string) []RuntimeKindContribution {
	if strings.TrimSpace(dataRoot) == "" {
		return nil
	}
	layout := NewPluginsLayout(dataRoot)
	if DidLastStartupCrash(layout.Root) {
		return nil
	}
	st, err := NewStateStore(layout.Root).Load()
	if err != nil || st == nil || len(st.Plugins) == 0 {
		return nil
	}

	type candidate struct {
		id   string
		dir  string
		rec  *PluginRecord
		rank int
	}
	var candidates []candidate
	for id, rec := range st.Plugins {
		if rec == nil || !rec.Enabled || rec.Source == SourceBuiltin || rec.Source == SourceBundled {
			continue
		}
		var dir string
		if rec.Source == SourceDevLink {
			if !st.DeveloperMode || strings.TrimSpace(rec.DevPath) == "" {
				continue
			}
			dir = rec.DevPath
		} else {
			if rec.Version == "" || !reReverseDomainID.MatchString(id) {
				continue
			}
			if _, err := ParseSemVer(rec.Version); err != nil {
				continue
			}
			safeDir, err := safeJoin(layout.PkgsDir(), id+"/"+rec.Version)
			if err != nil {
				continue
			}
			dir = safeDir
		}
		candidates = append(candidates, candidate{
			id:   id,
			dir:  dir,
			rec:  rec,
			rank: localeTrustRank(rec.Source, rec.Trust),
		})
	}
	sort.Slice(candidates, func(i, j int) bool {
		if candidates[i].rank != candidates[j].rank {
			return candidates[i].rank < candidates[j].rank
		}
		return candidates[i].id < candidates[j].id
	})

	byKind := make(map[string]RuntimeKindContribution)
	for _, c := range candidates {
		raw, err := os.ReadFile(filepath.Join(c.dir, "plugin.json"))
		if err != nil {
			continue
		}
		var man Manifest
		if json.Unmarshal(raw, &man) != nil || len(man.Contributes.RuntimeKinds) == 0 {
			continue
		}
		if c.id != "" && man.ID != c.id {
			continue
		}
		if err := ValidateManifest(man, hostVersion, false); err != nil {
			continue
		}
		trust := c.rec.Trust
		if trust == "" {
			trust = TrustCommunity
		}
		if c.rec.Source == SourceDevLink {
			trust = TrustDev
		}
		_, _, entryHash, err := resolveManifestEntry(man, c.dir, false)
		if err != nil {
			continue
		}
		if computeNeedsApproval(man, trust, c.rec.ApprovedPermissions, c.rec.ApprovedEntryHash, entryHash) {
			continue
		}
		for _, rk := range man.Contributes.RuntimeKinds {
			rk.Kind = strings.TrimSpace(rk.Kind)
			rk.ControlExecutable = strings.TrimSpace(rk.ControlExecutable)
			rk.UtilityExecutable = strings.TrimSpace(rk.UtilityExecutable)
			rk.ControlQemuEnv = strings.TrimSpace(rk.ControlQemuEnv)
			if rk.Kind == "" || !validRuntimeKindContribution(rk) {
				continue
			}
			if _, exists := byKind[rk.Kind]; exists {
				continue
			}
			rk.PluginID = c.id
			byKind[rk.Kind] = rk
		}
	}
	out := make([]RuntimeKindContribution, 0, len(byKind))
	for _, rk := range byKind {
		out = append(out, rk)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Kind < out[j].Kind })
	return out
}
