package runtime

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/Nwflower/reims-go/internal/config"
)

const (
	wire2Capability       = "bundled-wire2-rollback-v1"
	wire2Suffix           = "-wire2"
	wire2ManifestPath     = "compat/wire2/manifest.json"
	wire2Commit           = "d9c9bbb7e87844d1a1981440c10e453c6eda56a9"
	wire2Metal            = "ea2656f72ac572f98c8fdb76490fd96e9e81b833"
	wire2QEMU             = "e6d7cb7422cd85b5afcec1cf7206d37a638f7f39"
	wire2Util             = "c363a029b1a9bce696184b3247e6465aa11321bc"
	wire2ManifestSHA      = "386d349f3571b22cd98edf473fdb4fd0d0678902bd088607000a5df8b677c18c"
	wire2TreeSHA          = "6f541a6e7bdc478bcb06dbf0589459fc2fe10c6be25af2081352077f43797b75"
	stockWire2Commit      = "2df30ffea95510a7f4c775967941979e2b49ef64"
	stockWire2ManifestSHA = "928c5baf66e4b4027ed3b3900333a78345a879440c0ac58bb653ad24306bb9ba"
	stockWire2TreeSHA     = "5dc997f9a17820047d177c60128102613b36e01abf30f29427a5d789169be711"
)

// These digests describe verified, immutable release artifacts. Production
// callers use releasedWire2; tests can exercise the same verifier on small trees.
type wire2Proofs struct {
	manifestSHA      string
	childTreeSHA     string
	stockTreeSHA     string
	stockManifestSHA string
}

func releasedWire2() wire2Proofs {
	return wire2Proofs{
		manifestSHA: wire2ManifestSHA, childTreeSHA: wire2TreeSHA,
		stockManifestSHA: stockWire2ManifestSHA, stockTreeSHA: stockWire2TreeSHA,
	}
}

func releasePrefix(id string) string {
	prefix, revision, suffixed := strings.Cut(id, "-p")
	if suffixed && (revision == "" || revision[0] == '0' || strings.Trim(revision, "0123456789") != "") {
		return ""
	}
	if len(prefix) < 7 || len(prefix) > 40 || strings.Trim(prefix, "0123456789abcdef") != "" {
		return ""
	}
	return prefix
}

func isBundledSelection(id string) bool {
	base, ok := strings.CutSuffix(id, wire2Suffix)
	return ok && releasePrefix(base) != ""
}

func isWire2Provider(m Manifest) bool {
	if !m.HasCapability(wire2Capability) || m.EffectiveKind() != DefaultKind || m.Platform != "windows-x86_64" ||
		m.SchemaVersion != 2 || (m.Origin != "" && m.Origin != "official") {
		return false
	}
	prefix := releasePrefix(m.Commit)
	official := strings.EqualFold(m.UpstreamRepo, "https://github.com/"+DefaultReleasesRepo) ||
		strings.EqualFold(m.UpstreamRepo, "https://git.lzgzxs.xyz/"+DefaultReleasesRepo)
	return prefix != "" && len(m.FullCommit) == 40 && strings.Trim(m.FullCommit, "0123456789abcdef") == "" &&
		strings.HasPrefix(m.FullCommit, prefix) && official
}

func stockWire2(r Installed) bool {
	return r.Kind == DefaultKind && r.Commit == stockWire2Commit[:7] && r.Manifest.FullCommit == stockWire2Commit &&
		r.Manifest.Origin != "third-party"
}

func (v wire2Proofs) readBundledManifest(dir string, outer Manifest) (Manifest, error) {
	var empty Manifest
	expected := outer.SHA256[wire2ManifestPath]
	if !isWire2Provider(outer) || expected == "" || !strings.EqualFold(expected, v.manifestSHA) {
		return empty, fmt.Errorf("runtime %s has an unrecognized wire-2 bundle declaration", outer.Commit)
	}
	for _, part := range []string{".", "compat", "compat/wire2", wire2ManifestPath} {
		info, err := os.Lstat(filepath.Join(dir, filepath.FromSlash(part)))
		if err != nil {
			return empty, err
		}
		if wire2Redirect(info) || (part == wire2ManifestPath && !info.Mode().IsRegular()) || (part != wire2ManifestPath && !info.IsDir()) {
			return empty, fmt.Errorf("invalid wire-2 package path %s", part)
		}
	}
	real, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return empty, err
	}
	path := filepath.Join(real, filepath.FromSlash(wire2ManifestPath))
	resolved, err := filepath.EvalSymlinks(path)
	if err != nil || !samePath(path, resolved) {
		return empty, fmt.Errorf("invalid wire-2 manifest path in %s", dir)
	}
	sum, err := fileSHA256(path)
	if err != nil || sum != v.manifestSHA {
		return empty, fmt.Errorf("bundled wire-2 manifest does not match the verified release")
	}
	m, err := readManifest(path)
	if err != nil {
		return empty, err
	}
	if m.EffectiveKind() != DefaultKind || m.FullCommit != wire2Commit || m.Commit != wire2Commit[:7] ||
		m.SuspendCompatID != wire2Commit[:7] || m.MetalCommit != wire2Metal ||
		m.VendorQemuCommit != wire2QEMU || m.UtilCommit != wire2Util {
		return empty, fmt.Errorf("unexpected wire-2 component or suspend version")
	}
	return m, nil
}

func (v wire2Proofs) verifyPackage(dir string, manifest Manifest) error {
	if _, err := v.readBundledManifest(dir, manifest); err != nil {
		return err
	}
	child := filepath.Join(dir, "compat", "wire2")
	return verifyWire2Tree(child, v.childTreeSHA, true)
}

func (v wire2Proofs) addRuntimes(cfg *config.Config, physical []Installed) []Installed {
	var out []Installed
	for _, item := range physical {
		if item.Kind == DefaultKind && isBundledSelection(item.Commit) {
			continue // Only a verified child can occupy this selection ID.
		}
		item.providesWire2 = isWire2Provider(item.Manifest) && samePath(item.Dir, filepath.Join(cfg.RuntimesDir(), item.Commit))
		out = append(out, item)
		if !item.providesWire2 {
			continue
		}
		child, err := v.readBundledManifest(item.Dir, item.Manifest)
		if err != nil {
			continue // Keep the main profile available for repair or removal.
		}
		id := item.Commit + wire2Suffix
		out = append(out, Installed{
			Kind: DefaultKind, Commit: id, Dir: filepath.Join(item.Dir, "compat", "wire2"),
			Manifest: child, Spec: item.Spec, BundledWith: item.Commit,
			Active: strings.TrimPrefix(cfg.ActiveRuntime, DefaultKind+"/") == id,
		})
	}
	return out
}

func lookupSelection(list []Installed, want string) *Installed {
	var match *Installed
	for i := range list {
		r := &list[i]
		if want == r.Kind+"/"+r.Commit {
			return r
		}
		if want == r.Commit && (match == nil || r.Kind == DefaultKind) {
			match = r
		}
	}
	return match
}

func wire2Provider(list []Installed, previous string) *Installed {
	var newest *Installed
	previous = strings.TrimPrefix(previous, DefaultKind+"/")
	for i := range list {
		r := &list[i]
		if !r.providesWire2 {
			continue
		}
		if previous == r.Commit || previous == r.Commit+wire2Suffix {
			return r
		}
		if newest == nil {
			newest = r
		}
	}
	return newest
}

// Called under the directory lock. Ordinary archive installation can succeed
// independently of selection: the caller can retry activation afterwards.
func protectWire2Replacement(cfg *config.Config, dir, id string) error {
	if _, err := os.Lstat(dir); os.IsNotExist(err) {
		return nil
	} else if err != nil {
		return err
	}
	childID := id + wire2Suffix
	saved, err := loadSelection(cfg)
	if err != nil {
		// Nothing is being activated here. A known ordinary installation
		// can still be replaced if an unrelated preference file is broken.
		old, manifestErr := readManifest(filepath.Join(dir, "manifest.json"))
		if manifestErr == nil && old.Commit == id && old.EffectiveKind() == DefaultKind &&
			!old.HasCapability(wire2Capability) && strings.TrimPrefix(cfg.ActiveRuntime, DefaultKind+"/") != childID {
			return nil
		}
		return err
	}
	selected := strings.TrimPrefix(saved.ActiveRuntime, DefaultKind+"/")
	if selected == childID {
		return fmt.Errorf("%w: %s supplies the active compatibility mode", ErrRemoveActive, id)
	}
	return nil
}

// A bare stock ID is redirected only for an explicit activation (including
// the activation after archive import). Stored IDs and qualified stock IDs
// retain the original suspend family until the user chooses another mode.
func (v wire2Proofs) activationTarget(list []Installed, want, previous string, strict bool) (*Installed, error) {
	r := lookupSelection(list, want)
	if want == stockWire2Commit[:7] && r != nil && stockWire2(*r) {
		if provider := wire2Provider(list, previous); provider != nil {
			if err := v.verifyStock(*r, strict); err != nil {
				return nil, err
			}
			want = provider.Commit + wire2Suffix
			if lookupSelection(list, want) == nil {
				return nil, fmt.Errorf("wire-2 compatibility mode is missing or invalid in %s", provider.Commit)
			}
		}
	}
	return v.storedTarget(list, want, strict)
}

func (v wire2Proofs) verifyStock(r Installed, strict bool) error {
	sum, err := fileSHA256(filepath.Join(r.Dir, "manifest.json"))
	if err != nil || sum != v.stockManifestSHA {
		return fmt.Errorf("unrecognized original wire-2 runtime manifest in %s", r.Dir)
	}
	return verifyWire2Tree(r.Dir, v.stockTreeSHA, strict)
}

func (v wire2Proofs) storedTarget(list []Installed, want string, strict bool) (*Installed, error) {
	r := lookupSelection(list, want)
	if r == nil {
		return nil, nil
	}
	if r.Kind == DefaultKind && isBundledSelection(strings.TrimPrefix(want, DefaultKind+"/")) && r.BundledWith == "" {
		return nil, fmt.Errorf("%w: %s", ErrNotFound, want)
	}
	if r.BundledWith != "" {
		if err := verifyWire2Tree(r.Dir, v.childTreeSHA, strict); err != nil {
			return nil, err
		}
	} else if r.Kind == DefaultKind && (want == stockWire2Commit[:7] || want == DefaultKind+"/"+stockWire2Commit[:7]) {
		if !stockWire2(*r) {
			return nil, fmt.Errorf("the selected runtime is not the original %s release", stockWire2Commit[:7])
		}
		if err := v.verifyStock(*r, strict); err != nil {
			return nil, err
		}
	}
	return r, nil
}
