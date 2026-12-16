package goldengate

import (
	"bufio"
	"context"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/Nwflower/reims-go/internal/macos/opencore"
)

const minimalSamplePlist = `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>#WARNING - 1</key><string>sample</string>
	<key>ACPI</key><dict><key>Add</key><array/></dict>
	<key>Booter</key><dict><key>Quirks</key><dict/></dict>
	<key>DeviceProperties</key><dict><key>Add</key><dict/><key>Delete</key><dict/></dict>
	<key>Kernel</key><dict><key>Emulate</key><dict/><key>Quirks</key><dict/><key>Add</key><array/><key>Patch</key><array/></dict>
	<key>Misc</key><dict><key>Boot</key><dict/><key>Debug</key><dict/><key>Security</key><dict/><key>Serial</key><dict/></dict>
	<key>NVRAM</key><dict><key>Add</key><dict/><key>Delete</key><dict/></dict>
	<key>PlatformInfo</key><dict><key>Generic</key><dict/></dict>
	<key>UEFI</key><dict><key>APFS</key><dict/><key>Drivers</key><array/><key>Output</key><dict/><key>Quirks</key><dict/></dict>
</dict>
</plist>`

func makePPM(w, h int, fill func(x, y int) (r, g, b byte)) []byte {
	hdr := []byte(fmt.Sprintf("P6\n%d %d\n255\n", w, h))
	px := make([]byte, w*h*3)
	for y := range h {
		for x := range w {
			r, g, b := fill(x, y)
			off := (y*w + x) * 3
			px[off], px[off+1], px[off+2] = r, g, b
		}
	}
	return append(hdr, px...)
}

func TestPPMHasRecoveryMenubar(t *testing.T) {
	black := makePPM(800, 600, func(_, _ int) (byte, byte, byte) { return 0, 0, 0 })
	if _, _, ready := ppmHasRecoveryMenubar(black); ready {
		t.Fatal("black screen falsely detected as Recovery GUI")
	}

	light := makePPM(1280, 800, func(_, y int) (byte, byte, byte) {
		if y < 24 {
			return 230, 230, 230
		}
		return 60, 60, 60
	})
	if w, h, ready := ppmHasRecoveryMenubar(light); !ready || w != 1280 || h != 800 {
		t.Fatalf("light Recovery screen not detected: w=%d h=%d ready=%v", w, h, ready)
	}

	darkTahoe := makePPM(1280, 800, func(x, y int) (byte, byte, byte) {
		if y >= 8 && y < 22 {
			if x >= 20 && x < 100 && y >= 10 && y < 18 {
				return 220, 220, 220
			}
			return 40, 40, 40
		}
		return 20, 20, 20
	})
	if _, _, ready := ppmHasRecoveryMenubar(darkTahoe); !ready {
		t.Fatal("dark Tahoe Recovery screen not detected")
	}
}

func TestBuildRecoveryAndFinalGoldenGatePlist(t *testing.T) {
	rec, err := buildRecoveryConfigPlist([]byte(minimalSamplePlist))
	if err != nil {
		t.Fatalf("buildRecoveryConfigPlist: %v", err)
	}
	if lang, ok := opencore.ReadPrevLang(rec); !ok || lang != "en:252" {
		t.Fatalf("ReadPrevLang(recovery) = (%q, %v), want en:252", lang, ok)
	}
	if strings.Contains(string(rec), "#WARNING") {
		t.Fatal("expected #WARNING keys to be removed")
	}

	tmp := t.TempDir()
	kextsDir := filepath.Join(tmp, "Kexts")
	drvDir := filepath.Join(tmp, "Drivers")
	for _, k := range []string{"Lilu.kext", "VirtualSMC.kext", "RgfxPointerFix.kext"} {
		if err := os.MkdirAll(filepath.Join(kextsDir, k), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	_ = os.MkdirAll(drvDir, 0o755)
	_ = os.WriteFile(filepath.Join(drvDir, "apfs.efi"), []byte("apfs"), 0o644)

	fin, err := buildFinalGoldenGatePlist([]byte(minimalSamplePlist), kextsDir, drvDir, nil, "3c:22:fb:11:22:33", "1920x1080")
	if err != nil {
		t.Fatalf("buildFinalGoldenGatePlist: %v", err)
	}
	finStr := string(fin)
	for _, want := range []string{
		"Lilu.kext", "VirtualSMC.kext", "RgfxPointerFix.kext", "apfs.efi", "1920x1080", "iMac20,1", "-lilubetaall",
		"Reims Apple Account compatibility counter",
		"Reims Apple Account virtual-machine query",
		"<key>ShowPicker</key>\n\t\t\t<false/>",
	} {
		if !strings.Contains(finStr, want) {
			t.Fatalf("final plist missing %q", want)
		}
	}
	for _, forbid := range []string{"serial=3", "debug=0x108", "-v keepsyms=1"} {
		if strings.Contains(finStr, forbid) {
			t.Fatalf("final plist must not enable synchronous debug boot-arg %q", forbid)
		}
	}
}

func TestChooseIPSWWorkDir(t *testing.T) {
	vmDir := filepath.Join(t.TempDir(), "macos-golden-gate-2")
	sameTemp := filepath.Join(t.TempDir(), "temp")

	// Unknown free space (0) defaults to in-folder .build-tmp without error.
	w, split, err := chooseIPSWWorkDir(vmDir, []string{sameTemp}, func(string) float64 { return 0 })
	if err != nil || split || w != filepath.Join(vmDir, ".build-tmp") {
		t.Fatalf("unknown free space: got (%q, %v, %v)", w, split, err)
	}

	// Plenty of free space on target volume keeps .build-tmp next to the VM.
	w, split, err = chooseIPSWWorkDir(vmDir, []string{sameTemp}, func(string) float64 { return 140 })
	if err != nil || split || w != filepath.Join(vmDir, ".build-tmp") {
		t.Fatalf("140 GB free: got (%q, %v, %v)", w, split, err)
	}

	// Below target disk floor (< 55 GB) always fails.
	if _, _, err := chooseIPSWWorkDir(vmDir, []string{sameTemp}, func(string) float64 { return 40 }); err == nil {
		t.Fatal("expected error when target has < 55 GB free")
	}

	// Same volume with 100 GB (< 125 GB) cannot hold both work + target disks.
	if _, _, err := chooseIPSWWorkDir(vmDir, []string{sameTemp}, func(string) float64 { return 100 }); err == nil {
		t.Fatal("expected error when single volume has only 100 GB free")
	}

	if runtime.GOOS == "windows" {
		// Split across F: (99 GB) + C:\Temp (260 GB) succeeds.
		freeByVol := map[string]float64{"F:": 99.3, "C:": 260.0, "D:": 80.0}
		lookup := func(p string) float64 { return freeByVol[strings.ToUpper(filepath.VolumeName(p))] }

		w, split, err = chooseIPSWWorkDir(`F:\macos-golden-gate-2`, []string{`D:\tmp`, `C:\Temp`}, lookup)
		if err != nil || !split || w != `C:\Temp\reims-gg-build-macos-golden-gate-2` {
			t.Fatalf("split drive build: got (%q, %v, %v)", w, split, err)
		}

		// Split fails cleanly when alternate temp drive lacks 95 GB.
		if _, _, err := chooseIPSWWorkDir(`F:\macos-golden-gate-2`, []string{`D:\tmp`}, lookup); err == nil {
			t.Fatal("expected error when alternate temp volume has only 80 GB free")
		}
	}
}

func TestRecoveryBuildVCPUs(t *testing.T) {
	cases := []struct{ host, want int }{
		{2, 4},
		{4, 4},
		{8, 4},
		{12, 6},
		{16, 8},
		{32, 8},
	}
	for _, tc := range cases {
		if got := recoveryBuildVCPUs(tc.host); got != tc.want {
			t.Fatalf("recoveryBuildVCPUs(%d) = %d, want %d", tc.host, got, tc.want)
		}
	}
}

func TestWaitIPSWBuildCompletionDetectsIOError(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			c, err := ln.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				_, _ = conn.Write([]byte(`{"QMP":{"version":{"qemu":{"major":9}}}}` + "\n"))
				sc := bufio.NewScanner(conn)
				for sc.Scan() {
					line := sc.Text()
					if strings.Contains(line, "qmp_capabilities") {
						_, _ = conn.Write([]byte(`{"return":{}}` + "\n"))
					} else if strings.Contains(line, "query-status") {
						_, _ = conn.Write([]byte(`{"return":{"status":"io-error","running":false}}` + "\n"))
					}
				}
			}(c)
		}
	}()

	orig := qmpBuildPollInterval
	qmpBuildPollInterval = 25 * time.Millisecond
	t.Cleanup(func() { qmpBuildPollInterval = orig })

	srv := &ipswBridgeServer{
		uploadCh: make(chan struct{}),
		failCh:   make(chan string, 1),
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	err = waitIPSWBuildCompletion(ctx, ln.Addr().(*net.TCPAddr).Port, `F:\vm`, `C:\Temp\work`, srv, make(chan error, 1))
	if err == nil || !strings.Contains(err.Error(), "disk I/O error") {
		t.Fatalf("expected disk I/O error abort, got: %v", err)
	}
}

func TestKernelPatchValidationRejectsMalformedInputs(t *testing.T) {
	if _, err := parseKernelPatchesJSON([]byte(`{not-json`)); err == nil {
		t.Fatal("expected error for malformed kernel-patches.json")
	}
	badCases := []struct {
		name  string
		patch ggKernelPatchJSON
	}{
		{"empty find", ggKernelPatchJSON{Enabled: true, Find: "", Replace: "90"}},
		{"invalid find hex", ggKernelPatchJSON{Enabled: true, Find: "zzzz", Replace: "9090"}},
		{"invalid replace hex", ggKernelPatchJSON{Enabled: true, Find: "9090", Replace: "zz"}},
		{"mismatched replace len", ggKernelPatchJSON{Enabled: true, Find: "9090", Replace: "90"}},
		{"mismatched mask len", ggKernelPatchJSON{Enabled: true, Find: "9090", Replace: "c3c3", Mask: "ff"}},
		{"mismatched replace mask len", ggKernelPatchJSON{Enabled: true, Find: "9090", Replace: "c3c3", ReplaceMask: "ff"}},
	}
	tmp := t.TempDir()
	for _, tc := range badCases {
		if _, err := buildFinalGoldenGatePlist([]byte(minimalSamplePlist), tmp, tmp, []ggKernelPatchJSON{tc.patch}, "3c:22:fb:11:22:33", "1920x1080"); err == nil {
			t.Fatalf("case %q: expected error, got nil", tc.name)
		}
	}
	good := ggKernelPatchJSON{
		Arch:       "x86_64",
		Comment:    "Valid patch",
		Enabled:    true,
		Find:       "9090",
		Replace:    "c3c3",
		Mask:       "ffff",
		Identifier: "kernel",
	}
	if _, err := buildFinalGoldenGatePlist([]byte(minimalSamplePlist), tmp, tmp, []ggKernelPatchJSON{good}, "3c:22:fb:11:22:33", "1920x1080"); err != nil {
		t.Fatalf("valid patch unexpectedly failed: %v", err)
	}
}
