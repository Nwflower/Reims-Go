package app

import (
	"os"
	"path/filepath"
	"testing"
)

func TestLinuxOSParseRelease(t *testing.T) {
	cases := []struct {
		content, id, name string
	}{
		{`NAME="Ubuntu"
VERSION="24.04.4 LTS (Noble Numbat)"
ID=ubuntu
PRETTY_NAME="Ubuntu 24.04.4 LTS"`, "ubuntu", "Ubuntu 24.04.4 LTS"},
		{`NAME="Debian GNU/Linux"
VERSION_ID="13"
ID=debian
PRETTY_NAME="Debian GNU/Linux 13 (trixie)"`, "debian", "Debian GNU/Linux 13 (trixie)"},
		{`ID=linuxmint
ID_LIKE="ubuntu debian"
PRETTY_NAME="Linux Mint 22"`, "mint", "Linux Mint 22"},
		{`ID=arch
PRETTY_NAME="Arch Linux"`, "arch", "Arch Linux"},
		{`ID=manjaro
ID_LIKE=arch
PRETTY_NAME="Manjaro Linux"`, "manjaro", "Manjaro Linux"},
		{`ID=fedora
VERSION_ID=43
NAME="Fedora Linux"`, "fedora", "Fedora Linux 43"},
		{`ID=deepin
ID_LIKE="debian"
PRETTY_NAME="deepin 25"`, "deepin", "deepin 25"},
		{`ID=opensuse-tumbleweed
ID_LIKE="suse"
PRETTY_NAME="openSUSE Tumbleweed"`, "opensuse", "openSUSE Tumbleweed"},
		{`# comment line
ID=rocky
ID_LIKE="rhel centos fedora"
PRETTY_NAME="Rocky Linux 9.5"`, "rocky", "Rocky Linux 9.5"},
		{``, "", ""},
		{`ID=weirddistro
PRETTY_NAME="Weird Distro 1.0"`, "weirddistro", "Weird Distro 1.0"},
	}
	for _, c := range cases {
		got := linuxOSParseRelease(c.content)
		if got.ID != c.id || got.Name != c.name {
			t.Errorf("parse(%q) = %+v, want {%s %s}", c.content, got, c.id, c.name)
		}
	}
}

func TestLinuxOSFromImageID(t *testing.T) {
	cases := []struct{ image, iso, want string }{
		{"ubuntu-24.04.4-desktop-amd64", "", "ubuntu"},
		{"debian-13.8.0-netinst-amd64", "", "debian"},
		{"alpine-3.25.1-standard-x86_64", "", "alpine"},
		{linuxLocalImageID, "/tmp/Fedora-Workstation-Live-x86_64-43.iso", "fedora"},
		{linuxLocalImageID, "/tmp/random.iso", ""},
	}
	for _, c := range cases {
		if got := linuxOSFromImageID(c.image, c.iso); got.ID != c.want {
			t.Errorf("imageID(%s,%s) = %q, want %q", c.image, c.iso, got.ID, c.want)
		}
	}
}

func TestLinuxOSProbeMount(t *testing.T) {
	dir := t.TempDir()
	release := filepath.Join(dir, "etc", "os-release")
	if err := os.MkdirAll(filepath.Dir(release), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(release, []byte("ID=ubuntu\nPRETTY_NAME=\"Ubuntu 24.04.4 LTS\""), 0o644); err != nil {
		t.Fatal(err)
	}
	got := linuxOSProbeMount(dir)
	if got.ID != "ubuntu" || got.Name != "Ubuntu 24.04.4 LTS" {
		t.Fatalf("probe mount = %+v", got)
	}
	if got := linuxOSProbeMount(t.TempDir()); got.ID != "" {
		t.Fatalf("empty dir should yield empty, got %+v", got)
	}
}

func TestLinuxOSProbePartitionHostUsedSkipped(t *testing.T) {
	if got := linuxOSProbePartition("/dev/sda1", "ext4", "/", "", "/"); got.ID != "" {
		t.Fatalf("host-used partition must not be probed, got %+v", got)
	}
	if got := linuxOSProbePartition("", "ext4", "", "", ""); got.ID != "" {
		t.Fatalf("empty path must yield empty, got %+v", got)
	}
}

func TestLinuxOSFromLabel(t *testing.T) {
	cases := []struct{ label, fstype, want string }{
		{"Ventoy", "exfat", "ventoy"},
		{"VTOYEFI", "vfat", "ventoy"},
		{"Win10Home X64", "ntfs", "windows"},
		{"Windows", "ntfs", "windows"},
		{"存储", "ntfs", ""},
		{"ESP", "vfat", ""},
		{"", "ext4", ""},
	}
	for _, c := range cases {
		if got := linuxOSFromLabel(c.label, c.fstype); got.ID != c.want {
			t.Errorf("label(%q,%q) = %q, want %q", c.label, c.fstype, got.ID, c.want)
		}
	}
}
