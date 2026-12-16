package goldengate

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/host"
	rt "github.com/Nwflower/reims-go/internal/runtime"
	"github.com/Nwflower/reims-go/pkg/atomicfile"
)

type engineManifestJSON struct {
	Schema  int               `json:"schema"`
	ID      string            `json:"id"`
	Kind    string            `json:"kind"`
	Paths   map[string]string `json:"paths"`
	Sources map[string]struct {
		Repository string `json:"repository"`
		Commit     string `json:"commit"`
	} `json:"sources"`
}

var reEngineID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)

func validateEngineID(id string) error {
	if id == "" || id == "." || id == ".." || strings.ContainsAny(id, `/\`) || !reEngineID.MatchString(id) {
		return fmt.Errorf("invalid Golden Gate engine id %q", id)
	}
	return nil
}

func safeEngineDestDir(runtimesDir, id string) (string, error) {
	if err := validateEngineID(id); err != nil {
		return "", err
	}
	kindRoot := filepath.Clean(filepath.Join(runtimesDir, RuntimeKind))
	dstDir := filepath.Clean(filepath.Join(kindRoot, id))
	rel, err := filepath.Rel(kindRoot, dstDir)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(os.PathSeparator)) || filepath.IsAbs(rel) {
		return "", fmt.Errorf("engine id %q resolves outside %s", id, kindRoot)
	}
	return dstDir, nil
}

// LocalEngineInfo describes an existing Reims Golden Gate engine package found
// on this host (for example under %LOCALAPPDATA%\Reims\Engines\gg-engine-*).
type LocalEngineInfo struct {
	ID  string `json:"id"`
	Dir string `json:"dir"`
}

func RuntimeFiles() []string {
	return []string{
		"bin/qemu-system-x86_64.exe",
		"bin/qemu-img.exe",
		"share/reims/ReimsGraphics.rom",
		"share/qemu/edk2-x86_64-code.fd",
	}
}

func hasAllEngineFiles(dir string) (string, bool) {
	for _, rel := range RuntimeFiles() {
		info, err := os.Stat(filepath.Join(dir, filepath.FromSlash(rel)))
		if err != nil || !info.Mode().IsRegular() || info.Size() == 0 {
			return rel, false
		}
	}
	return "", true
}

func engineDirsCandidates() []string {
	var dirs []string
	if localAppData := strings.TrimSpace(os.Getenv("LOCALAPPDATA")); localAppData != "" {
		dirs = append(dirs, filepath.Join(localAppData, "Reims", "Engines"))
	}
	if cacheDir, err := os.UserCacheDir(); err == nil && cacheDir != "" {
		cand := filepath.Join(cacheDir, "Reims", "Engines")
		if len(dirs) == 0 || !strings.EqualFold(dirs[0], cand) {
			dirs = append(dirs, cand)
		}
	}
	return dirs
}

// DetectLocalEngines scans ReimsManager's default engine cache for usable Golden Gate engines.
func DetectLocalEngines() []LocalEngineInfo {
	var out []LocalEngineInfo
	for _, root := range engineDirsCandidates() {
		entries, err := os.ReadDir(root)
		if err != nil {
			continue
		}
		for _, entry := range entries {
			if !entry.IsDir() {
				continue
			}
			dir := filepath.Join(root, entry.Name())
			meta, err := readEngineMeta(dir)
			if err != nil || !strings.EqualFold(meta.Kind, RuntimeKind) || validateEngineID(meta.ID) != nil {
				continue
			}
			if _, ok := hasAllEngineFiles(dir); !ok {
				continue
			}
			out = append(out, LocalEngineInfo{ID: meta.ID, Dir: dir})
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].ID < out[j].ID })
	return out
}

func readEngineMeta(dir string) (engineManifestJSON, error) {
	var meta engineManifestJSON
	raw, err := os.ReadFile(filepath.Join(dir, "reims-engine.json"))
	if err != nil {
		return meta, err
	}
	if err := json.Unmarshal(raw, &meta); err != nil {
		return meta, err
	}
	meta.ID = strings.TrimSpace(meta.ID)
	if meta.ID == "" {
		meta.ID = filepath.Base(dir)
	}
	return meta, nil
}

// ResolveRuntime returns an installed Golden Gate runtime from cfg.RuntimesDir(),
// falling back to an already-installed local ReimsManager engine directory.
func ResolveRuntime(cfg *config.Config) (rt.Installed, error) {
	if cfg != nil && strings.TrimSpace(cfg.RuntimesDir()) != "" {
		list, err := rt.ListByKind(cfg, RuntimeKind)
		if err == nil {
			for _, inst := range list {
				if rt.CheckCompatibility(RuntimeKind, goldenGateAPI, inst) == nil {
					if _, ok := hasAllEngineFiles(inst.Dir); ok {
						return inst, nil
					}
				}
			}
		}
	}
	for _, local := range DetectLocalEngines() {
		return rt.Installed{
			Kind:   RuntimeKind,
			Commit: local.ID,
			Dir:    local.Dir,
			Active: true,
			Manifest: rt.Manifest{
				SchemaVersion: 2,
				Name:          "Golden Gate Engine",
				Kind:          RuntimeKind,
				RuntimeAPI:    goldenGateAPI,
				Commit:        local.ID,
			},
		}, nil
	}
	return rt.Installed{}, fmt.Errorf("install or import a Golden Gate engine before starting this VM: %w", rt.ErrNoActiveRuntime)
}

// ImportLocalEngine links or copies a local gg-engine directory into cfg.RuntimesDir()/golden-gate/<id>/.
func ImportLocalEngine(ctx context.Context, cfg *config.Config, srcDir string) (rt.Installed, error) {
	if cfg == nil || strings.TrimSpace(cfg.RuntimesDir()) == "" {
		return rt.Installed{}, errors.New("data root is not configured")
	}
	meta, err := readEngineMeta(srcDir)
	if err != nil {
		return rt.Installed{}, fmt.Errorf("read reims-engine.json: %w", err)
	}
	if !strings.EqualFold(strings.TrimSpace(meta.Kind), RuntimeKind) {
		return rt.Installed{}, fmt.Errorf("unsupported engine kind %q (want %q)", meta.Kind, RuntimeKind)
	}
	dstDir, err := safeEngineDestDir(cfg.RuntimesDir(), meta.ID)
	if err != nil {
		return rt.Installed{}, err
	}
	if missing, ok := hasAllEngineFiles(srcDir); !ok {
		return rt.Installed{}, fmt.Errorf("Golden Gate engine is missing %s", missing)
	}
	if err := os.MkdirAll(dstDir, 0o755); err != nil {
		return rt.Installed{}, err
	}
	if err := mirrorTree(srcDir, dstDir); err != nil {
		return rt.Installed{}, err
	}
	return writeEngineManifest(ctx, dstDir, meta)
}

// DownloadAndInstallEngine downloads the pinned Golden Gate Windows engine from
// GitHub Releases, verifies SHA-256, and installs it under cfg.RuntimesDir().
func DownloadAndInstallEngine(ctx context.Context, cfg *config.Config, onStep func(string), onProgress func(done, total int64)) (rt.Installed, error) {
	if cfg == nil || strings.TrimSpace(cfg.RuntimesDir()) == "" {
		return rt.Installed{}, errors.New("data root is not configured")
	}
	cacheDir := filepath.Join(cfg.XDGDataDir(), "goldengate", "cache")
	if onStep != nil {
		onStep("Downloading Golden Gate engine (" + pinnedEngineTag + ")")
	}
	engZip := pinnedAsset{Name: pinnedEngineZipName, URL: pinnedEngineZipURL, SHA256: pinnedEngineZipSHA}
	zipPath, err := ensurePinnedFile(ctx, newDownloadClient(), cacheDir, engZip, onProgress)
	if err != nil {
		return rt.Installed{}, err
	}
	if onStep != nil {
		onStep("Extracting Golden Gate engine")
	}
	stageDir, err := os.MkdirTemp(filepath.Join(cfg.XDGDataDir(), "goldengate"), ".engine-stage-*")
	if err != nil {
		return rt.Installed{}, err
	}
	defer os.RemoveAll(stageDir)
	if err := extractZipArchive(zipPath, stageDir); err != nil {
		return rt.Installed{}, fmt.Errorf("extract Golden Gate engine: %w", err)
	}
	srcDir := unwrapSingleSubdir(stageDir)
	meta, err := readEngineMeta(srcDir)
	if err != nil {
		meta = engineManifestJSON{Schema: 1, ID: pinnedEngineTag, Kind: RuntimeKind}
	}
	if strings.TrimSpace(meta.Kind) != "" && !strings.EqualFold(strings.TrimSpace(meta.Kind), RuntimeKind) {
		return rt.Installed{}, fmt.Errorf("downloaded engine has unsupported kind %q (want %q)", meta.Kind, RuntimeKind)
	}
	dstDir, err := safeEngineDestDir(cfg.RuntimesDir(), meta.ID)
	if err != nil {
		return rt.Installed{}, err
	}
	if missing, ok := hasAllEngineFiles(srcDir); !ok {
		return rt.Installed{}, fmt.Errorf("downloaded Golden Gate engine is missing %s", missing)
	}
	if err := os.MkdirAll(dstDir, 0o755); err != nil {
		return rt.Installed{}, err
	}
	if err := mirrorTree(srcDir, dstDir); err != nil {
		return rt.Installed{}, err
	}
	return writeEngineManifest(ctx, dstDir, meta)
}

func unwrapSingleSubdir(dir string) string {
	if _, ok := hasAllEngineFiles(dir); ok {
		return dir
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return dir
	}
	var sub string
	for _, e := range entries {
		if !e.IsDir() {
			return dir
		}
		if sub != "" {
			return dir
		}
		sub = filepath.Join(dir, e.Name())
	}
	if sub != "" {
		if _, ok := hasAllEngineFiles(sub); ok {
			return sub
		}
	}
	return dir
}

func writeEngineManifest(ctx context.Context, dstDir string, meta engineManifestJSON) (rt.Installed, error) {
	qemuVer := probeQEMUVersion(ctx, filepath.Join(dstDir, "bin", "qemu-system-x86_64.exe"))
	manifest := rt.Manifest{
		SchemaVersion: 2,
		Name:          "Golden Gate Engine (" + meta.ID + ")",
		Platform:      "windows-x86_64",
		UpstreamRepo:  "https://github.com/tqmane/reims-golden-gate",
		Commit:        meta.ID,
		FullCommit:    meta.Sources["reims"].Commit,
		QemuVersion:   qemuVer,
		Kind:          RuntimeKind,
		RuntimeAPI:    goldenGateAPI,
		License:       "GPL-2.0-only",
		SourcePackage: "https://github.com/tqmane/reims-golden-gate",
		Origin:        "third-party",
	}
	if err := atomicfile.WriteJSON(filepath.Join(dstDir, "manifest.json"), manifest, 0o644); err != nil {
		return rt.Installed{}, err
	}
	return rt.Installed{Kind: RuntimeKind, Commit: meta.ID, Dir: dstDir, Manifest: manifest}, nil
}

func probeQEMUVersion(ctx context.Context, qemuExe string) string {
	cmd := exec.CommandContext(ctx, qemuExe, "--version")
	host.HideConsole(cmd)
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	first, _, _ := strings.Cut(strings.TrimSpace(string(out)), "\n")
	return strings.TrimSpace(first)
}

func mirrorTree(srcRoot, dstRoot string) error {
	return filepath.WalkDir(srcRoot, func(path string, entry os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		rel, err := filepath.Rel(srcRoot, path)
		if err != nil {
			return err
		}
		target := filepath.Join(dstRoot, rel)
		if entry.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		if !entry.Type().IsRegular() {
			return nil
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		if info, err := os.Stat(target); err == nil && info.Mode().IsRegular() {
			return nil
		}
		if os.Link(path, target) == nil {
			return nil
		}
		return copyRegularFile(path, target)
	})
}

func copyRegularFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(out, in)
	return errors.Join(copyErr, out.Close())
}
