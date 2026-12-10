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
	root, err := resolveRuntimeRoot(cfg.RuntimesDir())
	if err != nil {
		return nil, err
	}
	if err := verifySidecarSHA256(archivePath); err != nil {
		return nil, err
	}

	tmpDir, err := os.MkdirTemp(root, "install-*.tmp")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(tmpDir)

	links := make(map[string]struct{})
	low := strings.ToLower(archivePath)
	switch {
	case strings.HasSuffix(low, ".tar.zst"):
		if err := extractTarZst(archivePath, tmpDir, links); err != nil {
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
	realBundle, err := filepath.EvalSymlinks(bundleDir)
	if err != nil {
		return nil, err
	}
	manifestPath, err := plainArchiveFile(realBundle, "manifest.json", links, true)
	if err != nil {
		return nil, err
	}
	m, err := readManifest(manifestPath)
	if err != nil {
		return nil, fmt.Errorf("read manifest.json: %w", err)
	}
	kind := m.EffectiveKind()
	if !isSafeRuntimeSegment(kind) || !reRuntimeKind.MatchString(kind) {
		return nil, fmt.Errorf("invalid runtime kind %q in manifest.json", kind)
	}
	if m.Commit == "" {
		return nil, errors.New("manifest.json missing commit")
	}
	if !isSafeRuntimeSegment(m.Commit) {
		return nil, fmt.Errorf("invalid runtime commit %q in manifest.json", m.Commit)
	}
	if err := verifyArchiveHashes(realBundle, m.SHA256); err != nil {
		return nil, err
	}
	if kind == DefaultKind && isBundledSelection(m.Commit) {
		return nil, fmt.Errorf("runtime identifier %q is reserved for a bundled mode", m.Commit)
	}
	if m.HasCapability(wire2Capability) {
		wire2Dir := archivePathKey(filepath.Join(realBundle, "compat", "wire2"))
		for link := range links {
			if isWithinDir(wire2Dir, link) {
				return nil, fmt.Errorf("archive declares a link in the required wire-2 tree: %s", link)
			}
		}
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
		if _, err := plainArchiveFile(realBundle, rel, links, requireNonempty); err != nil {
			return nil, err
		}
	}
	relativeDir := m.Commit
	if !spec.Builtin {
		relativeDir = filepath.Join(kind, m.Commit)
	}
	finalDir := filepath.Join(root, relativeDir)
	release, err := lockRuntimeDirectories(root)
	if err != nil {
		return nil, err
	}
	defer release()
	if err := prepareRuntimeParent(root, finalDir); err != nil {
		return nil, err
	}
	if err := recoverReplacement(root, finalDir, kind); err != nil {
		return nil, err
	}
	linkedReceipt, err := checkReplacementTarget(finalDir, kind, m.Commit)
	if err != nil {
		return nil, err
	}
	if !m.HasCapability(wire2Capability) && kind == DefaultKind {
		if err := protectWire2Replacement(cfg, finalDir, m.Commit); err != nil {
			return nil, err
		}
	}
	if linkedReceipt != nil {
		if err := materializeRuntimeReceipt(finalDir, linkedReceipt); err != nil {
			return nil, err
		}
	}
	if err := replaceRuntimeDirectory(bundleDir, finalDir); err != nil {
		return nil, err
	}
	installedDir := filepath.Join(cfg.RuntimesDir(), relativeDir)
	if proof, ok := verifiedWire2Trees.Load(filepath.Join(bundleDir, "compat", "wire2")); ok {
		verifiedWire2Trees.Store(filepath.Join(installedDir, "compat", "wire2"), proof)
	}
	return &Installed{
		Kind:     kind,
		Commit:   m.Commit,
		Dir:      installedDir,
		Active:   spec.Builtin,
		Manifest: m,
		Spec:     spec,
	}, nil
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
func extractTarZst(archivePath, destDir string, links map[string]struct{}) error {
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
		return err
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
			realParent, err := evalWithinDest(realDest, filepath.Dir(target), hdr.Name)
			if err != nil {
				return err
			}
			links[archivePathKey(filepath.Join(realParent, filepath.Base(target)))] = struct{}{}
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
			links[archivePathKey(filepath.Join(realParent, filepath.Base(target)))] = struct{}{}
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
	if !filepath.IsLocal(filepath.FromSlash(clean)) {
		return "", false, fmt.Errorf("illegal tar path: %s", rawName)
	}
	if runtime.GOOS == "windows" {
		for _, part := range strings.Split(clean, "/") {
			if strings.TrimRight(part, ". ") != part {
				return "", false, fmt.Errorf("illegal tar path: %s", rawName)
			}
		}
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
		mode := f.Mode()
		if mode.Type() != 0 && mode.Type() != os.ModeDir {
			return fmt.Errorf("unsupported zip entry type %s for %s", mode.Type(), f.Name)
		}
		target, root, err := safeExtractPath(destDir, f.Name)
		if err != nil || root && !mode.IsDir() {
			return fmt.Errorf("illegal zip path: %s", f.Name)
		}
		if mode.IsDir() {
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
