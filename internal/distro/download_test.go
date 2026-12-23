package distro

import (
	"context"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func TestBuiltinCatalogIntegrityAndOfficialSources(t *testing.T) {
	catalog := BuiltinCatalog()
	if len(catalog) < 4 {
		t.Fatalf("catalog has %d entries, want at least 4 (debian, ubuntu, alpine, fedora)", len(catalog))
	}
	wantIDs := map[string]bool{"debian": false, "ubuntu": false, "alpine": false, "fedora": false}
	for _, d := range catalog {
		if _, ok := wantIDs[d.ID]; ok {
			wantIDs[d.ID] = true
		}
		if d.Family != "linux" {
			t.Errorf("%s: family = %q, want linux", d.ID, d.Family)
		}
		if !strings.HasPrefix(d.Homepage, "https://") {
			t.Errorf("%s: homepage %q must be HTTPS", d.ID, d.Homepage)
		}
		if len(d.SupportedBootModes) == 0 {
			t.Errorf("%s: missing supported_boot_modes", d.ID)
		}
		if d.DefaultResources.CPUs <= 0 || d.DefaultResources.MemoryMB <= 0 || d.DefaultResources.DiskGB <= 0 {
			t.Errorf("%s: invalid default resources %+v", d.ID, d.DefaultResources)
		}
		if len(d.Channels) == 0 {
			t.Errorf("%s: has no release channels", d.ID)
		}
		for _, ch := range d.Channels {
			if len(ch.Assets) == 0 {
				t.Errorf("%s/%s: has no assets", d.ID, ch.ID)
			}
			for _, a := range ch.Assets {
				if !strings.HasPrefix(a.URL, "https://") {
					t.Errorf("%s/%s: asset %s URL %q must be HTTPS", d.ID, ch.ID, a.ID, a.URL)
				}
				if a.ChecksumURL == "" && a.SHA256 == "" && a.SHA512 == "" {
					t.Errorf("%s/%s: asset %s missing ChecksumURL and pinned checksum", d.ID, ch.ID, a.ID)
				}
				if a.ChecksumURL != "" && !strings.HasPrefix(a.ChecksumURL, "https://") {
					t.Errorf("%s/%s: asset %s ChecksumURL %q must be HTTPS", d.ID, ch.ID, a.ID, a.ChecksumURL)
				}
				switch a.BootMode {
				case BootModeWSLRootFS, BootModeLinuxDirect, BootModeUEFIISO, BootModeCloudImage:
				default:
					t.Errorf("%s/%s: asset %s invalid boot_mode %q", d.ID, ch.ID, a.ID, a.BootMode)
				}
				if a.Arch == "" || a.Filename == "" {
					t.Errorf("%s/%s: asset %s missing arch/filename", d.ID, ch.ID, a.ID)
				}
			}
		}
	}
	for id, found := range wantIDs {
		if !found {
			t.Errorf("builtin catalog missing expected distribution %q", id)
		}
	}
}

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func sha512Hex(b []byte) string {
	sum := sha512.Sum512(b)
	return hex.EncodeToString(sum[:])
}

func TestDownloaderSnapshotMultiFileAndSHA512(t *testing.T) {
	kernelPayload := []byte("debian-kernel-payload")
	initrdPayload := []byte("debian-initrd-payload")
	cloudRawPayload := []byte("debian-genericcloud-raw-payload")
	fedoraWSLPayload := []byte("fedora-wsl-base-payload")

	var sumsFetches atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/images/SHA256SUMS":
			sumsFetches.Add(1)
			fmt.Fprintf(w, "%s  ./netboot/debian-installer/amd64/linux\n", sha256Hex(kernelPayload))
			fmt.Fprintf(w, "%s  ./netboot/debian-installer/amd64/initrd.gz\n", sha256Hex(initrdPayload))
		case "/images/SHA512SUMS":
			fmt.Fprintf(w, "%s  debian-13-genericcloud-amd64.raw\n", sha512Hex(cloudRawPayload))
		case "/images/FEDORA-CHECKSUM":
			fmt.Fprintf(w, "# Fedora checksum\nSHA256 (Fedora-WSL-Base.wsl) = %s\n", strings.ToUpper(sha256Hex(fedoraWSLPayload)))
		case "/images/linux":
			_, _ = w.Write(kernelPayload)
		case "/images/initrd.gz":
			_, _ = w.Write(initrdPayload)
		case "/images/debian-13-genericcloud-amd64.raw":
			_, _ = w.Write(cloudRawPayload)
		case "/images/Fedora-WSL-Base.wsl":
			_, _ = w.Write(fedoraWSLPayload)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	dataRoot := t.TempDir()
	dl := &Downloader{DataRoot: dataRoot, Client: srv.Client()}

	// 1. Multi-file direct-boot set fetches SHA256SUMS ONCE for both kernel + initrd.
	paths, err := dl.DownloadAssets(context.Background(), "debian", []OfficialAsset{
		{
			ID:            "debian-kernel",
			Filename:      "linux",
			URL:           srv.URL + "/images/linux",
			ChecksumURL:   srv.URL + "/images/SHA256SUMS",
			ChecksumEntry: "./netboot/debian-installer/amd64/linux",
			Arch:          "amd64",
			BootMode:      BootModeLinuxDirect,
		},
		{
			ID:            "debian-initrd",
			Filename:      "initrd.gz",
			URL:           srv.URL + "/images/initrd.gz",
			ChecksumURL:   srv.URL + "/images/SHA256SUMS",
			ChecksumEntry: "./netboot/debian-installer/amd64/initrd.gz",
			Arch:          "amd64",
			BootMode:      BootModeLinuxDirect,
		},
	}, nil)
	if err != nil {
		t.Fatalf("DownloadAssets debian: %v", err)
	}
	if len(paths) != 2 {
		t.Fatalf("len(paths) = %d, want 2", len(paths))
	}
	if got := sumsFetches.Load(); got != 1 {
		t.Fatalf("SHA256SUMS fetched %d times, want 1 snapshot per download session", got)
	}
	if raw, _ := os.ReadFile(paths[0]); string(raw) != string(kernelPayload) {
		t.Fatalf("kernel mismatch: %q", string(raw))
	}
	if raw, _ := os.ReadFile(paths[1]); string(raw) != string(initrdPayload) {
		t.Fatalf("initrd mismatch: %q", string(raw))
	}

	// 2. SHA-512 cloud-image verification (Debian cloud SHA512SUMS).
	cloudPath, err := dl.DownloadAsset(context.Background(), "debian", OfficialAsset{
		ID:           "debian-cloud-raw",
		Filename:     "debian-13-genericcloud-amd64.raw",
		URL:          srv.URL + "/images/debian-13-genericcloud-amd64.raw",
		ChecksumURL:  srv.URL + "/images/SHA512SUMS",
		ChecksumAlgo: ChecksumAlgoSHA512,
		Arch:         "amd64",
		BootMode:     BootModeCloudImage,
	}, nil)
	if err != nil {
		t.Fatalf("DownloadAsset SHA-512 cloud image: %v", err)
	}
	if raw, _ := os.ReadFile(cloudPath); string(raw) != string(cloudRawPayload) {
		t.Fatalf("cloud raw mismatch: %q", string(raw))
	}

	// 3. BSD / Fedora CHECKSUM format.
	fedoraPath, err := dl.DownloadAsset(context.Background(), "fedora", OfficialAsset{
		ID:          "fedora-wsl",
		Filename:    "Fedora-WSL-Base.wsl",
		URL:         srv.URL + "/images/Fedora-WSL-Base.wsl",
		ChecksumURL: srv.URL + "/images/FEDORA-CHECKSUM",
		Arch:        "amd64",
		BootMode:    BootModeWSLRootFS,
	}, nil)
	if err != nil {
		t.Fatalf("DownloadAsset fedora: %v", err)
	}
	if raw, _ := os.ReadFile(fedoraPath); string(raw) != string(fedoraWSLPayload) {
		t.Fatalf("fedora mismatch: %q", string(raw))
	}
}

func TestResolveAlpineLatestYAML(t *testing.T) {
	wantSHA := sha256Hex([]byte("alpine-rootfs"))
	yamlDoc := fmt.Sprintf(`---
-
  title: "Mini root filesystem"
  version: 3.25.1
  flavor: alpine-minirootfs
  file: alpine-minirootfs-3.25.1-x86_64.tar.gz
  sha256: %s
`, wantSHA)
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/alpine/latest-stable/releases/x86_64/latest-releases.yaml" {
			_, _ = w.Write([]byte(yamlDoc))
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	dl := &Downloader{DataRoot: t.TempDir(), Client: srv.Client()}
	asset, err := dl.ResolveAlpineLatest(context.Background(), srv.URL+"/alpine/latest-stable/releases/x86_64/latest-releases.yaml", "alpine-minirootfs")
	if err != nil {
		t.Fatalf("ResolveAlpineLatest: %v", err)
	}
	if asset.Filename != "alpine-minirootfs-3.25.1-x86_64.tar.gz" || asset.SHA256 != wantSHA || asset.BootMode != BootModeWSLRootFS {
		t.Fatalf("unexpected resolved asset: %+v", asset)
	}
}

func TestDownloaderRejectsChecksumMismatch(t *testing.T) {
	payload := []byte("tampered-rootfs-bytes")
	wrongSum := sha256Hex([]byte("expected-original-bytes"))

	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(payload)
	}))
	defer srv.Close()

	dataRoot := t.TempDir()
	dl := &Downloader{DataRoot: dataRoot, Client: srv.Client()}

	_, err := dl.DownloadAsset(context.Background(), "ubuntu", OfficialAsset{
		ID:       "ubuntu-rootfs",
		Filename: "ubuntu.tar.gz",
		URL:      srv.URL + "/ubuntu.tar.gz",
		SHA256:   wrongSum,
		Arch:     "amd64",
		BootMode: BootModeWSLRootFS,
	}, nil)
	if err == nil {
		t.Fatal("expected SHA-256 mismatch error, got nil")
	}
	finalPath := filepath.Join(dataRoot, "images", "ubuntu", "ubuntu.tar.gz")
	if _, statErr := os.Stat(finalPath); !os.IsNotExist(statErr) {
		t.Fatalf("corrupted file must not be committed to %s", finalPath)
	}
}

func TestDownloaderRejectsNonHTTPSAndUnsafeRedirects(t *testing.T) {
	dataRoot := t.TempDir()

	plainSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("insecure"))
	}))
	defer plainSrv.Close()

	dl := &Downloader{DataRoot: dataRoot, Client: plainSrv.Client()}
	_, err := dl.DownloadAsset(context.Background(), "alpine", OfficialAsset{
		Filename: "alpine.tar.gz",
		URL:      plainSrv.URL + "/alpine.tar.gz",
		SHA256:   sha256Hex([]byte("insecure")),
		Arch:     "amd64",
		BootMode: BootModeWSLRootFS,
	}, nil)
	if err == nil || !strings.Contains(err.Error(), "HTTPS") {
		t.Fatalf("expected HTTPS rejection for plain HTTP URL, got %v", err)
	}

	downgradeSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, plainSrv.URL+"/alpine.tar.gz", http.StatusFound)
	}))
	defer downgradeSrv.Close()

	dlTLS := &Downloader{DataRoot: dataRoot, Client: downgradeSrv.Client()}
	_, err = dlTLS.DownloadAsset(context.Background(), "alpine", OfficialAsset{
		Filename: "alpine.tar.gz",
		URL:      downgradeSrv.URL + "/alpine.tar.gz",
		SHA256:   sha256Hex([]byte("insecure")),
		Arch:     "amd64",
		BootMode: BootModeWSLRootFS,
	}, nil)
	if err == nil || !strings.Contains(err.Error(), "non-HTTPS") {
		t.Fatalf("expected redirect downgrade rejection, got %v", err)
	}

	otherHostSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "https://evil.example.invalid/alpine.tar.gz", http.StatusFound)
	}))
	defer otherHostSrv.Close()

	dlHost := &Downloader{DataRoot: dataRoot, Client: otherHostSrv.Client()}
	_, err = dlHost.DownloadAsset(context.Background(), "alpine", OfficialAsset{
		Filename: "alpine.tar.gz",
		URL:      otherHostSrv.URL + "/alpine.tar.gz",
		SHA256:   sha256Hex([]byte("x")),
		Arch:     "amd64",
		BootMode: BootModeWSLRootFS,
	}, nil)
	if err == nil || !strings.Contains(err.Error(), "not an approved official upstream host") {
		t.Fatalf("expected cross-host redirect rejection, got %v", err)
	}

	payload := []byte("redirected-same-host-ok")
	sameHostSrv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/start" {
			http.Redirect(w, r, "/final", http.StatusFound)
			return
		}
		_, _ = w.Write(payload)
	}))
	defer sameHostSrv.Close()

	u, _ := url.Parse(sameHostSrv.URL)
	dlSame := &Downloader{DataRoot: dataRoot, Client: sameHostSrv.Client()}
	got, err := dlSame.DownloadAsset(context.Background(), "alpine", OfficialAsset{
		Filename:     "alpine.tar.gz",
		URL:          sameHostSrv.URL + "/start",
		SHA256:       sha256Hex(payload),
		AllowedHosts: []string{u.Hostname()},
		Arch:         "amd64",
		BootMode:     BootModeWSLRootFS,
	}, nil)
	if err != nil {
		t.Fatalf("expected same-host HTTPS redirect to succeed, got %v", err)
	}
	if raw, _ := os.ReadFile(got); string(raw) != string(payload) {
		t.Fatalf("downloaded payload mismatch: %q", string(raw))
	}
}

func TestTargetPathRejectsTraversal(t *testing.T) {
	dl := &Downloader{DataRoot: t.TempDir()}
	for _, tc := range []struct {
		distro string
		file   string
	}{
		{"../escape", "a.tar.gz"},
		{"ubuntu", "../evil.tar.gz"},
		{"ubuntu", "sub/file.tar.gz"},
		{"", "a.tar.gz"},
		{"ubuntu", ""},
	} {
		if _, err := dl.TargetPath(tc.distro, OfficialAsset{Filename: tc.file}); err == nil {
			t.Errorf("TargetPath(%q, %q) unexpectedly succeeded", tc.distro, tc.file)
		}
	}
}

func TestParseAlpineLatestYAMLCapitalizedKeys(t *testing.T) {
	// Real dl-cdn.alpinelinux.org latest-releases.yaml uses capitalized keys.
	sample := `---
-
  Arch: x86_64
  Branch: v3.21
  Flavor: alpine-minirootfs
  File: alpine-minirootfs-3.21.3-x86_64.tar.gz
  Version: 3.21.3
  SHA256: 0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef
`
	file, sha, ver, err := parseAlpineLatestYAML(strings.NewReader(sample), "alpine-minirootfs")
	if err != nil {
		t.Fatalf("parseAlpineLatestYAML: %v", err)
	}
	if file != "alpine-minirootfs-3.21.3-x86_64.tar.gz" || ver != "3.21.3" || len(sha) != 64 {
		t.Fatalf("unexpected parsed alpine release: file=%q ver=%q sha=%q", file, ver, sha)
	}
}
