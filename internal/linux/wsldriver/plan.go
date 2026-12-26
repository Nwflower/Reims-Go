package wsldriver

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/host"
)

// CreatePlan returns deterministic, read-only creation defaults for WSL,
// consuming the host WSL facility status (D6) without mutating WSL.
func (d *Driver) CreatePlan(_ context.Context, in driver.CreatePlanInput) (driver.CreatePlanSpec, error) {
	sourceMode := strings.ToLower(strings.TrimSpace(in.SourceMode))
	switch sourceMode {
	case "", "wsl-rootfs", "rootfs", "catalog":
		sourceMode = "wsl-rootfs"
	default:
		return driver.CreatePlanSpec{}, fmt.Errorf("unsupported WSL source mode %q (expected wsl-rootfs)", in.SourceMode)
	}

	hostReady := false
	reason := ""
	switch {
	case in.Host.WSL != nil:
		hostReady = in.Host.WSL.Ready
		reason = in.Host.WSL.Detail
	case d.opts.Commander != nil:
		hostReady = true
	default:
		st := host.ProbeWSL()
		hostReady = st != nil && st.Ready
		if st != nil {
			reason = st.Detail
		}
	}

	distroSlug := strings.ToLower(strings.TrimSpace(in.Distro))
	if distroSlug == "" {
		distroSlug = "ubuntu"
	}

	cpus := 2
	if in.Host.LogicalCPUs >= 8 {
		cpus = 4
	} else if in.Host.LogicalCPUs > 0 && in.Host.LogicalCPUs < cpus {
		cpus = in.Host.LogicalCPUs
	}

	memGB := 4
	if in.Host.TotalRAMGB > 0 {
		rec := int(host.RecommendedMemoryGB(in.Host))
		if rec > 0 && rec < memGB {
			memGB = rec
		}
	}

	return driver.CreatePlanSpec{
		SourceMode:           sourceMode,
		SupportedSourceModes: []string{"wsl-rootfs"},
		RecommendedName:      recommendUniqueName("wsl-"+distroSlug, in.ExistingNames),
		CPUs:                 cpus,
		Memory:               fmt.Sprintf("%dG", memGB),
		DiskSize:             "64G",
		DiskController:       "virtio",
		NetworkMode:          "nat",
		Network:              true,
		HostReady:            hostReady,
		HostReadinessReason:  reason,
		Options: map[string]any{
			"distro":      distroSlug,
			"wsl_version": 2,
		},
	}, nil
}

// requireRunnableTarget resolves any registered, non-system WSL distribution
// (including existing host/default distros such as Ubuntu) for non-destructive
// Start and Stop lifecycle operations.
func (d *Driver) requireRunnableTarget(ctx context.Context, name string) (*DistroEntry, error) {
	target := strings.TrimSpace(name)
	if target == "" {
		return nil, errors.New("WSL distribution name is required")
	}
	if isHardDeniedDistroName(target) {
		return nil, fmt.Errorf("%w: refusing operation on protected system distro %q", ErrUnmanagedDistro, target)
	}
	entries, err := d.listEntries(ctx)
	if err != nil {
		return nil, err
	}
	for i := range entries {
		if strings.EqualFold(entries[i].Name, target) {
			cp := entries[i]
			return &cp, nil
		}
	}
	return nil, fmt.Errorf("WSL distribution %q is not registered in WSL", target)
}

func (d *Driver) requireManagedTarget(ctx context.Context, name string) (vmRecord, string, *DistroEntry, error) {
	target := strings.TrimSpace(name)
	if target == "" {
		return vmRecord{}, "", nil, errors.New("WSL distribution name is required")
	}
	if isHardDeniedDistroName(target) {
		return vmRecord{}, "", nil, fmt.Errorf("%w: refusing operation on protected system distro %q", ErrUnmanagedDistro, target)
	}
	entries, err := d.listEntries(ctx)
	if err != nil {
		return vmRecord{}, "", nil, err
	}
	var liveEntry *DistroEntry
	for i := range entries {
		if strings.EqualFold(entries[i].Name, target) {
			cp := entries[i]
			liveEntry = &cp
			break
		}
	}
	rec, vmDir, found := d.findManagedRecord(target)
	if !found {
		if liveEntry != nil && liveEntry.Default {
			return vmRecord{}, "", nil, fmt.Errorf("%w: refusing operation on default host WSL distribution %q", ErrUnmanagedDistro, liveEntry.Name)
		}
		return vmRecord{}, "", nil, fmt.Errorf("%w: refusing operation on host WSL distribution %q (no valid owner marker under %s)", ErrUnmanagedDistro, target, VMRoot)
	}
	if !strings.EqualFold(rec.Name, target) || rec.DriverID != d.ID() {
		return vmRecord{}, "", nil, fmt.Errorf("%w: managed record mismatch for %q", ErrUnmanagedDistro, target)
	}
	vmsRoot := d.vmsRoot()
	if vmsRoot == "" || !isPathWithinRoot(vmDir, vmsRoot) || !sameCleanPath(rec.InstallDir, vmDir) {
		return vmRecord{}, "", nil, fmt.Errorf("%w: managed path %q escapes driver VM root", ErrUnmanagedDistro, vmDir)
	}

	lxssMap, lxErr := d.lxssInspector().Inspect(ctx)
	if lxErr != nil {
		return vmRecord{}, "", nil, fmt.Errorf("%w: cannot verify Lxss registry ownership for %q: %v", ErrUnmanagedDistro, target, lxErr)
	}
	if liveEntry != nil {
		if !strings.EqualFold(liveEntry.Name, rec.Name) {
			return vmRecord{}, "", nil, fmt.Errorf("%w: live distribution %q does not match managed record %q", ErrUnmanagedDistro, liveEntry.Name, rec.Name)
		}
		lx, hasLxss := lxssMap[strings.ToLower(liveEntry.Name)]
		if !d.verifyManagedOwnership(*liveEntry, rec, lx, hasLxss) {
			if liveEntry.Default {
				return vmRecord{}, "", nil, fmt.Errorf("%w: refusing operation on default host WSL distribution %q", ErrUnmanagedDistro, liveEntry.Name)
			}
			return vmRecord{}, "", nil, fmt.Errorf("%w: Lxss GUID/BasePath for %q does not match managed directory %q", ErrUnmanagedDistro, liveEntry.Name, vmDir)
		}
	}
	return rec, vmDir, liveEntry, nil
}

func (d *Driver) verifyManagedOwnership(e DistroEntry, rec vmRecord, lx LxssEntry, hasLxss bool) bool {
	if isHardDeniedDistroName(e.Name) {
		return false
	}
	if rec.Name == "" || !strings.EqualFold(e.Name, rec.Name) || rec.DriverID != d.ID() {
		return false
	}
	vmsRoot := d.vmsRoot()
	if vmsRoot == "" || rec.InstallDir == "" || !isPathWithinRoot(rec.InstallDir, vmsRoot) {
		return false
	}
	if !d.isOwnedDir(rec.InstallDir) {
		return false
	}
	// Fail closed: require verified Lxss registry metadata, non-empty matching GUID,
	// and canonical BasePath matching the managed install directory inside vmsRoot.
	// Note: WSL automatically marks the first imported distribution on a clean host
	// as default (*), so strict dual-proof ownership is evaluated before rejecting default.
	if !hasLxss || strings.TrimSpace(rec.LxssGUID) == "" || strings.TrimSpace(lx.GUID) == "" {
		return false
	}
	if !strings.EqualFold(strings.TrimSpace(lx.GUID), strings.TrimSpace(rec.LxssGUID)) {
		return false
	}
	if lx.BasePath == "" || !sameCleanPath(lx.BasePath, rec.InstallDir) || !isPathWithinRoot(lx.BasePath, vmsRoot) {
		return false
	}
	return true
}

func (d *Driver) buildVMInfo(e DistroEntry, rec vmRecord, lx LxssEntry, hasLxss bool, managed bool) driver.VMInfo {
	ready := e.State == "running"
	distroName := rec.Distro
	if distroName == "" {
		distroName = inferDistroFromName(e.Name)
	}
	arch := rec.Arch
	if arch == "" {
		arch = d.guestArch()
	}
	ownership := "host"
	dir := ""
	if managed {
		ownership = "reims-go"
		dir = rec.InstallDir
	}
	data := map[string]any{
		"managed":     managed,
		"ownership":   ownership,
		"wsl_version": e.Version,
		"wsl_default": e.Default,
		"wsl_distro":  e.Name,
	}
	if hasLxss && lx.GUID != "" {
		data["lxss_guid"] = lx.GUID
	}
	if rec.DefaultUser != "" && managed {
		data["default_user"] = rec.DefaultUser
	}
	var endpoints []driver.VMEndpoint
	ep := driver.VMEndpoint{
		Kind:   driver.EndpointWSL,
		Distro: e.Name,
		Ready:  ready,
	}
	if driver.ValidateEndpoint(ep) == nil {
		endpoints = []driver.VMEndpoint{ep}
	}
	return driver.VMInfo{
		Name:         e.Name,
		DriverID:     d.ID(),
		DriverName:   d.DisplayName().EnUS,
		State:        e.State,
		Directory:    dir,
		Network:      true,
		Capabilities: d.Capabilities(),
		DriverData:   data,
		GuestOS: &driver.GuestOSInfo{
			Family:  driver.GuestFamilyLinux,
			Distro:  distroName,
			Version: rec.Version,
			Arch:    arch,
		},
		Phase:     driver.PhaseNormal,
		Ready:     &ready,
		Endpoints: endpoints,
	}
}

func (d *Driver) loadManagedRecords() map[string]vmRecord {
	root := d.vmsRoot()
	if root == "" {
		return nil
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil
	}
	records := make(map[string]vmRecord)
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		vmDir := filepath.Join(root, entry.Name())
		if !d.isOwnedDir(vmDir) {
			continue
		}
		rec := d.readRecord(vmDir, entry.Name())
		records[strings.ToLower(rec.Name)] = rec
	}
	return records
}

func (d *Driver) findManagedRecord(name string) (vmRecord, string, bool) {
	root := d.vmsRoot()
	if root == "" {
		return vmRecord{}, "", false
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return vmRecord{}, "", false
	}
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		vmDir := filepath.Join(root, entry.Name())
		if !d.isOwnedDir(vmDir) {
			continue
		}
		rec := d.readRecord(vmDir, entry.Name())
		if rec.Name != "" && strings.EqualFold(rec.Name, name) {
			return rec, vmDir, true
		}
	}
	return vmRecord{}, "", false
}

func (d *Driver) isOwnedDir(vmDir string) bool {
	markerPath := filepath.Join(vmDir, driver.OwnerMarkerFile)
	if _, err := os.Stat(markerPath); err != nil {
		return false
	}
	return driver.ReadOwnerDriver(vmDir) == d.ID()
}

func (d *Driver) readRecord(vmDir, fallbackName string) vmRecord {
	rec := vmRecord{
		Name:       fallbackName,
		DriverID:   d.ID(),
		InstallDir: vmDir,
	}
	raw, err := os.ReadFile(filepath.Join(vmDir, recordFilename))
	if err == nil {
		var parsed vmRecord
		if json.Unmarshal(raw, &parsed) == nil {
			rec = parsed
			if rec.Name == "" {
				rec.Name = fallbackName
			}
			if rec.InstallDir == "" {
				rec.InstallDir = vmDir
			}
		}
	}
	return rec
}

func isHardDeniedDistroName(name string) bool {
	lower := strings.ToLower(strings.TrimSpace(name))
	return strings.HasPrefix(lower, "docker-desktop") || strings.HasPrefix(lower, "rancher-desktop")
}

func isPathWithinRoot(path, root string) bool {
	absRoot, err1 := filepath.Abs(normalizeLxssPath(root))
	absPath, err2 := filepath.Abs(normalizeLxssPath(path))
	if err1 != nil || err2 != nil {
		return false
	}
	rel, err := filepath.Rel(strings.ToLower(absRoot), strings.ToLower(absPath))
	if err != nil {
		return false
	}
	return rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(os.PathSeparator))
}

func sameCleanPath(a, b string) bool {
	absA, err1 := filepath.Abs(normalizeLxssPath(a))
	absB, err2 := filepath.Abs(normalizeLxssPath(b))
	if err1 != nil || err2 != nil {
		return strings.EqualFold(filepath.Clean(normalizeLxssPath(a)), filepath.Clean(normalizeLxssPath(b)))
	}
	return strings.EqualFold(filepath.Clean(absA), filepath.Clean(absB))
}

func inferDistroFromName(name string) string {
	lower := strings.ToLower(name)
	for _, known := range []string{"ubuntu", "debian", "alpine", "fedora", "arch", "opensuse", "suse", "kali", "alma", "rocky"} {
		if strings.Contains(lower, known) {
			return known
		}
	}
	return "linux"
}

func recommendUniqueName(base string, existing []string) string {
	taken := make(map[string]bool, len(existing))
	for _, n := range existing {
		if t := strings.TrimSpace(n); t != "" {
			taken[strings.ToLower(t)] = true
		}
	}
	if !taken[strings.ToLower(base)] {
		return base
	}
	for i := 2; ; i++ {
		cand := fmt.Sprintf("%s-%d", base, i)
		if !taken[strings.ToLower(cand)] {
			return cand
		}
	}
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if trimmed := strings.TrimSpace(v); trimmed != "" {
			return trimmed
		}
	}
	return ""
}

func stringOpt(m map[string]any, key string) string {
	if m == nil {
		return ""
	}
	v, ok := m[key]
	if !ok || v == nil {
		return ""
	}
	s, ok := v.(string)
	if !ok {
		return ""
	}
	return strings.TrimSpace(s)
}

func intOpt(m map[string]any, key string) (int, bool, error) {
	if m == nil {
		return 0, false, nil
	}
	raw, ok := m[key]
	if !ok || raw == nil {
		return 0, false, nil
	}
	switch v := raw.(type) {
	case int:
		return v, true, nil
	case int64:
		return int(v), true, nil
	case float64:
		if float64(int(v)) != v {
			return 0, true, errors.New("not an integer")
		}
		return int(v), true, nil
	case string:
		n, err := strconv.Atoi(strings.TrimSpace(v))
		if err != nil {
			return 0, true, err
		}
		return n, true, nil
	default:
		return 0, true, errors.New("not an integer")
	}
}

func writeDecoded(w io.Writer, raw []byte) {
	if w == nil || len(raw) == 0 {
		return
	}
	if text := decodeWSLOutput(raw); text != "" {
		_, _ = io.WriteString(w, text)
	}
}

func formatWSLError(op string, outBytes, errBytes []byte, err error) error {
	detail := strings.TrimSpace(decodeWSLOutput(errBytes))
	if detail == "" {
		detail = strings.TrimSpace(decodeWSLOutput(outBytes))
	}
	if detail != "" {
		return fmt.Errorf("%s: %s: %w", op, detail, err)
	}
	return fmt.Errorf("%s: %w", op, err)
}
