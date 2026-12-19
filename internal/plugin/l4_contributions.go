package plugin

import (
	"fmt"
	"io/fs"
	"strings"
)

// L4Entry describes one sandboxed iframe UI entry point declared by a plugin
// manifest (panels, views, or iframe-backed image sources).
type L4Entry struct {
	Kind  string // "panel" | "view" | "imageSource"
	ID    string
	Entry string
}

// The iframe URL is package-relative. Some manifests already include panelDir.
func (m Manifest) l4EntryPath(entry string) string {
	entry = strings.TrimSpace(entry)
	if entry == "" {
		entry = "index.html"
	}
	dir := normalizeRel(m.Entry.PanelDir)
	if dir == "" || strings.HasPrefix(entry, dir+"/") {
		return entry
	}
	return dir + "/" + entry
}

func (m Manifest) checkL4File(root, rel string) error {
	// Match the path segments accepted by the iframe URL builder and asset server.
	if !fs.ValidPath(rel) || strings.Contains(rel, "..") {
		return fmt.Errorf("invalid panel asset path %q", rel)
	}
	dir := normalizeRel(m.Entry.PanelDir)
	panelRoot, err := safeJoin(root, dir)
	if err != nil {
		return err
	}
	return validateSafeManifestAsset(strings.TrimPrefix(rel, dir+"/"), panelRoot)
}

// ManifestL4Entries returns package-relative paths for all iframe-backed L4 entries.
// Native image sources (Native != "") are host-rendered and omitted here.
func ManifestL4Entries(m Manifest) []L4Entry {
	var out []L4Entry
	for _, panel := range m.Contributes.Panels {
		out = append(out, L4Entry{Kind: "panel", ID: panel.ID, Entry: m.l4EntryPath(panel.Entry)})
	}
	for _, view := range m.Contributes.Views {
		if strings.TrimSpace(view.Entry) != "" {
			out = append(out, L4Entry{Kind: "view", ID: view.ID, Entry: m.l4EntryPath(view.Entry)})
		}
	}
	for _, src := range m.Contributes.ImageSources {
		if strings.TrimSpace(src.Native) != "" {
			continue
		}
		out = append(out, L4Entry{Kind: "imageSource", ID: src.ID, Entry: m.l4EntryPath(src.Entry)})
	}
	return out
}

// HasActiveL4Surface reports whether pluginID currently owns an active
// sandboxed L4 iframe surface (panel, view, or iframe-backed image source).
func (r *Registry) HasActiveL4Surface(pluginID string) bool {
	for _, p := range r.Panels("") {
		if p.PluginID == pluginID {
			return true
		}
	}
	for _, v := range r.Views("") {
		if v.PluginID == pluginID {
			return true
		}
	}
	for _, src := range r.ImageSources() {
		if src.PluginID == pluginID && strings.TrimSpace(src.Native) == "" {
			return true
		}
	}
	return false
}

// AuthSnapshot returns a read-only snapshot of pluginID's authorization fields
// (state, source, approval status, declared and approved permissions) under a
// single read lock without invoking the in-use probe (which may RPC back into
// a starting Sidecar and deadlock on startMu).
func (r *Registry) AuthSnapshot(pluginID string) (PluginInfo, bool) {
	info, _, ok := r.authSnapshotWithPhase(pluginID)
	return info, ok
}

func (r *Registry) authSnapshotWithPhase(pluginID string) (PluginInfo, bool, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	e, ok := r.entries[pluginID]
	if !ok {
		return PluginInfo{}, false, false
	}
	return r.entryToInfoLocked(e), e.activating, true
}

func (r *Registry) setActivating(pluginID string, active bool) {
	r.mu.Lock()
	if e, ok := r.entries[pluginID]; ok {
		e.activating = active
	}
	r.mu.Unlock()
}
