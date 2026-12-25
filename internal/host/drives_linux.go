//go:build linux

package host

import (
	"bufio"
	"os"
	"path/filepath"
	"strings"
)

var linuxSkipFSTypes = map[string]bool{
	"autofs": true, "bpf": true, "binfmt_misc": true, "cgroup": true, "cgroup2": true,
	"configfs": true, "debugfs": true, "devpts": true, "devtmpfs": true, "efivarfs": true,
	"fusectl": true, "hugetlbfs": true, "mqueue": true, "nsfs": true, "overlay": true,
	"proc": true, "pstore": true, "ramfs": true, "rpc_pipefs": true, "securityfs": true,
	"squashfs": true, "sysfs": true, "tmpfs": true, "tracefs": true, "iso9660": true, "udf": true,
}

var linuxKeepFSTypes = map[string]bool{
	"btrfs": true, "ext2": true, "ext3": true, "ext4": true, "exfat": true, "f2fs": true,
	"fuseblk": true, "ntfs": true, "ntfs3": true, "vfat": true, "xfs": true, "zfs": true,
}

// ListDrives returns local mounted filesystems a data folder could go on.
func ListDrives() []Drive {
	f, err := os.Open("/proc/self/mountinfo")
	if err != nil {
		return fallbackLinuxDrive()
	}
	defer f.Close()

	seen := map[string]bool{}
	var out []Drive
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		mount, fsType, source, ok := parseMountInfo(sc.Text())
		if !ok || linuxSkipFSTypes[fsType] || !linuxKeepFSTypes[fsType] {
			continue
		}
		if seen[mount] {
			continue
		}
		free, ok := FreeGB(mount)
		if !ok {
			continue
		}
		seen[mount] = true
		out = append(out, Drive{
			Root:     mount,
			FreeGB:   free,
			System:   mount == "/",
			External: linuxMountExternal(source),
		})
	}
	if len(out) == 0 {
		return fallbackLinuxDrive()
	}
	return out
}

func fallbackLinuxDrive() []Drive {
	free, _ := FreeGB("/")
	return []Drive{{Root: "/", FreeGB: free, System: true}}
}

func parseMountInfo(line string) (mount, fsType, source string, ok bool) {
	fields := strings.Split(line, " ")
	sep := -1
	for i, field := range fields {
		if field == "-" {
			sep = i
			break
		}
	}
	if sep < 6 || sep+3 > len(fields) {
		return "", "", "", false
	}
	return unescapeMount(fields[4]), fields[sep+1], unescapeMount(fields[sep+2]), true
}

func unescapeMount(value string) string {
	replacer := strings.NewReplacer(`\040`, " ", `\011`, "\t", `\012`, "\n", `\134`, `\`)
	return replacer.Replace(value)
}

func linuxMountExternal(source string) bool {
	if !strings.HasPrefix(source, "/dev/") {
		return false
	}
	name := filepath.Base(source)
	for _, candidate := range linuxBlockParents(name) {
		raw, err := os.ReadFile("/sys/class/block/" + candidate + "/removable")
		if err != nil {
			continue
		}
		return strings.TrimSpace(string(raw)) == "1"
	}
	return false
}

func linuxBlockParents(name string) []string {
	out := []string{name}
	if trimmed := strings.TrimRight(name, "0123456789"); trimmed != name && trimmed != "" {
		out = append(out, trimmed)
	}
	if strings.HasPrefix(name, "nvme") || strings.HasPrefix(name, "mmcblk") {
		if i := strings.LastIndex(name, "p"); i > 0 {
			out = append(out, name[:i])
		}
	}
	return out
}
