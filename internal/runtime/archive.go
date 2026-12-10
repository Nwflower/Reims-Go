package runtime

import (
	"archive/tar"
	"archive/zip"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/fetch"
	"github.com/klauspost/compress/zstd"
)

// InstallFromArchive verifies and atomically extracts a .tar.zst or .zip runtime archive.
// The host supplies additional required files for runtime kinds it owns.
func InstallFromArchive(cfg *config.Config, archivePath string, requirements func(string) ([]string, error)) (*Installed, error) {
	if err := cfg.EnsureDirs(); err != nil {
		return nil, err
	}
	if err := verifySidecarSHA256(archivePath); err != nil {
		return nil, err
	}

	tmpDir, err := os.MkdirTemp(cfg.RuntimesDir(), "install-*.tmp")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmpDir)

	low := strings.ToLower(archivePath)
	switch {
	case strings.HasSuffix(low, ".tar.zst"):
		if err := extractTarZst(archivePath, tmpDir); err != nil {
			return nil, err
		}
	case strings.HasSuffix(low, ".zip"):
		if err := extractZip(archivePath, tmpDir); err != nil {
			return nil, err
		}
	default:
		return nil, fmt.Errorf("unsupported archive format: %s (expected .tar.zst or .zip)", archivePath)
	}

	bundleDir, err := findBundleRoot(tmpDir)
	if err != nil {
		return nil, err
	}
	m, err := readManifest(filepath.Join(bundleDir, "manifest.json"))
	if err != nil {
		return nil, fmt.Errorf("read manifest.json: %w", err)
	}
	if m.Commit == "" {
		return nil, errors.New("manifest.json missing commit")
	}
	realBundle, err := filepath.EvalSymlinks(bundleDir)
	if err != nil {
		return nil, err
	}
	for rel, expected := range m.SHA256 {
		fp, isRoot, err := safeExtractPath(realBundle, rel)
		if err != nil || isRoot {
			return nil, fmt.Errorf("invalid manifest hash path %q", rel)
		}
		fp, err = evalWithinDest(realBundle, fp, rel)
		if err != nil {
			return nil, err
		}
		got, err := fileSHA256(fp)
		if err != nil {
			return nil, fmt.Errorf("hash %s: %w", rel, err)
		}
		if !strings.EqualFold(got, expected) {
			return nil, fmt.Errorf("SHA256 mismatch for %s: expected %s, got %s", rel, expected, got)
		}
	}

	kind := m.EffectiveKind()
	if !isSafeRuntimeSegment(kind) {
		return nil, fmt.Errorf("invalid runtime kind %q in manifest.json", kind)
	}
	if !isSafeRuntimeSegment(m.Commit) {
		return nil, fmt.Errorf("invalid runtime commit %q in manifest.json", m.Commit)
	}
	if kind == DefaultKind && isBundledSelection(m.Commit) {
		return nil, fmt.Errorf("runtime identifier %q is reserved for a bundled mode", m.Commit)
	}
	if m.HasCapability(wire2Capability) {
		defer verifiedWire2Trees.Delete(filepath.Join(bundleDir, "compat", "wire2"))
		if err := releasedWire2().verifyPackage(bundleDir, m); err != nil {
			return nil, err
		}
	}
	spec := specForKind(kind)
	if !spec.Builtin || m.Origin == "third-party" {
		if err := ValidateThirdPartyProvenance(m); err != nil {
			return nil, err
		}
	}
	files := spec.RequiredFiles
	if !spec.Builtin && requirements != nil {
		files, err = requirements(kind)
		if err != nil {
			return nil, err
		}
	}
	requireNonempty := kind == StambhaKind || kind == DefaultKind
	for _, rel := range files {
		fp, root, err := safeExtractPath(realBundle, rel)
		if err != nil || root {
			return nil, fmt.Errorf("invalid required file %q for %s", rel, kind)
		}
		resolved, err := evalWithinDest(realBundle, fp, rel)
		if err != nil {
			return nil, fmt.Errorf("required file %s: %w", rel, err)
		}
		info, err := os.Lstat(fp)
		if err != nil {
			return nil, fmt.Errorf("required file %s: %w", rel, err)
		}
		if !samePath(resolved, fp) || !info.Mode().IsRegular() || wire2Redirect(info) || requireNonempty && info.Size() == 0 {
			return nil, fmt.Errorf("invalid required file %s for %s", rel, kind)
		}
	}
	finalDir := filepath.Join(cfg.RuntimesDir(), m.Commit)
	if !spec.Builtin {
		kindDir := filepath.Join(cfg.RuntimesDir(), kind)
		if err := os.MkdirAll(kindDir, 0o755); err != nil {
			return nil, err
		}
		finalDir = filepath.Join(kindDir, m.Commit)
	}
	release, err := lockRuntimeDirectories(cfg.RuntimesDir())
	if err != nil {
		return nil, err
	}
	defer release()
	if err := recoverReplacement(finalDir, kind); err != nil {
		return nil, err
	}
	if !m.HasCapability(wire2Capability) && kind == DefaultKind {
		if err := protectWire2Replacement(cfg, finalDir, m.Commit); err != nil {
			return nil, err
		}
	}
	if err := replaceRuntimeDirectory(bundleDir, finalDir); err != nil {
		return nil, err
	}
	if proof, ok := verifiedWire2Trees.Load(filepath.Join(bundleDir, "compat", "wire2")); ok {
		verifiedWire2Trees.Store(filepath.Join(finalDir, "compat", "wire2"), proof)
	}
	return &Installed{
		Kind:     kind,
		Commit:   m.Commit,
		Dir:      finalDir,
		Active:   spec.Builtin,
		Manifest: m,
		Spec:     spec,
	}, nil
}

func findBundleRoot(dir string) (string, error) {
	if _, err := os.Stat(filepath.Join(dir, "manifest.json")); err == nil {
		return dir, nil
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return "", err
	}
	for _, e := range entries {
		if e.IsDir() {
			sub := filepath.Join(dir, e.Name())
			if _, err := os.Stat(filepath.Join(sub, "manifest.json")); err == nil {
				return sub, nil
			}
		}
	}
	return "", errors.New("manifest.json not found in extracted runtime archive")
}

func verifySidecarSHA256(archivePath string) error {
	sidecar := archivePath + ".sha256"
	raw, err := os.ReadFile(sidecar)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}
	fields := strings.Fields(string(raw))
	if len(fields) == 0 {
		return nil
	}
	got, err := fileSHA256(archivePath)
	if err != nil {
		return err
	}
	if !strings.EqualFold(got, fields[0]) {
		return fmt.Errorf("archive SHA256 mismatch: expected %s, got %s", fields[0], got)
	}
	return nil
}

func fileSHA256(path string) (string, error) {
	return fetch.FileSHA256(path)
}

// extractTarZst decompresses and extracts a .tar.zst runtime archive in pure Go
// (no dependency on Windows tar.exe libzstd support or an external zstd binary).
func extractTarZst(archivePath, destDir string) error {
	f, err := os.Open(archivePath)
	if err != nil {
		return fmt.Errorf("open archive: %w", err)
	}
	defer f.Close()

	zr, err := zstd.NewReader(f)
	if err != nil {
		return fmt.Errorf("init zstd reader: %w", err)
	}
	defer zr.Close()

	cleanDest := filepath.Clean(destDir)
	realDest, err := filepath.EvalSymlinks(cleanDest)
	if err != nil {
		realDest = cleanDest
	}

	tr := tar.NewReader(zr)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return fmt.Errorf("read tar.zst entry: %w", err)
		}
		switch hdr.Typeflag {
		case tar.TypeXHeader, tar.TypeXGlobalHeader, tar.TypeGNULongName, tar.TypeGNULongLink:
			continue
		}

		target, isRoot, err := safeExtractPath(cleanDest, hdr.Name)
		if err != nil {
			return err
		}

		switch hdr.Typeflag {
		case tar.TypeDir:
			if isRoot {
				continue
			}
			if err := ensureWithinDest(realDest, filepath.Dir(target), hdr.Name); err != nil {
				return err
			}
			if err := os.MkdirAll(target, 0o755); err != nil {
				return err
			}
		case tar.TypeReg, tar.TypeRegA:
			if isRoot {
				return fmt.Errorf("illegal tar file path: %s", hdr.Name)
			}
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return err
			}
			if err := ensureWithinDest(realDest, filepath.Dir(target), hdr.Name); err != nil {
				return err
			}
			mode := (os.FileMode(hdr.Mode) & 0o777) | 0o600
			if err := writeTarFile(target, tr, mode); err != nil {
				return err
			}
		case tar.TypeLink:
			if isRoot {
				return fmt.Errorf("illegal tar hardlink path: %s", hdr.Name)
			}
			linkTarget, linkIsRoot, err := safeExtractPath(cleanDest, hdr.Linkname)
			if err != nil || linkIsRoot {
				return fmt.Errorf("illegal tar hardlink target %q for %s", hdr.Linkname, hdr.Name)
			}
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return err
			}
			if err := ensureWithinDest(realDest, filepath.Dir(target), hdr.Name); err != nil {
				return err
			}
			if err := ensureWithinDest(realDest, filepath.Dir(linkTarget), hdr.Linkname); err != nil {
				return err
			}
			_ = os.Remove(target)
			if err := os.Link(linkTarget, target); err != nil {
				return fmt.Errorf("create hardlink %s -> %s: %w", hdr.Name, hdr.Linkname, err)
			}
		case tar.TypeSymlink:
			if isRoot {
				return fmt.Errorf("illegal tar symlink path: %s", hdr.Name)
			}
			normLink := strings.ReplaceAll(hdr.Linkname, "\\", "/")
			if normLink == "" || strings.HasPrefix(normLink, "/") || filepath.IsAbs(hdr.Linkname) || filepath.VolumeName(hdr.Linkname) != "" || filepath.VolumeName(normLink) != "" {
				return fmt.Errorf("illegal tar symlink target %q for %s", hdr.Linkname, hdr.Name)
			}
			if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
				return err
			}
			realParent, err := evalWithinDest(realDest, filepath.Dir(target), hdr.Name)
			if err != nil {
				return err
			}
			resolved := filepath.Clean(filepath.Join(realParent, filepath.FromSlash(normLink)))
			if !isWithinDir(realDest, resolved) {
				return fmt.Errorf("illegal tar symlink target %q for %s", hdr.Linkname, hdr.Name)
			}
			_ = os.Remove(target)
			if err := os.Symlink(filepath.FromSlash(normLink), target); err != nil {
				// Windows without Developer Mode or admin rights denies os.Symlink;
				// fall back to copying if the target is an already-extracted regular file.
				if runtime.GOOS == "windows" {
					if copyErr := copyFileIfRegular(resolved, target); copyErr == nil {
						continue
					}
				}
				return fmt.Errorf("create symlink %s -> %s: %w", hdr.Name, hdr.Linkname, err)
			}
		default:
			return fmt.Errorf("unsupported tar entry type %q for %s", hdr.Typeflag, hdr.Name)
		}
	}
	return nil
}

func safeExtractPath(cleanDest, rawName string) (target string, isRoot bool, err error) {
	norm := strings.ReplaceAll(rawName, "\\", "/")
	if norm == "" || strings.HasPrefix(norm, "/") || filepath.IsAbs(rawName) || filepath.VolumeName(rawName) != "" || filepath.VolumeName(norm) != "" {
		return "", false, fmt.Errorf("illegal tar path: %s", rawName)
	}
	clean := path.Clean(norm)
	if clean == "." {
		return cleanDest, true, nil
	}
	if clean == ".." || strings.HasPrefix(clean, "../") {
		return "", false, fmt.Errorf("illegal tar path: %s", rawName)
	}
	target = filepath.Join(cleanDest, filepath.FromSlash(clean))
	if !isWithinDir(cleanDest, filepath.Clean(target)) {
		return "", false, fmt.Errorf("illegal tar path: %s", rawName)
	}
	return target, false, nil
}

func isWithinDir(baseDir, candidate string) bool {
	base := filepath.Clean(baseDir)
	cand := filepath.Clean(candidate)
	if cand == base {
		return true
	}
	return strings.HasPrefix(cand, base+string(os.PathSeparator))
}

func evalWithinDest(realDest, dir, entryName string) (string, error) {
	realDir, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return "", err
	}
	if !isWithinDir(realDest, realDir) {
		return "", fmt.Errorf("illegal tar path (symlink escape): %s", entryName)
	}
	return realDir, nil
}

func ensureWithinDest(realDest, dir, entryName string) error {
	_, err := evalWithinDest(realDest, dir, entryName)
	return err
}

func writeTarFile(target string, r io.Reader, mode os.FileMode) error {
	_ = os.Remove(target)
	out, err := os.OpenFile(target, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	_, copyErr := io.Copy(out, r)
	closeErr := out.Close()
	if copyErr != nil {
		return copyErr
	}
	return closeErr
}

func copyFileIfRegular(src, dst string) error {
	info, err := os.Stat(src)
	if err != nil || !info.Mode().IsRegular() {
		return errors.New("not a regular file")
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	return writeTarFile(dst, in, (info.Mode()&0o777)|0o600)
}

func extractZip(archivePath, destDir string) error {
	r, err := zip.OpenReader(archivePath)
	if err != nil {
		return err
	}
	defer r.Close()
	for _, f := range r.File {
		target := filepath.Join(destDir, f.Name)
		if !strings.HasPrefix(filepath.Clean(target), filepath.Clean(destDir)+string(os.PathSeparator)) {
			return fmt.Errorf("illegal zip path: %s", f.Name)
		}
		if f.FileInfo().IsDir() {
			if err := os.MkdirAll(target, 0o755); err != nil {
				return err
			}
			continue
		}
		if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
			return err
		}
		rc, err := f.Open()
		if err != nil {
			return err
		}
		out, err := os.Create(target)
		if err != nil {
			rc.Close()
			return err
		}
		_, copyErr := io.Copy(out, rc)
		rc.Close()
		closeErr := out.Close()
		if copyErr != nil {
			return copyErr
		}
		if closeErr != nil {
			return closeErr
		}
	}
	return nil
}
