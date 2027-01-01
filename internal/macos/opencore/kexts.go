package opencore

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// KextSpec identifies a macOS `.kext` bundle on disk and optional Darwin
// kernel version bounds (X.Y.Z) for OpenCore's Kernel > Add entry.
type KextSpec struct {
	Path      string
	MinKernel string
	MaxKernel string
}

type loadedKext struct {
	bundle     string
	identifier string
	executable string
	libraries  []string
	minKernel  string
	maxKernel  string
	files      map[string][]byte
}

func loadOrderedKexts(opts BuildOptions) ([]loadedKext, error) {
	specs := make([]KextSpec, 0, 2+len(opts.ExtraKexts))
	if strings.TrimSpace(opts.LiluKextPath) != "" {
		specs = append(specs, KextSpec{Path: opts.LiluKextPath})
	}
	if strings.TrimSpace(opts.VirtualSMCKextPath) != "" {
		if strings.TrimSpace(opts.LiluKextPath) == "" {
			return nil, fmt.Errorf("VirtualSMC.kext requires Lilu.kext to be loaded first")
		}
		specs = append(specs, KextSpec{Path: opts.VirtualSMCKextPath})
	}
	specs = append(specs, opts.ExtraKexts...)

	loaded := make([]loadedKext, 0, len(specs))
	for _, sp := range specs {
		k, err := readKextBundle(sp)
		if err != nil {
			return nil, err
		}
		loaded = append(loaded, k)
	}
	if err := validateKextSet(loaded); err != nil {
		return nil, err
	}
	return loaded, nil
}

func readKextBundle(spec KextSpec) (loadedKext, error) {
	minK, err := normalizeKernelBound(spec.MinKernel)
	if err != nil {
		return loadedKext{}, fmt.Errorf("kext %s MinKernel: %w", spec.Path, err)
	}
	maxK, err := normalizeKernelBound(spec.MaxKernel)
	if err != nil {
		return loadedKext{}, fmt.Errorf("kext %s MaxKernel: %w", spec.Path, err)
	}
	if minK != "" && maxK != "" && compareDarwinVersions(minK, maxK) > 0 {
		return loadedKext{}, fmt.Errorf("kext %s MinKernel %s exceeds MaxKernel %s", spec.Path, minK, maxK)
	}

	cleaned := filepath.Clean(spec.Path)
	bundle := filepath.Base(cleaned)
	if !strings.HasSuffix(strings.ToLower(bundle), ".kext") {
		return loadedKext{}, fmt.Errorf("%s is not a .kext bundle", spec.Path)
	}
	st, err := os.Stat(cleaned)
	if err != nil {
		return loadedKext{}, fmt.Errorf("stat kext %s: %w", spec.Path, err)
	}
	if !st.IsDir() {
		return loadedKext{}, fmt.Errorf("%s is not a bundle directory", spec.Path)
	}

	files := make(map[string][]byte)
	err = filepath.WalkDir(cleaned, func(p string, d fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			return walkErr
		}
		if p == cleaned {
			return nil
		}
		if strings.HasPrefix(d.Name(), ".") {
			if d.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if d.Type()&os.ModeSymlink != 0 {
			return fmt.Errorf("%s contains symlink %s", spec.Path, p)
		}
		if d.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(cleaned, p)
		if err != nil {
			return err
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		files[filepath.ToSlash(rel)] = data
		return nil
	})
	if err != nil {
		return loadedKext{}, err
	}

	infoBytes, ok := files["Contents/Info.plist"]
	if !ok {
		return loadedKext{}, fmt.Errorf("%s missing Contents/Info.plist", spec.Path)
	}
	infoNode, err := parsePlistDoc(infoBytes)
	if err != nil {
		return loadedKext{}, fmt.Errorf("parse %s/Contents/Info.plist: %w", spec.Path, err)
	}
	ident, _ := infoNode.get("CFBundleIdentifier").asString()
	ident = strings.TrimSpace(ident)
	if ident == "" {
		return loadedKext{}, fmt.Errorf("%s/Contents/Info.plist missing CFBundleIdentifier", spec.Path)
	}
	exe, _ := infoNode.get("CFBundleExecutable").asString()
	exe = strings.TrimSpace(exe)
	if exe != "" {
		exeRel := "Contents/MacOS/" + exe
		if _, ok := files[exeRel]; !ok {
			return loadedKext{}, fmt.Errorf("%s missing executable %s", spec.Path, exeRel)
		}
	}

	var libs []string
	seenLib := make(map[string]bool)
	for _, key := range []string{"OSBundleLibraries", "OSBundleLibraries_x86_64"} {
		libDict := infoNode.get(key)
		if libDict == nil || libDict.kind != plistDict {
			continue
		}
		for _, kv := range libDict.dict {
			if !seenLib[kv.key] {
				seenLib[kv.key] = true
				libs = append(libs, kv.key)
			}
		}
	}
	sort.Strings(libs)
	return loadedKext{
		bundle:     bundle,
		identifier: ident,
		executable: exe,
		libraries:  libs,
		minKernel:  minK,
		maxKernel:  maxK,
		files:      files,
	}, nil
}

func validateKextSet(kexts []loadedKext) error {
	for i, k := range kexts {
		for j := 0; j < i; j++ {
			if strings.EqualFold(kexts[j].bundle, k.bundle) {
				return fmt.Errorf("duplicate kext bundle %s (case-insensitive FAT32 collision with %s)", k.bundle, kexts[j].bundle)
			}
			if kexts[j].identifier == k.identifier {
				return fmt.Errorf("duplicate kext CFBundleIdentifier %s (%s and %s)", k.identifier, kexts[j].bundle, k.bundle)
			}
		}
		for _, dep := range k.libraries {
			if dep == k.identifier {
				continue
			}
			satisfiedEarlier := false
			for j := 0; j < i; j++ {
				if kexts[j].identifier == dep {
					satisfiedEarlier = true
					break
				}
			}
			if satisfiedEarlier {
				continue
			}
			for j := i + 1; j < len(kexts); j++ {
				if kexts[j].identifier == dep {
					return fmt.Errorf("%s depends on %s (%s), which must be loaded before it", k.bundle, kexts[j].bundle, dep)
				}
			}
		}
	}
	return nil
}

func parseDarwinVersion(raw string) ([3]int, bool) {
	parts := strings.Split(raw, ".")
	if len(parts) != 3 {
		return [3]int{}, false
	}
	var out [3]int
	for i, p := range parts {
		if p == "" {
			return [3]int{}, false
		}
		for _, r := range p {
			if r < '0' || r > '9' {
				return [3]int{}, false
			}
		}
		v, err := strconv.Atoi(p)
		if err != nil {
			return [3]int{}, false
		}
		out[i] = v
	}
	return out, true
}

func normalizeKernelBound(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "", nil
	}
	if _, ok := parseDarwinVersion(s); !ok {
		return "", fmt.Errorf("invalid Darwin kernel version %q (expected X.Y.Z)", raw)
	}
	return s, nil
}

func compareDarwinVersions(a, b string) int {
	va, _ := parseDarwinVersion(a)
	vb, _ := parseDarwinVersion(b)
	for i := 0; i < 3; i++ {
		if va[i] < vb[i] {
			return -1
		}
		if va[i] > vb[i] {
			return 1
		}
	}
	return 0
}
