package opencore

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/pelletier/go-toml/v2"

	"github.com/Nwflower/reims-go/internal/macos/diskfs"
)

// FyRunGraphics reads only the graphics subset shipped next to bin/fyrun.
// Never use manifest-provided paths to select arbitrary host files.
func FyRunGraphics(exe string) ([]KextSpec, error) {
	dir := filepath.Join(filepath.Dir(filepath.Dir(exe)), "share", "x86")
	raw, err := os.ReadFile(filepath.Join(dir, "set.toml"))
	if err != nil {
		return nil, err
	}
	var set struct {
		Format int
		Kext   []struct{ BundlePath, ExecutablePath, PlistPath, Arch, MinKernel, MaxKernel, SHA256 string }
	}
	names := []string{"Graft", "ReimsGraphics", "RgfxGate"}
	if err := toml.Unmarshal(raw, &set); err != nil || set.Format != 1 || len(set.Kext) != len(names) {
		return nil, fmt.Errorf("invalid x86 graphics set.toml in %s", dir)
	}
	specs := make([]KextSpec, 0, len(names))
	for i, name := range names {
		e := set.Kext[i]
		if e.BundlePath != name+".kext" || e.ExecutablePath != "Contents/MacOS/"+name || e.PlistPath != "Contents/Info.plist" || e.Arch != "x86_64" || e.MinKernel != "20.0.0" || e.MaxKernel != "" {
			return nil, fmt.Errorf("invalid x86 graphics entry for %s", name)
		}
		spec := KextSpec{Path: filepath.Join(dir, name+".kext"), MinKernel: e.MinKernel}
		k, err := readKextBundle(spec)
		if err != nil {
			return nil, err
		}
		if k.executable != name || len(k.files) != 2 || fmt.Sprintf("%x", sha256.Sum256(k.files[e.ExecutablePath])) != e.SHA256 {
			return nil, fmt.Errorf("x86 graphics bundle or checksum mismatch for %s", name)
		}
		specs = append(specs, spec)
	}
	return specs, nil
}

func graphicsBundle(name string) bool {
	return graphicsKexts[strings.ToLower(name)]
}

// GraphicsCurrent checks the effective Kernel/Add order and both files of
// each bundle. An old executable with an unchanged bundle ID is still stale.
func GraphicsCurrent(image string, specs []KextSpec) (bool, error) {
	fs, closeFS, err := openESPOrRawFAT32(image)
	if err != nil {
		return false, err
	}
	defer closeFS()
	raw, err := fs.ReadFile("EFI/OC/config.plist")
	if err != nil {
		return false, err
	}
	root, err := parsePlistDoc(raw)
	if err != nil {
		return false, err
	}
	add := root.lookupPath("Kernel", "Add")
	if add == nil || add.kind != plistArray {
		return false, nil
	}
	seen := 0
	afterSMC := false
	wanted := map[string]bool{}
	for _, entry := range add.arr {
		name, _ := entry.get("BundlePath").asString()
		enabled, _ := entry.get("Enabled").asBool()
		if strings.EqualFold(name, "VirtualSMC.kext") && enabled {
			afterSMC = true
		}
		if !graphicsBundle(name) {
			continue
		}
		if !afterSMC || !enabled || seen >= len(specs) {
			return false, nil
		}
		spec := specs[seen]
		if name != filepath.Base(spec.Path) {
			return false, nil
		}
		exe := "Contents/MacOS/" + strings.TrimSuffix(name, ".kext")
		for key, want := range map[string]string{"Arch": "x86_64", "ExecutablePath": exe, "PlistPath": "Contents/Info.plist", "MinKernel": spec.MinKernel, "MaxKernel": spec.MaxKernel} {
			if got, ok := entry.get(key).asString(); !ok || got != want {
				return false, nil
			}
		}
		for _, rel := range []string{"Contents/Info.plist", exe} {
			expected, err := os.ReadFile(filepath.Join(spec.Path, rel))
			if err != nil {
				return false, err
			}
			data, err := fs.ReadFile("EFI/OC/Kexts/" + name + "/" + rel)
			if err != nil || !bytes.Equal(data, expected) {
				return false, nil
			}
		}
		wanted[strings.ToLower(name)] = true
		seen++
	}
	if seen != len(specs) {
		return false, nil
	}
	for name := range graphicsKexts {
		if !wanted[name] {
			if entry, _ := fs.FindPath("EFI/OC/Kexts/" + name); entry != nil {
				return false, nil
			}
		}
	}
	return true, nil
}

// Rewrite just the managed bundles and Kernel/Add. Preserve all other ESP
// files, disabled entries, boot options, SMBIOS and preboot configuration.
func replaceManagedKexts(fs *diskfs.FAT32, root *plistNode, opts UpgradeOptions, dst string) error {
	loaded, err := loadOrderedKexts(BuildOptions{LiluKextPath: opts.LiluKextPath, VirtualSMCKextPath: opts.VirtualSMCKextPath, ExtraKexts: opts.Graphics})
	if err != nil {
		return err
	}
	managed := func(name string) bool {
		return legacyWLAN(name) || graphicsBundle(name) || (opts.LiluKextPath != "" && strings.EqualFold(name, "Lilu.kext")) || (opts.VirtualSMCKextPath != "" && strings.EqualFold(name, "VirtualSMC.kext"))
	}
	files := map[string][]byte{}
	err = fs.Walk(func(path string, ent diskfs.DirEntry) error {
		lower := strings.ToLower(path)
		if lower == "efi/oc/config.plist" {
			return nil
		}
		if tail, ok := strings.CutPrefix(lower, "efi/oc/kexts/"); ok {
			name, _, _ := strings.Cut(tail, "/")
			if managed(name) {
				return nil
			}
		}
		if ent.Attr&0x10 != 0 {
			files[path+"/"] = nil
			return nil
		}
		data, err := fs.ReadFile(path)
		if err != nil {
			return err
		}
		files[path] = data
		return nil
	})
	if err != nil {
		return err
	}
	removeRecordedBluetooth(root)
	add := newArrayNode()
	if old := root.lookupPath("Kernel", "Add"); old != nil {
		for _, entry := range old.arr {
			name, _ := entry.get("BundlePath").asString()
			if !managed(name) {
				add.arr = append(add.arr, entry)
			}
		}
	}
	entries := kernelEntries(loaded)
	if opts.VirtualSMCKextPath != "" {
		add.arr = append(entries.arr, add.arr...)
	} else {
		add.arr = append(add.arr, entries.arr...)
	}
	root.ensureDict("Kernel").set("Add", add)
	for _, k := range loaded {
		for rel, data := range k.files {
			files["EFI/OC/Kexts/"+k.bundle+"/"+rel] = data
		}
	}
	files["EFI/OC/config.plist"], err = marshalPlistDoc(root)
	if err != nil {
		return err
	}
	return writeBuiltESP(dst, opts.ImageSizeMiB, "", files)
}
