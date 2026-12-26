// Package distro defines official upstream Linux distribution metadata and
// HTTPS + checksum-verified download helpers. It is strictly tier-1 and
// driver-agnostic: distributions are matched by boot mode, with zero driver IDs,
// zero self-hosted mirrors, and zero bundled images or firmware blobs.
package distro

const (
	// BootModeWSLRootFS identifies a Linux rootfs tarball or .wsl archive
	// suitable for `wsl --import`.
	BootModeWSLRootFS = "wsl-rootfs"
	// BootModeLinuxDirect identifies a kernel + initrd pair for direct Linux boot.
	BootModeLinuxDirect = "linux-direct"
	// BootModeUEFIISO identifies a bootable UEFI ISO image.
	BootModeUEFIISO = "uefi-iso"
	// BootModeCloudImage identifies a raw or qcow2 cloud disk image.
	BootModeCloudImage = "cloud-image"

	// ChecksumAlgoSHA256 selects 64-hex SHA-256 verification (default).
	ChecksumAlgoSHA256 = "sha256"
	// ChecksumAlgoSHA512 selects 128-hex SHA-512 verification (e.g. Debian cloud SHA512SUMS).
	ChecksumAlgoSHA512 = "sha512"
)

// DefaultResources holds sensible baseline VM resources for a distribution.
type DefaultResources struct {
	CPUs     int `json:"cpus"`
	MemoryMB int `json:"memory_mb"`
	DiskGB   int `json:"disk_gb"`
}

// OfficialAsset describes one upstream official downloadable artifact and its
// integrity verification source.
type OfficialAsset struct {
	ID            string   `json:"id"`
	Filename      string   `json:"filename"`
	Role          string   `json:"role"` // "rootfs" | "kernel" | "initrd" | "iso" | "cloud-image"
	URL           string   `json:"url"`
	IndexURL      string   `json:"index_url,omitempty"`
	ChecksumURL   string   `json:"checksum_url,omitempty"`
	ChecksumAlgo  string   `json:"checksum_algo,omitempty"` // "sha256" (default) | "sha512"
	ChecksumEntry string   `json:"checksum_entry,omitempty"`
	SHA256        string   `json:"sha256,omitempty"`
	SHA512        string   `json:"sha512,omitempty"`
	AllowedHosts  []string `json:"allowed_hosts,omitempty"`
	Arch          string   `json:"arch"`
	BootMode      string   `json:"boot_mode"`
	SizeBytes     int64    `json:"size_bytes,omitempty"`
}

// ReleaseChannel groups official assets for a specific distribution release.
type ReleaseChannel struct {
	ID      string          `json:"id"`
	Name    string          `json:"name"`
	Version string          `json:"version"`
	LTS     bool            `json:"lts,omitempty"`
	Assets  []OfficialAsset `json:"assets"`
}

// Distribution describes an official upstream Linux distribution entry.
type Distribution struct {
	ID                 string           `json:"id"`
	Name               string           `json:"name"`
	Family             string           `json:"family"`
	Homepage           string           `json:"homepage"`
	Description        string           `json:"description,omitempty"`
	SupportedBootModes []string         `json:"supported_boot_modes"`
	DefaultResources   DefaultResources `json:"default_resources"`
	Channels           []ReleaseChannel `json:"channels"`
}

// BuiltinCatalog returns a fresh copy of the official upstream Linux
// distribution metadata catalog. Every URL points exclusively to official
// upstream hosts.
func BuiltinCatalog() []Distribution {
	return []Distribution{
		{
			ID:                 "debian",
			Name:               "Debian",
			Family:             "linux",
			Homepage:           "https://www.debian.org/",
			Description:        "Official Debian 13 (Trixie / stable) netboot kernel/initrd and genericcloud raw image.",
			SupportedBootModes: []string{BootModeLinuxDirect, BootModeCloudImage},
			DefaultResources:   DefaultResources{CPUs: 2, MemoryMB: 2048, DiskGB: 32},
			Channels: []ReleaseChannel{
				{
					ID:      "stable",
					Name:    "Debian 13 (Trixie / Stable)",
					Version: "13",
					LTS:     true,
					Assets: []OfficialAsset{
						{
							ID:            "debian-13-netboot-linux-amd64",
							Filename:      "linux",
							Role:          "kernel",
							URL:           "https://deb.debian.org/debian/dists/stable/main/installer-amd64/current/images/netboot/debian-installer/amd64/linux",
							ChecksumURL:   "https://deb.debian.org/debian/dists/stable/main/installer-amd64/current/images/SHA256SUMS",
							ChecksumAlgo:  ChecksumAlgoSHA256,
							ChecksumEntry: "./netboot/debian-installer/amd64/linux",
							AllowedHosts:  []string{"deb.debian.org", "cdn-fastly.deb.debian.org"},
							Arch:          "amd64",
							BootMode:      BootModeLinuxDirect,
						},
						{
							ID:            "debian-13-netboot-initrd-amd64",
							Filename:      "initrd.gz",
							Role:          "initrd",
							URL:           "https://deb.debian.org/debian/dists/stable/main/installer-amd64/current/images/netboot/debian-installer/amd64/initrd.gz",
							ChecksumURL:   "https://deb.debian.org/debian/dists/stable/main/installer-amd64/current/images/SHA256SUMS",
							ChecksumAlgo:  ChecksumAlgoSHA256,
							ChecksumEntry: "./netboot/debian-installer/amd64/initrd.gz",
							AllowedHosts:  []string{"deb.debian.org", "cdn-fastly.deb.debian.org"},
							Arch:          "amd64",
							BootMode:      BootModeLinuxDirect,
						},
						{
							ID:            "debian-13-genericcloud-raw-amd64",
							Filename:      "debian-13-genericcloud-amd64.raw",
							Role:          "cloud-image",
							URL:           "https://cloud.debian.org/images/cloud/trixie/latest/debian-13-genericcloud-amd64.raw",
							ChecksumURL:   "https://cloud.debian.org/images/cloud/trixie/latest/SHA512SUMS",
							ChecksumAlgo:  ChecksumAlgoSHA512,
							ChecksumEntry: "debian-13-genericcloud-amd64.raw",
							AllowedHosts:  []string{"cloud.debian.org"},
							Arch:          "amd64",
							BootMode:      BootModeCloudImage,
						},
					},
				},
			},
		},
		{
			ID:                 "ubuntu",
			Name:               "Ubuntu",
			Family:             "linux",
			Homepage:           "https://ubuntu.com/",
			Description:        "Official Ubuntu 24.04 LTS (Noble Numbat) WSL rootfs, cloud direct-boot kernel/initrd, cloud disk, and live server ISO.",
			SupportedBootModes: []string{BootModeWSLRootFS, BootModeLinuxDirect, BootModeCloudImage, BootModeUEFIISO},
			DefaultResources:   DefaultResources{CPUs: 4, MemoryMB: 4096, DiskGB: 64},
			Channels: []ReleaseChannel{
				{
					ID:      "lts",
					Name:    "Ubuntu 24.04 LTS (Noble)",
					Version: "24.04",
					LTS:     true,
					Assets: []OfficialAsset{
						{
							ID:            "ubuntu-24.04-wsl-amd64",
							Filename:      "ubuntu-noble-wsl-amd64-24.04lts.rootfs.tar.gz",
							Role:          "rootfs",
							URL:           "https://cloud-images.ubuntu.com/wsl/releases/24.04/current/ubuntu-noble-wsl-amd64-24.04lts.rootfs.tar.gz",
							ChecksumURL:   "https://cloud-images.ubuntu.com/wsl/releases/24.04/current/SHA256SUMS",
							ChecksumAlgo:  ChecksumAlgoSHA256,
							ChecksumEntry: "ubuntu-noble-wsl-amd64-24.04lts.rootfs.tar.gz",
							AllowedHosts:  []string{"cloud-images.ubuntu.com"},
							Arch:          "amd64",
							BootMode:      BootModeWSLRootFS,
						},
						{
							ID:            "ubuntu-24.04-cloud-kernel-amd64",
							Filename:      "ubuntu-24.04-server-cloudimg-amd64-vmlinuz-generic",
							Role:          "kernel",
							URL:           "https://cloud-images.ubuntu.com/releases/24.04/release/unpacked/ubuntu-24.04-server-cloudimg-amd64-vmlinuz-generic",
							ChecksumURL:   "https://cloud-images.ubuntu.com/releases/24.04/release/unpacked/SHA256SUMS",
							ChecksumAlgo:  ChecksumAlgoSHA256,
							ChecksumEntry: "ubuntu-24.04-server-cloudimg-amd64-vmlinuz-generic",
							AllowedHosts:  []string{"cloud-images.ubuntu.com"},
							Arch:          "amd64",
							BootMode:      BootModeLinuxDirect,
						},
						{
							ID:            "ubuntu-24.04-cloud-initrd-amd64",
							Filename:      "ubuntu-24.04-server-cloudimg-amd64-initrd-generic",
							Role:          "initrd",
							URL:           "https://cloud-images.ubuntu.com/releases/24.04/release/unpacked/ubuntu-24.04-server-cloudimg-amd64-initrd-generic",
							ChecksumURL:   "https://cloud-images.ubuntu.com/releases/24.04/release/unpacked/SHA256SUMS",
							ChecksumAlgo:  ChecksumAlgoSHA256,
							ChecksumEntry: "ubuntu-24.04-server-cloudimg-amd64-initrd-generic",
							AllowedHosts:  []string{"cloud-images.ubuntu.com"},
							Arch:          "amd64",
							BootMode:      BootModeLinuxDirect,
						},
						{
							ID:            "ubuntu-24.04-cloud-disk-amd64",
							Filename:      "ubuntu-24.04-server-cloudimg-amd64.img",
							Role:          "cloud-image",
							URL:           "https://cloud-images.ubuntu.com/releases/24.04/release/ubuntu-24.04-server-cloudimg-amd64.img",
							ChecksumURL:   "https://cloud-images.ubuntu.com/releases/24.04/release/SHA256SUMS",
							ChecksumAlgo:  ChecksumAlgoSHA256,
							ChecksumEntry: "ubuntu-24.04-server-cloudimg-amd64.img",
							AllowedHosts:  []string{"cloud-images.ubuntu.com"},
							Arch:          "amd64",
							BootMode:      BootModeCloudImage,
						},
						{
							ID:            "ubuntu-24.04-live-server-amd64",
							Filename:      "ubuntu-24.04.5-live-server-amd64.iso",
							Role:          "iso",
							URL:           "https://releases.ubuntu.com/24.04/ubuntu-24.04.5-live-server-amd64.iso",
							ChecksumURL:   "https://releases.ubuntu.com/24.04/SHA256SUMS",
							ChecksumAlgo:  ChecksumAlgoSHA256,
							ChecksumEntry: "ubuntu-24.04.5-live-server-amd64.iso",
							AllowedHosts:  []string{"releases.ubuntu.com"},
							Arch:          "amd64",
							BootMode:      BootModeUEFIISO,
						},
					},
				},
			},
		},
		{
			ID:                 "alpine",
			Name:               "Alpine Linux",
			Family:             "linux",
			Homepage:           "https://alpinelinux.org/",
			Description:        "Official Alpine Linux latest-stable minirootfs resolved via the rolling latest-releases.yaml index.",
			SupportedBootModes: []string{BootModeWSLRootFS},
			DefaultResources:   DefaultResources{CPUs: 2, MemoryMB: 1024, DiskGB: 16},
			Channels: []ReleaseChannel{
				{
					ID:      "latest-stable",
					Name:    "Alpine Linux (Latest Stable)",
					Version: "3.25.1",
					Assets: []OfficialAsset{
						{
							ID:            "alpine-minirootfs-latest-amd64",
							Filename:      "alpine-minirootfs-3.25.1-x86_64.tar.gz",
							Role:          "rootfs",
							URL:           "https://dl-cdn.alpinelinux.org/alpine/latest-stable/releases/x86_64/alpine-minirootfs-3.25.1-x86_64.tar.gz",
							IndexURL:      "https://dl-cdn.alpinelinux.org/alpine/latest-stable/releases/x86_64/latest-releases.yaml",
							ChecksumURL:   "https://dl-cdn.alpinelinux.org/alpine/latest-stable/releases/x86_64/alpine-minirootfs-3.25.1-x86_64.tar.gz.sha256",
							ChecksumAlgo:  ChecksumAlgoSHA256,
							ChecksumEntry: "alpine-minirootfs-3.25.1-x86_64.tar.gz",
							AllowedHosts:  []string{"dl-cdn.alpinelinux.org"},
							Arch:          "amd64",
							BootMode:      BootModeWSLRootFS,
						},
					},
				},
			},
		},
		{
			ID:                 "fedora",
			Name:               "Fedora Linux",
			Family:             "linux",
			Homepage:           "https://fedoraproject.org/",
			Description:        "Official Fedora 45 WSL base image and Cloud qcow2 image served directly from canonical dl.fedoraproject.org.",
			SupportedBootModes: []string{BootModeWSLRootFS, BootModeCloudImage},
			DefaultResources:   DefaultResources{CPUs: 4, MemoryMB: 4096, DiskGB: 40},
			Channels: []ReleaseChannel{
				{
					ID:      "stable",
					Name:    "Fedora 45",
					Version: "45",
					Assets: []OfficialAsset{
						{
							ID:            "fedora-45-wsl-base-amd64",
							Filename:      "Fedora-WSL-Base-45-1.4.x86_64.wsl",
							Role:          "rootfs",
							URL:           "https://dl.fedoraproject.org/pub/fedora/linux/releases/45/Container/x86_64/images/Fedora-WSL-Base-45-1.4.x86_64.wsl",
							IndexURL:      "https://fedoraproject.org/releases.json",
							ChecksumURL:   "https://dl.fedoraproject.org/pub/fedora/linux/releases/45/Container/x86_64/images/Fedora-Container-45-1.4-x86_64-CHECKSUM",
							ChecksumAlgo:  ChecksumAlgoSHA256,
							ChecksumEntry: "Fedora-WSL-Base-45-1.4.x86_64.wsl",
							AllowedHosts:  []string{"dl.fedoraproject.org"},
							Arch:          "amd64",
							BootMode:      BootModeWSLRootFS,
						},
						{
							ID:            "fedora-45-cloud-base-amd64",
							Filename:      "Fedora-Cloud-Base-Generic-45-1.4.x86_64.qcow2",
							Role:          "cloud-image",
							URL:           "https://dl.fedoraproject.org/pub/fedora/linux/releases/45/Cloud/x86_64/images/Fedora-Cloud-Base-Generic-45-1.4.x86_64.qcow2",
							IndexURL:      "https://fedoraproject.org/releases.json",
							ChecksumURL:   "https://dl.fedoraproject.org/pub/fedora/linux/releases/45/Cloud/x86_64/images/Fedora-Cloud-45-1.4-x86_64-CHECKSUM",
							ChecksumAlgo:  ChecksumAlgoSHA256,
							ChecksumEntry: "Fedora-Cloud-Base-Generic-45-1.4.x86_64.qcow2",
							AllowedHosts:  []string{"dl.fedoraproject.org"},
							Arch:          "amd64",
							BootMode:      BootModeCloudImage,
						},
					},
				},
			},
		},
	}
}
