package app

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// Linux OS detection: identify which distribution lives on a block device so
// the UI can show a per-distro icon and a human-readable system name.
//
// Two read-only strategies, in order of preference:
//  1. the partition is mounted right now -> read <mount>/etc/os-release
//     (falling back to <mount>/usr/lib/os-release);
//  2. the partition is an unmounted ext2/3/4 filesystem -> pull the same file
//     out of the filesystem image with `debugfs -R cat`, which never writes
//     to the device (safe for disks that carry a live system).
//
// Anything else (vfat/exFAT/NTFS/btrfs/xfs, unreadable devices) yields an
// empty result and the UI falls back to a generic icon.

// linuxOSInfo is the normalized identification of a Linux system on a device.
type linuxOSInfo struct {
	ID   string // canonical distro id, e.g. "ubuntu", "debian", "arch"
	Name string // display string, e.g. "Ubuntu 24.04.4 LTS"
}

// linuxOSReleasePaths are the standard locations of the os-release file.
var linuxOSReleasePaths = []string{"etc/os-release", "usr/lib/os-release"}

// linuxOSProbeMount reads os-release from a live mountpoint.
func linuxOSProbeMount(mountpoint string) linuxOSInfo {
	for _, rel := range linuxOSReleasePaths {
		data, err := os.ReadFile(filepath.Join(mountpoint, rel))
		if err != nil {
			continue
		}
		if info := linuxOSParseRelease(string(data)); info.ID != "" {
			return info
		}
	}
	return linuxOSInfo{}
}

// linuxOSProbeDevice reads os-release from an unmounted ext2/3/4 partition
// through debugfs (strictly read-only). fstype gates the call so we never
// invoke debugfs on filesystems it cannot understand.
func linuxOSProbeDevice(devPath, fstype string) linuxOSInfo {
	switch strings.ToLower(fstype) {
	case "ext2", "ext3", "ext4":
	default:
		return linuxOSInfo{}
	}
	bin := linuxOSDebugfsBinary()
	if bin == "" {
		return linuxOSInfo{}
	}
	for _, rel := range linuxOSReleasePaths {
		code, out := apfsRun([]string{bin, "-R", "cat /" + rel, devPath}, 15*time.Second)
		if code != 0 {
			continue
		}
		if info := linuxOSParseRelease(out); info.ID != "" {
			return info
		}
	}
	return linuxOSInfo{}
}

// linuxOSDebugfsBinary locates the debugfs binary; it lives in /sbin or
// /usr/sbin which may be absent from the GUI process PATH.
func linuxOSDebugfsBinary() string {
	for _, cand := range []string{"debugfs", "/usr/sbin/debugfs", "/sbin/debugfs"} {
		if strings.ContainsRune(cand, '/') {
			if st, err := os.Stat(cand); err == nil && !st.IsDir() {
				return cand
			}
			continue
		}
		for _, dir := range strings.Split(os.Getenv("PATH"), string(os.PathListSeparator)) {
			if dir == "" {
				continue
			}
			if st, err := os.Stat(filepath.Join(dir, cand)); err == nil && !st.IsDir() {
				return filepath.Join(dir, cand)
			}
		}
	}
	return ""
}

// linuxOSParseRelease parses an os-release file (KEY="value" lines) and
// normalizes it to a canonical distro id plus a display name.
func linuxOSParseRelease(content string) linuxOSInfo {
	fields := map[string]string{}
	for _, line := range strings.Split(content, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		key = strings.TrimSpace(key)
		value = strings.TrimSpace(value)
		value = strings.Trim(value, `"'`)
		fields[key] = value
	}
	id := strings.ToLower(fields["ID"])
	if id == "" {
		return linuxOSInfo{}
	}
	like := strings.ToLower(fields["ID_LIKE"])
	name := fields["PRETTY_NAME"]
	if name == "" {
		name = fields["NAME"]
		version := fields["VERSION"]
		if version == "" {
			version = fields["VERSION_ID"]
		}
		if version != "" && name != "" && !strings.Contains(name, version) {
			name += " " + version
		}
	}
	return linuxOSInfo{ID: linuxOSNormalizeID(id, like), Name: strings.TrimSpace(name)}
}

// linuxOSNormalizeID maps a raw os-release ID (with ID_LIKE as a fallback
// hint) onto the small set of ids the frontend knows icons for. The exact ID
// wins because ID_LIKE lists upstream families ("rhel centos fedora" for
// Rocky) that must not shadow the real distro; unknown families keep their
// raw id so the UI can still label them, with a generic icon.
func linuxOSNormalizeID(id, like string) string {
	switch id {
	case "ubuntu", "debian", "fedora", "arch", "alpine", "gentoo", "nixos",
		"deepin", "kylin", "uos", "manjaro", "rocky":
		return id
	case "linuxmint", "mint":
		return "mint"
	case "almalinux", "alma":
		return "almalinux"
	case "centos", "rhel":
		return "centos"
	}
	if strings.HasPrefix(id, "opensuse") || strings.HasPrefix(id, "suse") || strings.HasPrefix(id, "sled") || strings.HasPrefix(id, "sles") {
		return "opensuse"
	}
	has := func(token string) bool { return strings.Contains(like, token) }
	switch {
	case has("manjaro"):
		return "manjaro"
	case has("linuxmint"), has("mint"):
		return "mint"
	case has("deepin"):
		return "deepin"
	case has("kylin"):
		return "kylin"
	case has("uos"):
		return "uos"
	case has("ubuntu"):
		return "ubuntu"
	case has("debian"):
		return "debian"
	case has("fedora"):
		return "fedora"
	case has("arch"):
		return "arch"
	case has("alpine"):
		return "alpine"
	case has("suse"):
		return "opensuse"
	case has("rocky"):
		return "rocky"
	case has("almalinux"), has("alma"):
		return "almalinux"
	case has("centos"), has("rhel"):
		return "centos"
	case has("gentoo"):
		return "gentoo"
	case has("nixos"):
		return "nixos"
	}
	return id
}

// linuxOSFromLabel infers the system from a filesystem label when the
// filesystem has no readable os-release (NTFS Windows, Ventoy, ISO9660).
func linuxOSFromLabel(label, fstype string) linuxOSInfo {
	l := strings.ToLower(strings.TrimSpace(label))
	ft := strings.ToLower(fstype)
	switch {
	case strings.Contains(l, "ventoy") || strings.Contains(l, "vtoyefi"):
		return linuxOSInfo{ID: "ventoy", Name: "Ventoy"}
	case ft == "iso9660" || ft == "udf":
		// An optical/disc image label usually names the distro.
		if info := linuxOSFromImageID("", label); info.ID != "" {
			return info
		}
		return linuxOSInfo{}
	case ft == "ntfs" || ft == "exfat" || ft == "vfat" || ft == "fat32" || ft == "fat":
		// A Windows system partition usually carries a tell-tale label such as
		// "Windows", "Win10Home X64" or "系统". Data disks are not matched.
		if strings.Contains(l, "win") {
			return linuxOSInfo{ID: "windows", Name: strings.TrimSpace(label)}
		}
	}
	return linuxOSInfo{}
}

// linuxOSFromImageID infers the distro of a VM created from the built-in
// catalog (or a local ISO path) without touching any disk.
func linuxOSFromImageID(imageID, isoPath string) linuxOSInfo {
	hay := strings.ToLower(imageID + " " + isoPath)
	switch {
	case strings.Contains(hay, "windows"), strings.Contains(hay, "win11"), strings.Contains(hay, "win10"),
		strings.Contains(hay, "win7"), strings.Contains(hay, "winxp"), strings.Contains(hay, "firpe"):
		return linuxOSInfo{ID: "windows"}
	case strings.Contains(hay, "phoenix"):
		return linuxOSInfo{ID: "phoenix"}
	case strings.Contains(hay, "android-x86"), strings.Contains(hay, "androidx86"), strings.Contains(hay, "bliss os"):
		return linuxOSInfo{ID: "android"}
	case strings.Contains(hay, "ubuntu"):
		return linuxOSInfo{ID: "ubuntu"}
	case strings.Contains(hay, "debian"):
		return linuxOSInfo{ID: "debian"}
	case strings.Contains(hay, "alpine"):
		return linuxOSInfo{ID: "alpine"}
	case strings.Contains(hay, "fedora"):
		return linuxOSInfo{ID: "fedora"}
	case strings.Contains(hay, "arch"):
		return linuxOSInfo{ID: "arch"}
	case strings.Contains(hay, "centos"):
		return linuxOSInfo{ID: "centos"}
	case strings.Contains(hay, "opensuse"), strings.Contains(hay, "suse"):
		return linuxOSInfo{ID: "opensuse"}
	case strings.Contains(hay, "mint"):
		return linuxOSInfo{ID: "mint"}
	case strings.Contains(hay, "deepin"):
		return linuxOSInfo{ID: "deepin"}
	}
	return linuxOSInfo{}
}

// linuxOSProbeDeviceTree walks the partition tree of a device (whole disk or
// single partition) and returns the first Linux system it finds: mounted
// partitions are read directly, unmounted ext partitions through debugfs.
// Partitions that serve the host (/, /home, ...) are skipped so a foreign
// drive never causes the host's own os-release to be reported.
func linuxOSProbeDeviceTree(devPath string) linuxOSInfo {
	code, out := apfsRun([]string{"lsblk", "-J", "-o", "NAME,FSTYPE,MOUNTPOINT,LABEL", devPath}, 15*time.Second)
	if code != 0 {
		return linuxOSInfo{}
	}
	var data struct {
		BlockDevices []map[string]any `json:"blockdevices"`
	}
	if json.Unmarshal([]byte(out), &data) != nil {
		return linuxOSInfo{}
	}
	type candidate struct {
		path, fstype, mount, label string
	}
	var cands []candidate
	var walk func(dev map[string]any)
	walk = func(dev map[string]any) {
		name := strOf(dev["name"])
		if name != "" {
			cands = append(cands, candidate{
				path:   "/dev/" + name,
				fstype: strOf(dev["fstype"]),
				mount:  strOf(dev["mountpoint"]),
				label:  strOf(dev["label"]),
			})
		}
		for _, child := range toStringSlice(dev["children"]) {
			walk(child)
		}
	}
	for _, dev := range data.BlockDevices {
		walk(dev)
	}
	for _, c := range cands {
		if linuxRawPartitionHostUse(c.path, c.mount, "") != "" {
			continue
		}
		if info := linuxOSProbePartition(c.path, c.fstype, c.mount, c.label, ""); info.ID != "" {
			return info
		}
	}
	return linuxOSInfo{}
}

// linuxOSCache memoizes probe results so repeated UI refreshes do not re-run
// debugfs on every partition. Entries expire after a minute; a replug or a
// fresh install is picked up on the next refresh.
var (
	linuxOSCacheMu  sync.Mutex
	linuxOSCache    = map[string]linuxOSCacheEntry{}
	linuxOSCacheTTL = 60 * time.Second
)

type linuxOSCacheEntry struct {
	info linuxOSInfo
	at   time.Time
}

// linuxOSProbePartition identifies the system on one partition, using the
// mountpoint when live, debugfs otherwise, and a filesystem-label heuristic
// as a last resort (Windows/Ventoy). hostUsed partitions are never probed so
// the host's own os-release is not mistaken for a guest system.
func linuxOSProbePartition(path, fstype, mountpoint, label, hostUsed string) linuxOSInfo {
	if hostUsed != "" || path == "" {
		return linuxOSInfo{}
	}
	linuxOSCacheMu.Lock()
	if e, ok := linuxOSCache[path]; ok && time.Since(e.at) < linuxOSCacheTTL {
		linuxOSCacheMu.Unlock()
		return e.info
	}
	linuxOSCacheMu.Unlock()
	var info linuxOSInfo
	if mountpoint != "" {
		info = linuxOSProbeMount(mountpoint)
	} else {
		info = linuxOSProbeDevice(path, fstype)
	}
	if info.ID == "" {
		info = linuxOSFromLabel(label, fstype)
	}
	linuxOSCacheMu.Lock()
	linuxOSCache[path] = linuxOSCacheEntry{info: info, at: time.Now()}
	linuxOSCacheMu.Unlock()
	return info
}

// linuxOSProbeCached walks a device tree (whole disk or single partition)
// with caching; used by the VM list where only the device path is known.
func linuxOSProbeCached(devPath string) linuxOSInfo {
	linuxOSCacheMu.Lock()
	key := "tree:" + devPath
	if e, ok := linuxOSCache[key]; ok && time.Since(e.at) < linuxOSCacheTTL {
		linuxOSCacheMu.Unlock()
		return e.info
	}
	linuxOSCacheMu.Unlock()
	info := linuxOSProbeDeviceTree(devPath)
	linuxOSCacheMu.Lock()
	linuxOSCache[key] = linuxOSCacheEntry{info: info, at: time.Now()}
	linuxOSCacheMu.Unlock()
	return info
}

// linuxOSCacheDrop removes cached probe results for a device (and its
// partitions) so a freshly granted read ACL triggers a re-probe.
func linuxOSCacheDrop(devPath string) {
	linuxOSCacheMu.Lock()
	for k := range linuxOSCache {
		if k == devPath || k == "tree:"+devPath || strings.HasPrefix(k, devPath+"/") {
			delete(linuxOSCache, k)
		}
	}
	linuxOSCacheMu.Unlock()
}

// LinuxOSInfo is the exported result of identifying a system on a device.
type LinuxOSInfo struct {
	OSID   string `json:"os_id"`
	OSName string `json:"os_name"`
}

// linuxOSGrantRead grants the current user read access to a device and its
// partitions through a single polkit-authorized setfacl (the same privileged
// path APFS boot uses for read-only mounts). setfacl accepts multiple paths,
// so one authorization covers the whole disk tree.
func linuxOSGrantRead(devPath string) bool {
	devs := []string{devPath}
	base := strings.TrimPrefix(devPath, "/dev/")
	if code, out := apfsRun([]string{"lsblk", "-n", "-r", "-o", "NAME", devPath}, 10*time.Second); code == 0 {
		for _, row := range strings.Split(out, "\n") {
			name := strings.TrimSpace(row)
			if name == "" || name == base {
				continue
			}
			devs = append(devs, "/dev/"+name)
		}
	}
	user := apfsCurrentUser()
	args := append([]string{"pkexec", "setfacl", "-m", "u:" + user + ":r"}, devs...)
	code, _ := apfsRun(args, 120*time.Second)
	if code != 0 {
		return false
	}
	// Verify the primary device actually became readable.
	return apfsCanReadDevice(devPath) || apfsCanReadDevice(devs[len(devs)-1])
}

// IdentifyLinuxDiskOS performs an elevated, read-only probe of the system on
// a block device the current user cannot read directly (an unmounted external
// Linux drive). It grants a read-only ACL via polkit, then re-probes. The UI
// calls this explicitly so the privilege prompt never fires during a plain
// list refresh.
func (a *App) IdentifyLinuxDiskOS(devPath string) LinuxOSInfo {
	devPath = strings.TrimSpace(devPath)
	if !strings.HasPrefix(devPath, "/dev/") {
		return LinuxOSInfo{}
	}
	if st, err := os.Stat(devPath); err != nil || st.IsDir() {
		return LinuxOSInfo{}
	}
	if !apfsCanReadDevice(devPath) && !linuxOSGrantRead(devPath) {
		return LinuxOSInfo{}
	}
	linuxOSCacheDrop(devPath)
	info := linuxOSProbeDeviceTree(devPath)
	return LinuxOSInfo{OSID: info.ID, OSName: info.Name}
}
