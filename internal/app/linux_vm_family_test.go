package app

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/driver"
)

func TestLinuxVMGuestFamily(t *testing.T) {
	cases := []struct {
		name string
		conf linuxVMConfig
		want string
	}{
		{"WindowsXP", linuxVMConfig{Image: "local-iso", ISO: "/iso/FirPE-V1.9.2.iso", DiskController: "ide"}, driver.GuestFamilyWindows},
		{"Windows7", linuxVMConfig{Image: "local-iso", ISO: "/iso/FirPE-V1.9.2.iso"}, driver.GuestFamilyWindows},
		{"win11", linuxVMConfig{Image: "win11-25h2-zh-cn-x64"}, driver.GuestFamilyWindows},
		{"win-custom", linuxVMConfig{Image: "local-iso", ISO: "/iso/win10.iso"}, driver.GuestFamilyWindows},
		{"linux", linuxVMConfig{Image: "local-iso", ISO: "/iso/trim-0.8.47-823.iso"}, driver.GuestFamilyLinux},
		{"linux-usb", linuxVMConfig{RawDisk: "/dev/sdb"}, driver.GuestFamilyLinux},
		{"ventoy", linuxVMConfig{RawDisk: "/dev/sdc"}, driver.GuestFamilyLinux},
	}
	for _, tc := range cases {
		if got := linuxVMGuestFamily(tc.name, tc.conf); got != tc.want {
			t.Errorf("%s: family = %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestUnifiedVMGuestFamilyFromDir(t *testing.T) {
	dir := t.TempDir()
	marker := filepath.Join(dir, "linux-vm.json")
	if err := os.WriteFile(marker, []byte(`{"image":"local-iso","iso":"/iso/FirPE.iso","disk_controller":"ide"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := unifiedVMGuestFamily(dir); got != driver.GuestFamilyWindows {
		t.Errorf("windows marker family = %q, want %q", got, driver.GuestFamilyWindows)
	}
	if got := unifiedVMGuestFamily(filepath.Join(dir, "missing")); got != "" {
		t.Errorf("missing marker family = %q, want empty", got)
	}
}

func TestAndroidX86ImagesInUnifiedCatalog(t *testing.T) {
	seen := make(map[string]bool)
	androidCount := 0
	for _, image := range builtinUnifiedImages() {
		if seen[image.ID] {
			t.Fatalf("duplicate image id: %s", image.ID)
		}
		seen[image.ID] = true
		if image.Family != "android" {
			continue
		}
		androidCount++
		if !strings.HasPrefix(image.URL, "https://") {
			t.Errorf("%s: bad URL %q", image.ID, image.URL)
		}
		if len(linuxImageURLs(image)) < 2 {
			t.Errorf("%s: expected a fallback download URL", image.ID)
		}
		if got := linuxISODir(config.Config{DataRoot: "/data"}, image); got != "/data/downloads/android" {
			t.Errorf("%s: ISO dir = %q, want /data/downloads/android", image.ID, got)
		}
	}
	if androidCount == 0 {
		t.Fatal("Android-x86 images missing from unified catalog")
	}
	if _, ok := linuxImageByID("android-x86-9.0-r2-x64"); !ok {
		t.Fatal("Android-x86 64-bit image missing")
	}
	phoenix, ok := linuxImageByID("phoenix-os-3.6.1-x64")
	if !ok {
		t.Fatal("Phoenix OS image missing from unified catalog")
	}
	if phoenix.Family != "android" || phoenix.Arch != "x86_64" ||
		phoenix.Filename != "PhoenixOSInstaller_v3.6.1.564_x64.iso" {
		t.Errorf("Phoenix OS catalog entry unexpected: %+v", phoenix)
	}
	if len(linuxImageURLs(phoenix)) < 3 {
		t.Errorf("Phoenix OS expected primary and fallback download URLs, got %v", linuxImageURLs(phoenix))
	}
	if got := linuxOSFromImageID(phoenix.ID, ""); got.ID != "phoenix" {
		t.Errorf("Phoenix OS detected OSID = %q, want phoenix", got.ID)
	}
	if got := linuxOSFromImageID("android-x86-9.0-r2-x64", ""); got.ID != "android" {
		t.Errorf("Android-x86 detected OSID = %q, want android", got.ID)
	}
}

func TestIOSImagesInUnifiedCatalog(t *testing.T) {
	iosCount := 0
	for _, image := range builtinUnifiedImages() {
		if image.Family != "ios" {
			continue
		}
		iosCount++
		if !strings.HasPrefix(image.URL, "https://updates.cdn-apple.com/") {
			t.Errorf("%s: iOS image URL should point to Apple CDN, got %q", image.ID, image.URL)
		}
		if !strings.HasSuffix(image.Filename, ".ipsw") {
			t.Errorf("%s: iOS image filename should be .ipsw, got %q", image.ID, image.Filename)
		}
		if got := linuxISODir(config.Config{DataRoot: "/data"}, image); got != "/data/downloads/ios" {
			t.Errorf("%s: ISO dir = %q, want /data/downloads/ios", image.ID, got)
		}
	}
	if iosCount == 0 {
		t.Fatal("iOS images missing from unified catalog")
	}
	if _, ok := linuxImageByID("ios-iphone16-18.5-restore"); !ok {
		t.Fatal("iPhone 16 iOS image missing")
	}
}

func TestLinuxVMFamilyDirectoryIsolation(t *testing.T) {
	cfg := config.Config{DataRoot: t.TempDir()}
	base := filepath.Join(cfg.XDGDataDir(), "reims-ctl", "vms")
	iosDir := linuxVMDirFor(cfg, "ios", "phone")
	winDir := linuxVMDirFor(cfg, "windows", "win11")
	linuxDir := linuxVMDirFor(cfg, "linux", "debian")
	if iosDir != filepath.Join(base, "ios", "phone") {
		t.Errorf("iOS dir = %q, want %q", iosDir, filepath.Join(base, "ios", "phone"))
	}
	if winDir != filepath.Join(base, "windows", "win11") {
		t.Errorf("Windows dir = %q, want %q", winDir, filepath.Join(base, "windows", "win11"))
	}
	if linuxDir != filepath.Join(base, "debian") {
		t.Errorf("Linux dir = %q, want legacy flat %q", linuxDir, filepath.Join(base, "debian"))
	}
	for _, dir := range []string{iosDir, winDir, linuxDir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "linux-vm.json"), []byte(`{}`), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct{ name, want string }{
		{"phone", iosDir}, {"win11", winDir}, {"debian", linuxDir},
	} {
		if got := findLinuxVMDir(cfg, tc.name); got != tc.want {
			t.Errorf("findLinuxVMDir(%q) = %q, want %q", tc.name, got, tc.want)
		}
	}
	if got := findLinuxVMDir(cfg, "missing"); got != "" {
		t.Errorf("findLinuxVMDir(missing) = %q, want empty", got)
	}
}

func TestAndroidX86DriverFreeHardware(t *testing.T) {
	cases := []struct {
		name       string
		conf       linuxVMConfig
		driverFree bool
		legacyPC   bool
	}{
		{"android64", linuxVMConfig{Image: "android-x86-9.0-r2-x64"}, true, true},
		{"android32", linuxVMConfig{Image: "android-x86-9.0-r2-x86"}, true, true},
		{"android-local", linuxVMConfig{Image: "local-iso", ISO: "/iso/android-x86_64-9.0-r2.iso"}, true, true},
		{"phoenix", linuxVMConfig{Image: "phoenix-os-3.6.1-x64"}, true, true},
		{"phoenix-local", linuxVMConfig{Image: "local-iso", ISO: "/iso/PhoenixOSInstaller_v3.6.1.564_x64.iso"}, true, true},
		{"win11", linuxVMConfig{Image: "win11-25h2-zh-cn-x64"}, true, false},
		{"linux", linuxVMConfig{Image: "debian-13.8.0-netinst-amd64"}, false, false},
	}
	for _, tc := range cases {
		if got := linuxVMDriverFreeGuest(tc.name, tc.conf); got != tc.driverFree {
			t.Errorf("%s: driverFree = %v, want %v", tc.name, got, tc.driverFree)
		}
		if got := linuxVMLegacyPCGuest(tc.name, tc.conf); got != tc.legacyPC {
			t.Errorf("%s: legacyPC = %v, want %v", tc.name, got, tc.legacyPC)
		}
	}
	if got := linuxVMGuestFamily("android64", linuxVMConfig{Image: "android-x86-9.0-r2-x64"}); got != driver.GuestFamilyAndroid {
		t.Errorf("Android guest family = %q, want %q", got, driver.GuestFamilyAndroid)
	}
	if got := linuxVMGuestFamily("phoenix", linuxVMConfig{Image: "phoenix-os-3.6.1-x64"}); got != driver.GuestFamilyAndroid {
		t.Errorf("Phoenix OS guest family = %q, want %q", got, driver.GuestFamilyAndroid)
	}
	if got := linuxVMGuestFamily("phoenix-local", linuxVMConfig{Image: "local-iso", ISO: "/iso/PhoenixOSInstaller_v3.6.1.564_x64.iso"}); got != driver.GuestFamilyAndroid {
		t.Errorf("Phoenix OS local ISO guest family = %q, want %q", got, driver.GuestFamilyAndroid)
	}
	if got := linuxVMGuestFamily("ios-iphone", linuxVMConfig{Image: "ios-iphone16-18.5-restore"}); got != driver.GuestFamilyIOS {
		t.Errorf("iOS guest family = %q, want %q", got, driver.GuestFamilyIOS)
	}
	if !linuxVMIsIOSGuest("ios-iphone", linuxVMConfig{Image: "ios-iphone16-18.5-restore"}) {
		t.Errorf("linuxVMIsIOSGuest = false, want true for iOS image")
	}
}

func TestLinuxVMExtraCDArgs(t *testing.T) {
	dir := t.TempDir()
	iso := filepath.Join(dir, "win11-install.iso")
	if err := os.WriteFile(iso, []byte("iso-bytes"), 0o644); err != nil {
		t.Fatal(err)
	}
	args := linuxVMExtraCDArgs("pe-vm", linuxVMConfig{
		Image: "local-iso", ISO: filepath.Join(dir, "FirPE.iso"), ExtraISO: iso,
	})
	want := []string{
		"-drive", "id=cd1,if=none,format=raw,readonly=on,media=cdrom,file=" + iso,
		"-device", "ide-cd,bus=ide.1,unit=1,drive=cd1",
	}
	if strings.Join(args, " ") != strings.Join(want, " ") {
		t.Errorf("extra CD args = %v, want %v", args, want)
	}
	// Still attached after the primary ISO is ejected (installed=true).
	if got := linuxVMExtraCDArgs("pe-vm", linuxVMConfig{Image: "local-iso", ExtraISO: iso, Installed: true}); len(got) != 4 {
		t.Errorf("installed VM extra CD args = %v, want 4 elements", got)
	}
	// iOS has no IDE bus.
	if got := linuxVMExtraCDArgs("ios-vm", linuxVMConfig{Image: "ios-iphone16-18.5-restore", ExtraISO: iso}); len(got) != 0 {
		t.Errorf("iOS extra CD args = %v, want empty", got)
	}
	// Missing or empty ISO must not break the boot arguments.
	if got := linuxVMExtraCDArgs("pe-vm", linuxVMConfig{ExtraISO: filepath.Join(dir, "missing.iso")}); len(got) != 0 {
		t.Errorf("missing ISO extra CD args = %v, want empty", got)
	}
	if got := linuxVMExtraCDArgs("pe-vm", linuxVMConfig{}); len(got) != 0 {
		t.Errorf("empty extra ISO args = %v, want empty", got)
	}
}
