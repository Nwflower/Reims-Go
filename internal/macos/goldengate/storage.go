package goldengate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Nwflower/reims-go/internal/qmp"
)

const (
	ggMinBuildSameVolFreeGB = 125.0
	ggMinBuildTargetFreeGB  = 55.0
	ggMinBuildTempFreeGB    = 95.0
)

func validateStorageRoot(raw string) (string, error) {
	p := strings.TrimSpace(raw)
	if p == "" {
		return "", nil
	}
	p = filepath.Clean(p)
	if !filepath.IsAbs(p) {
		return "", fmt.Errorf("VM storage folder %q must be an absolute path", raw)
	}
	if info, err := os.Stat(p); err == nil && !info.IsDir() {
		return "", fmt.Errorf("VM storage folder %q is not a directory", p)
	}
	return p, nil
}

func resolveStorageDir(regDir, customRoot, vmName string) (storageDir string, isCustom, createdNew bool, err error) {
	if customRoot == "" {
		return regDir, false, false, nil
	}
	target := filepath.Join(customRoot, vmName)
	if samePathFold(target, regDir) {
		return regDir, false, false, nil
	}
	for _, existing := range []string{
		filepath.Join(target, "disks", "current.qcow2"),
		filepath.Join(target, "dev-test", "dev-test.qcow2"),
	} {
		if _, statErr := os.Stat(existing); statErr == nil {
			return "", false, false, fmt.Errorf("destination folder %s already contains a VM disk (%s)", target, existing)
		}
	}
	_, statErr := os.Stat(target)
	existed := statErr == nil
	if err := os.MkdirAll(target, 0o755); err != nil {
		return "", false, false, fmt.Errorf("create VM storage folder %s: %w", target, err)
	}
	return target, true, !existed, nil
}

func pathWithinDir(target, root string) bool {
	t := strings.TrimSpace(target)
	r := strings.TrimSpace(root)
	if t == "" || r == "" {
		return false
	}
	tClean := filepath.Clean(t)
	rClean := filepath.Clean(r)
	rel, err := filepath.Rel(rClean, tClean)
	if err != nil {
		return false
	}
	if rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) || filepath.IsAbs(rel) {
		return false
	}
	return true
}

func cleanupCustomStorageDir(p ggProfile) {
	dir := strings.TrimSpace(p.StorageDir)
	if dir == "" {
		return
	}
	if p.SourceDir != "" && samePathFold(dir, p.SourceDir) {
		return
	}
	switch p.ImportMode {
	case "ipsw", "copy", "overlay":
	default:
		return
	}
	if p.StorageOwned {
		_ = os.RemoveAll(dir)
		return
	}
	// Pre-existing user directory: remove only known VM files and Reims-Go-created
	// subtrees, then remove parent directories only if they are empty.
	for _, f := range []string{p.ActiveDisk, p.OpenCore, p.FirmwareCode, p.FirmwareVars, p.ToolsISO} {
		if pathWithinDir(f, dir) {
			_ = os.Remove(f)
		}
	}
	for _, sub := range []string{
		filepath.Join(dir, "firmware", "opencore-1.0.8"),
		filepath.Join(dir, "dev-test"),
		filepath.Join(dir, ".build-tmp"),
	} {
		_ = os.RemoveAll(sub)
	}
	for _, maybeEmpty := range []string{
		filepath.Join(dir, "disks"),
		filepath.Join(dir, "firmware"),
		filepath.Join(dir, "tools"),
		dir,
	} {
		_ = os.Remove(maybeEmpty)
	}
}

func errIfStorageOverlap(storageDir, sourceDir string) error {
	if storageDir == "" || sourceDir == "" {
		return nil
	}
	if samePathFold(storageDir, sourceDir) {
		return errors.New("VM storage folder cannot be the same as the imported source folder")
	}
	return nil
}

func sameStorageVolume(a, b string) bool {
	va := filepath.VolumeName(filepath.Clean(a))
	vb := filepath.VolumeName(filepath.Clean(b))
	if va != "" || vb != "" {
		return strings.EqualFold(va, vb)
	}
	return true
}

func chooseIPSWWorkDir(vmDir string, tempCandidates []string, freeGBFn func(string) float64) (workDir string, split bool, err error) {
	defaultWork := filepath.Join(vmDir, ".build-tmp")
	vmFree := freeGBFn(vmDir)
	if vmFree <= 0 || vmFree >= ggMinBuildSameVolFreeGB {
		return defaultWork, false, nil
	}
	if vmFree < ggMinBuildTargetFreeGB {
		return "", false, fmt.Errorf("macOS 27 Golden Gate IPSW build needs at least %.0f GB free in %s for the final VM disk (%.1f GB available)", ggMinBuildTargetFreeGB, vmDir, vmFree)
	}
	bestTempPath := ""
	bestTempFree := 0.0
	for _, raw := range tempCandidates {
		cand := strings.TrimSpace(raw)
		if cand == "" || !filepath.IsAbs(cand) {
			continue
		}
		cand = filepath.Clean(cand)
		if sameStorageVolume(vmDir, cand) {
			continue
		}
		tf := freeGBFn(cand)
		if tf > bestTempFree {
			bestTempFree = tf
			bestTempPath = cand
		}
		if tf >= ggMinBuildTempFreeGB {
			return filepath.Join(cand, "reims-gg-build-"+filepath.Base(vmDir)), true, nil
		}
	}
	if bestTempPath != "" {
		return "", false, fmt.Errorf("macOS 27 Golden Gate IPSW build needs %.0f GB free in %s (%.1f GB available), or at least %.0f GB there plus %.0f GB in %s (%.1f GB available)",
			ggMinBuildSameVolFreeGB, vmDir, vmFree, ggMinBuildTargetFreeGB, ggMinBuildTempFreeGB, bestTempPath, bestTempFree)
	}
	return "", false, fmt.Errorf("macOS 27 Golden Gate IPSW build requires at least %.0f GB of free disk space in %s (%.1f GB available)", ggMinBuildSameVolFreeGB, vmDir, vmFree)
}

func recoveryBuildVCPUs(hostLogicalCPUs int) int {
	v := hostLogicalCPUs / 2
	if v < 4 {
		return 4
	}
	if v > 8 {
		return 8
	}
	return v
}

type qmpRunStatus struct {
	Status  string `json:"status"`
	Running bool   `json:"running"`
}

func probeQMPStatus(ctx context.Context, qmpPort int) (qmpRunStatus, error) {
	pCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	conn, err := qmp.Dial(pCtx, "tcp", fmt.Sprintf("127.0.0.1:%d", qmpPort))
	if err != nil {
		return qmpRunStatus{}, err
	}
	defer conn.Close()
	raw, err := conn.QueryContext(pCtx, "query-status", nil, 3*time.Second)
	if err != nil {
		return qmpRunStatus{}, err
	}
	var st qmpRunStatus
	if err := json.Unmarshal(raw, &st); err != nil {
		return qmpRunStatus{}, err
	}
	return st, nil
}

var qmpBuildPollInterval = 5 * time.Second

func waitIPSWBuildCompletion(ctx context.Context, qmpPort int, vmDir, workDir string, srv *ipswBridgeServer, procExited <-chan error) error {
	tick := time.NewTicker(qmpBuildPollInterval)
	defer tick.Stop()
	for {
		select {
		case <-srv.uploadCh:
			return nil
		case failMsg := <-srv.failCh:
			return fmt.Errorf("Golden Gate Recovery builder failed: %s", failMsg)
		case err := <-procExited:
			return fmt.Errorf("Recovery QEMU exited before uploading OpenCore bundle: %w", err)
		case <-ctx.Done():
			return errors.New("Golden Gate IPSW build timed out or was canceled")
		case <-tick.C:
			st, err := probeQMPStatus(ctx, qmpPort)
			if err != nil {
				continue
			}
			switch st.Status {
			case "io-error":
				return fmt.Errorf("Golden Gate IPSW build paused due to host disk I/O error (out of free disk space in %s or %s)", vmDir, workDir)
			case "guest-panicked":
				return errors.New("Golden Gate Recovery VM panicked during IPSW build")
			case "internal-error":
				return errors.New("Golden Gate Recovery QEMU hit an internal error during IPSW build")
			}
		}
	}
}
