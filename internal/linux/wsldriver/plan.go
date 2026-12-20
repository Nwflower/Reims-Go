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
	if sourceMode == "" {
		sourceMode = "rootfs"
	}
	switch sourceMode {
	case "rootfs", "catalog":
	default:
		return driver.CreatePlanSpec{}, fmt.Errorf("unsupported WSL source mode %q (expected rootfs or catalog)", in.SourceMode)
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
		SupportedSourceModes: []string{"rootfs", "catalog"},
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

func (d *Driver) requireManagedTarget(ctx context.Context, name string) (vmRecord, string, error) {
	if isHardDeniedDistroName(name) {
		return vmRecord{}, "", fmt.Errorf("%w: refusing destructive operation on protected system distro %q", ErrUnmanagedDistro, name)
	}
	entries, err := d.listEntries(ctx)
	if err != nil {
		return vmRecord{}, "", err
	}
	var liveEntry *DistroEntry
	for i := range entries {
		if strings.EqualFold(entries[i].Name, name) {
			liveEntry = &entries[i]
			break
		}
	}
	if liveEntry != nil && liveEntry.Default {
		return vmRecord{}, "", fmt.Errorf("%w: refusing destructive operation on default host WSL distribution %q", ErrUnmanagedDistro, liveEntry.Name)
	}

	rec, vmDir, found := d.findManagedRecord(name)
	if !found {
		return vmRecord{}, "", fmt.Errorf("%w: refusing destructive operation on host WSL distribution %q (no valid owner marker under %s)", ErrUnmanagedDistro, name, VMRoot)
	}
	vmsRoot := d.vmsRoot()
	if vmsRoot == "" || !isPathWithinRoot(vmDir, vmsRoot) {
		return vmRecord{}, "", fmt.Errorf("%w: managed path %q escapes driver VM root", ErrUnmanagedDistro, vmDir)
	}

	lxssMap, lxErr := d.lxssInspector().Inspect(ctx)
	if lxErr != nil {
		return vmRecord{}, "", fmt.Errorf("%w: cannot verify Lxss registry ownership for %q: %v", ErrUnmanagedDistro, name, lxErr)
	}
	if liveEntry != nil {
		lx, hasLxss := lxssMap[strings.ToLower(liveEntry.Name)]
		if !d.verifyManagedOwnership(*liveEntry, rec, lx, hasLxss) {
			return vmRecord{}, "", fmt.Errorf("%w: Lxss GUID/BasePath for %q does not match managed directory %q", ErrUnmanagedDistro, liveEntry.Name, vmDir)
		}
	}
	return rec, vmDir, nil
}

func (d *Driver) verifyManagedOwnership(e DistroEntry, rec vmRecord, lx LxssEntry, hasLxss bool) bool {
	if isHardDeniedDistroName(e.Name) || e.Default {
		return false
	}
	vmsRoot := d.vmsRoot()
	if vmsRoot == "" || rec.InstallDir == "" || !isPathWithinRoot(rec.InstallDir, vmsRoot) {
		return false
	}
	if !d.isOwnedDir(rec.InstallDir) {
		return false
	}
	if hasLxss {
		if lx.BasePath == "" || !sameCleanPath(lx.BasePath, rec.InstallDir) || !isPathWithinRoot(lx.BasePath, vmsRoot) {
			return false
		}
		if rec.LxssGUID != "" && !strings.EqualFold(lx.GUID, rec.LxssGUID) {
			return false
		}
	} else if rec.LxssGUID != "" {
		// Record expects a specific Lxss GUID, but registry has no matching entry.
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
		if strings.EqualFold(rec.Name, name) || strings.EqualFold(entry.Name(), name) {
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
