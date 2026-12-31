package reims

import (
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Nwflower/reims-go/internal/host"
	"github.com/Nwflower/reims-go/internal/i18n"
	"github.com/Nwflower/reims-go/pkg/helpprobe"
)

const (
	fileRepository = "C:/Windows/System32/DriverStore/FileRepository/"
	intelOldICD    = fileRepository + "iigd_dch.inf_amd64_010a7b33a54cb65d/igvk64.json"
	intelNewICD    = fileRepository + "iigd_dch.inf_amd64_413e993a06fd9302/igvk64.json"
	nvidiaNewICD   = fileRepository + "nv_dispig.inf_amd64_b45678ef/Vulkan/nv-vk64.json"
)

func TestResolveStaleDriverStoreICD(t *testing.T) {
	intel := host.GPUInfo{Kind: host.GPUIntegrated, VulkanICD: intelNewICD, VulkanVersion: "1.4.0", Compat: host.GPUCompatSupported}
	nvidia := host.GPUInfo{Kind: host.GPUDiscrete, VulkanICD: nvidiaNewICD, VulkanVersion: "1.4.0", Compat: host.GPUCompatSupported}
	amd := host.GPUInfo{Kind: host.GPUDiscrete, VulkanICD: fileRepository + "u0406575.inf_amd64_9abc5678/amd-vulkan64.json", VulkanVersion: "1.3.0", Compat: host.GPUCompatWarn}
	mixed := intel
	mixed.VulkanICD = "c:/WINDOWS\\System32/DRIVERSTORE\\FileRepository/IIGD_DCH.INF_AMD64_413E993A06FD9302\\IGVK64.JSON"
	secondIntel := intel
	secondIntel.VulkanICD = fileRepository + "iigd_dch.inf_amd64_1234567890abcdef/igvk64.json"
	unprobed := intel
	unprobed.VulkanVersion = ""
	unprobed.Compat = host.GPUCompatUnknown
	warnUnprobed := amd
	warnUnprobed.VulkanVersion = ""
	unsupported := intel
	unsupported.Compat = host.GPUCompatUnsupported
	virtual := intel
	virtual.Kind = host.GPUVirtual
	differentINF := intel
	differentINF.VulkanICD = fileRepository + "iigd_other.inf_amd64_413e993a06fd9302/igvk64.json"

	for _, tc := range []struct {
		name      string
		oldPath   string
		gpus      []host.GPUInfo
		wantPath  string
		ambiguous bool
	}{
		{name: "Intel Arc B390", oldPath: intelOldICD, gpus: []host.GPUInfo{intel}, wantPath: intelNewICD},
		{name: "NVIDIA nested manifest", oldPath: fileRepository + "nv_dispig.inf_amd64_a12345cd/Vulkan/nv-vk64.json", gpus: []host.GPUInfo{nvidia}, wantPath: nvidiaNewICD},
		{name: "AMD warning grade", oldPath: fileRepository + "u0406575.inf_amd64_1234abcd/amd-vulkan64.json", gpus: []host.GPUInfo{amd}, wantPath: amd.VulkanICD},
		{name: "mixed case and separators", oldPath: strings.ReplaceAll(intelOldICD, "/", "\\"), gpus: []host.GPUInfo{mixed}, wantPath: mixed.VulkanICD},
		{name: "Intel and NVIDIA", oldPath: intelOldICD, gpus: []host.GPUInfo{nvidia, intel}, wantPath: intelNewICD},
		{name: "different vendor", oldPath: intelOldICD, gpus: []host.GPUInfo{nvidia}},
		{name: "manifest already current", oldPath: intel.VulkanICD, gpus: []host.GPUInfo{mixed}},
		{name: "same vendor multiple adapters", oldPath: intelOldICD, gpus: []host.GPUInfo{intel, secondIntel}, ambiguous: true},
		{name: "shared manifest", oldPath: intelOldICD, gpus: []host.GPUInfo{intel, intel}, ambiguous: true},
		{name: "unprobed also counts towards ambiguity", oldPath: intelOldICD, gpus: []host.GPUInfo{intel, unprobed}, ambiguous: true},
		{name: "only match unprobed", oldPath: intelOldICD, gpus: []host.GPUInfo{unprobed}},
		{name: "PCI-based warning without a probe", oldPath: fileRepository + "u0406575.inf_amd64_1234abcd/amd-vulkan64.json", gpus: []host.GPUInfo{warnUnprobed}},
		{name: "only match unsupported", oldPath: intelOldICD, gpus: []host.GPUInfo{unsupported}},
		{name: "ignore virtual adapter", oldPath: intelOldICD, gpus: []host.GPUInfo{virtual, intel}, wantPath: intelNewICD},
		{name: "different INF package", oldPath: intelOldICD, gpus: []host.GPUInfo{differentINF}},
		{name: "different repository", oldPath: "D" + intelOldICD[1:], gpus: []host.GPUInfo{intel}},
		{name: "different relative path", oldPath: fileRepository + "iigd_dch.inf_amd64_010a7b33a54cb65d/Vulkan/igvk64.json", gpus: []host.GPUInfo{intel}},
		{name: "invalid package hash", oldPath: fileRepository + "iigd_dch.inf_amd64_0123456g/igvk64.json", gpus: []host.GPUInfo{intel}},
		{name: "short package hash", oldPath: fileRepository + "iigd_dch.inf_amd64_0123456/igvk64.json", gpus: []host.GPUInfo{intel}},
		{name: "custom path", oldPath: "C:/custom/igvk64.json", gpus: []host.GPUInfo{intel}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, ambiguous := ResolveStaleDriverStoreICD(tc.oldPath, tc.gpus)
			if got != tc.wantPath || ambiguous != tc.ambiguous {
				t.Fatalf("ResolveStaleDriverStoreICD() = (%q, %v), want (%q, %v)", got, ambiguous, tc.wantPath, tc.ambiguous)
			}
		})
	}
}

func TestStartWithCompatStaleGPUICD(t *testing.T) {
	const name = "macOS test"
	const newPath = "C:/Windows/System32/DriverStore/FileRepository/iigd_dch.inf_amd64_413e993a06fd9302/ICD manifests/igvk64.json"
	const oldPath = "C:/Windows/System32/DriverStore/FileRepository/iigd_dch.inf_amd64_010a7b33a54cb65d/ICD manifests/igvk64.json"
	const customPath = "C:/custom/igvk64.JSON"
	const missingDriver = "reims-vgpu: MTLCreateSystemDefaultDevice: metal2vulkan-runtime refused it (vkCreateInstance failed: Unable to find a Vulkan driver); refused (rt-refused-vulkan), the first of its kind"
	const enumerationError = "reims-vgpu: MTLCreateSystemDefaultDevice: metal2vulkan-runtime refused it (vkEnumeratePhysicalDevices failed: Initialization of an object has failed); refused (rt-refused-vulkan), the first of its kind"
	intel := host.GPUInfo{Kind: host.GPUIntegrated, VulkanICD: newPath, VulkanVersion: "1.4.0", Compat: host.GPUCompatSupported}
	show := "show\t" + name
	start := "start\t" + name
	set := "set\t" + name + "\t--gpu\t" + newPath
	setAuto := "set\t" + name + "\t--gpu\tauto"
	rebound := "显卡 Vulkan ICD 路径已从 " + oldPath + " 更新为 " + newPath
	auto := "Vulkan 清单不可用（" + oldPath + "），已将显卡选择改为自动"
	autoCustom := "Switched GPU selection to Automatic because the Vulkan manifest is unavailable (" + customPath + ")"
	binary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}

	for _, tc := range []struct {
		name      string
		gpu       string
		graphics  string
		state     string
		statErr   error
		gpus      []host.GPUInfo
		fail      string
		startLog  string
		failAuto  bool
		twice     bool
		useStderr bool
		wantCalls []string
		wantStats []string
		wantProbe int
		wantNote  string
		wantExit  bool
	}{
		{name: "existing file", gpu: oldPath, wantCalls: []string{show, start}, wantStats: []string{oldPath}},
		{name: "old driver exists but cannot create Vulkan instance", gpu: oldPath, startLog: missingDriver, gpus: []host.GPUInfo{intel}, twice: true, wantCalls: []string{show, start, show, set, start, show, start}, wantStats: []string{oldPath, oldPath, newPath}, wantProbe: 1, wantNote: rebound},
		{name: "missing driver with ambiguous replacement", gpu: oldPath, startLog: missingDriver, gpus: []host.GPUInfo{intel, intel}, wantCalls: []string{show, start, show}, wantStats: []string{oldPath, oldPath}, wantProbe: 1, wantExit: true},
		{name: "missing driver with custom manifest", gpu: customPath, startLog: missingDriver, wantCalls: []string{show, start, show}, wantStats: []string{customPath, customPath}, wantExit: true},
		{name: "missing driver with current manifest", gpu: newPath, startLog: missingDriver, gpus: []host.GPUInfo{intel}, wantCalls: []string{show, start, show}, wantStats: []string{newPath, newPath}, wantProbe: 1, wantExit: true},
		{name: "unrelated Vulkan instance failure", gpu: oldPath, startLog: "vkCreateInstance failed: Out of host memory (rt-refused-vulkan)", wantCalls: []string{show, start}, wantStats: []string{oldPath}, wantExit: true},
		{name: "unrelated log without runtime refusal", gpu: oldPath, startLog: "vkCreateInstance failed: Unable to find a Vulkan driver", wantCalls: []string{show, start}, wantStats: []string{oldPath}, wantExit: true},
		{name: "old file still exists after driver update", gpu: oldPath, startLog: enumerationError, gpus: []host.GPUInfo{intel}, twice: true, wantCalls: []string{show, start, show, set, start, show, start}, wantStats: []string{oldPath, oldPath, newPath}, wantProbe: 1, wantNote: rebound},
		{name: "enumeration failed for current manifest", gpu: newPath, startLog: enumerationError, gpus: []host.GPUInfo{intel}, wantCalls: []string{show, start, show, setAuto, start}, wantStats: []string{newPath, newPath}, wantProbe: 1, wantNote: "Vulkan 清单不可用（" + newPath + "），已将显卡选择改为自动"},
		{name: "enumeration failed for custom manifest", gpu: customPath, startLog: enumerationError, wantCalls: []string{show, start, show, setAuto, start}, wantStats: []string{customPath, customPath}, wantNote: autoCustom},
		{name: "GPU unplugged with manifest still present", gpu: oldPath, startLog: enumerationError, twice: true, wantCalls: []string{show, start, show, setAuto, start, show, start}, wantStats: []string{oldPath, oldPath}, wantProbe: 1, wantNote: auto},
		{name: "no usable GPU even after switching to auto", gpu: oldPath, startLog: enumerationError, failAuto: true, wantCalls: []string{show, start, show, setAuto, start}, wantStats: []string{oldPath, oldPath}, wantProbe: 1, wantNote: auto, wantExit: true},
		{name: "Vulkan refusal outside device enumeration", gpu: oldPath, startLog: "reims-vgpu: vkCreateDevice failed (rt-refused-vulkan)", gpus: []host.GPUInfo{intel}, wantCalls: []string{show, start}, wantStats: []string{oldPath}, wantExit: true},
		{name: "auto", gpu: "automatic: the only GPU", wantCalls: []string{show, start}},
		{name: "GPU name", gpu: "Intel Arc B390", wantCalls: []string{show, start}},
		{name: "SVGA", gpu: oldPath, graphics: "VMware SVGA", wantCalls: []string{show, start}},
		{name: "running", gpu: oldPath, state: "running, pid 1234", wantCalls: []string{show, start}},
		{name: "show failure", gpu: oldPath, fail: "show", wantCalls: []string{show, start}},
		{name: "stat permission denied", gpu: oldPath, statErr: os.ErrPermission, wantCalls: []string{show, start}, wantStats: []string{oldPath}},
		{name: "rebind once across two starts", gpu: oldPath, statErr: os.ErrNotExist, gpus: []host.GPUInfo{intel}, twice: true, wantCalls: []string{show, set, start, show, start}, wantStats: []string{oldPath, newPath}, wantProbe: 1, wantNote: rebound},
		{name: "rebind note falls back to stderr", gpu: oldPath, statErr: os.ErrNotExist, gpus: []host.GPUInfo{intel}, useStderr: true, wantCalls: []string{show, set, start}, wantStats: []string{oldPath}, wantProbe: 1, wantNote: rebound},
		{name: "ambiguous", gpu: oldPath, statErr: os.ErrNotExist, gpus: []host.GPUInfo{intel, intel}, wantCalls: []string{show, setAuto, start}, wantStats: []string{oldPath}, wantProbe: 1, wantNote: auto},
		{name: "no match", gpu: oldPath, statErr: os.ErrNotExist, twice: true, wantCalls: []string{show, setAuto, start, show, start}, wantStats: []string{oldPath}, wantProbe: 1, wantNote: auto},
		{name: "missing custom JSON", gpu: customPath, statErr: os.ErrNotExist, useStderr: true, wantCalls: []string{show, setAuto, start}, wantStats: []string{customPath}, wantNote: autoCustom},
		{name: "set failure", gpu: oldPath, statErr: os.ErrNotExist, gpus: []host.GPUInfo{intel}, fail: "set", wantCalls: []string{show, set}, wantStats: []string{oldPath}, wantProbe: 1},
		{name: "auto setting fails", gpu: oldPath, statErr: os.ErrNotExist, fail: "set", wantCalls: []string{show, setAuto}, wantStats: []string{oldPath}, wantProbe: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			gpuFile := filepath.Join(dir, "gpu")
			if err := os.WriteFile(gpuFile, []byte(tc.gpu), 0o644); err != nil {
				t.Fatal(err)
			}
			locale := i18n.ZhCN
			if tc.gpu == customPath {
				locale = i18n.EnUS
			}
			var statPaths, notes []string
			probes := 0
			client := Client{
				Binary: binary,
				Env: append(os.Environ(),
					"REIMS_TEST_CTL_DIR="+dir,
					"REIMS_TEST_CTL_GRAPHICS="+cmp.Or(tc.graphics, "reims-vgpu"),
					"REIMS_TEST_CTL_STATE="+cmp.Or(tc.state, "stopped"),
					"REIMS_TEST_CTL_FAIL="+tc.fail,
					"REIMS_TEST_CTL_START_LOG="+tc.startLog,
					"REIMS_TEST_CTL_FAIL_GPU="+tc.gpu,
					"REIMS_TEST_CTL_FAIL_AUTO="+fmt.Sprint(tc.failAuto),
				),
				Locale: locale,
				statFile: func(path string) (os.FileInfo, error) {
					statPaths = append(statPaths, path)
					if path == newPath {
						return nil, nil
					}
					if tc.statErr == nil {
						return nil, nil
					}
					return nil, &os.PathError{Op: "stat", Path: path, Err: tc.statErr}
				},
				probeGPUs: func() []host.GPUInfo {
					probes++
					return tc.gpus
				},
			}
			var stderr bytes.Buffer
			onNote := func(msg string) { notes = append(notes, msg) }
			if tc.useStderr {
				onNote = nil
			}

			err := client.StartWithCompat(t.Context(), name, nil, &stderr, onNote)
			switch {
			case tc.fail == "set":
				var exitErr *exec.ExitError
				if !errors.As(err, &exitErr) || exitErr.ExitCode() != 7 || !strings.Contains(err.Error(), "reims-ctl set "+name+" --gpu") {
					t.Fatalf("start error = %v, want wrapped set exit status 7", err)
				}
			case tc.wantExit:
				var exitErr *exec.ExitError
				if !errors.As(err, &exitErr) || exitErr.ExitCode() != 1 {
					t.Fatalf("start error = %v, want start exit status 1", err)
				}
			case err != nil:
				t.Fatal(err)
			}
			if tc.twice {
				if err := client.StartWithCompat(t.Context(), name, nil, &stderr, onNote); err != nil {
					t.Fatal(err)
				}
			}
			calls, err := os.ReadFile(filepath.Join(dir, "commands"))
			if err != nil {
				t.Fatal(err)
			}
			if want := strings.Join(tc.wantCalls, "\n") + "\n"; string(calls) != want {
				t.Errorf("reims-ctl commands = %q, want %q", calls, want)
			}
			if probes != tc.wantProbe || !slices.Equal(statPaths, tc.wantStats) {
				t.Errorf("probes = %d, stat paths = %q, want %d and %q", probes, statPaths, tc.wantProbe, tc.wantStats)
			}
			wantGPU := tc.gpu
			if slices.Contains(tc.wantCalls, set) && tc.fail != "set" {
				wantGPU = newPath
			}
			if slices.Contains(tc.wantCalls, setAuto) && tc.fail != "set" {
				wantGPU = "auto"
			}
			gpu, err := os.ReadFile(gpuFile)
			if err != nil || string(gpu) != wantGPU {
				t.Errorf("saved GPU = %q, err = %v, want %q", gpu, err, wantGPU)
			}
			var wantNotes []string
			wantStderr := ""
			if tc.startLog != "" {
				wantStderr = tc.startLog + "\n"
			}
			if tc.failAuto {
				wantStderr += tc.startLog + "\n"
			}
			if tc.useStderr {
				wantStderr += tc.wantNote + "\n"
			} else if tc.wantNote != "" {
				wantNotes = []string{tc.wantNote}
			}
			if !slices.Equal(notes, wantNotes) || stderr.String() != wantStderr {
				t.Errorf("notes = %q, stderr = %q, want %q and %q", notes, stderr.String(), wantNotes, wantStderr)
			}
		})
	}
}

func TestStartWithCompatReportsRuntimeNUL(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "gpu"), []byte("auto"), 0600); err != nil {
		t.Fatal(err)
	}
	const failure = "reims-ctl: run qemu-system-x86_64.exe: an argument with a NUL"
	c := Client{Binary: exe, Locale: i18n.EnUS, Env: append(os.Environ(),
		"REIMS_TEST_CTL_DIR="+dir, "REIMS_TEST_CTL_FAIL_GPU=auto", "REIMS_TEST_CTL_START_LOG="+failure)}
	var stderr bytes.Buffer
	var note string
	err = c.StartWithCompat(t.Context(), "test", nil, &stderr, func(msg string) { note = msg })
	var exitErr *exec.ExitError
	if !errors.As(err, &exitErr) || exitErr.ExitCode() != 1 || !strings.Contains(stderr.String(), failure) {
		t.Fatalf("missing runtime error: %v, stderr=%q", err, stderr.String())
	}
	for _, hint := range []string{"NUL", "model-id", "qemu.log", "portable runtime"} {
		if !strings.Contains(note, hint) || !strings.Contains(err.Error(), hint) {
			t.Fatalf("missing %q in note %q or error %v", hint, note, err)
		}
	}
	if got, err := os.ReadFile(filepath.Join(dir, "commands")); err != nil || string(got) != "show\ttest\nstart\ttest\n" {
		t.Fatalf("unexpected repair or retry: commands=%q, err=%v", got, err)
	}
}

func TestStartWithCompatWHPXFallback(t *testing.T) {
	const first = "show\ttest\nstart\ttest\n"
	const applied = first + "show\ttest\nset\ttest\t--extra-args\t-cpu host -machine kernel-irqchip=off\n"
	for _, tc := range []struct {
		name                            string
		enabled, failSave, wantCallback bool
		wantCalls                       string
	}{
		{"disabled", false, false, false, first},
		{"enabled", true, false, true, applied + "start\ttest\n"},
		{"ledger failure", true, true, true, applied + "set\ttest\t--extra-args\t-cpu host\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			exe, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			dir := t.TempDir()
			c := Client{Binary: exe, Env: append(os.Environ(), "REIMS_TEST_CTL_DIR="+dir, "REIMS_TEST_CTL_WHPX=1")}
			saveErr := errors.New("save ledger")
			calls := 0
			opts := CompatOptions{WHPXFallbackEnabled: tc.enabled, OnWHPXFallback: func() error {
				calls++
				if tc.failSave {
					return saveErr
				}
				return nil
			}}
			// The fixture fails both launches. A successful set must still be recorded.
			err = c.StartWithCompatOptions(t.Context(), "test", opts, nil, nil, nil)
			if err == nil || errors.Is(err, saveErr) != tc.failSave || (calls == 1) != tc.wantCallback || calls > 1 {
				t.Fatalf("start error=%v, callback count=%d", err, calls)
			}
			got, err := os.ReadFile(filepath.Join(dir, "commands"))
			if err != nil || string(got) != tc.wantCalls {
				t.Fatalf("commands=%q, err=%v, want %q", got, err, tc.wantCalls)
			}
		})
	}
}

func TestMain(m *testing.M) {
	if os.Getenv("REIMS_TEST_CTL_DIR") != "" {
		// Client.run invokes the test binary with the original ctl arguments.
		os.Args = append([]string{os.Args[0], "-test.run=^TestHelperProcess$", "--"}, os.Args[1:]...)
	}
	os.Exit(m.Run())
}

func captureTestClient(t *testing.T, helpMode string) (Client, string) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	// Subtests reuse the running executable with different help output.
	resetHelpCache(t, &captureProbe, "set", "--capture")
	dir := t.TempDir()
	return Client{Binary: exe, Env: append(os.Environ(),
		"REIMS_TEST_CTL_DIR="+dir, "REIMS_TEST_CTL_CAPTURE_HELP="+helpMode)}, dir
}

func TestReimsCTLAllowsSetCapture(t *testing.T) {
	for _, path := range []string{"", filepath.Join(t.TempDir(), "missing.exe")} {
		if _, err := captureProbe.Check(path, nil); !os.IsNotExist(err) {
			t.Errorf("probe error for %q = %v, want file not found", path, err)
		}
	}
	for _, tc := range []struct {
		mode string
		want bool
	}{
		{mode: "stdout", want: true},
		{mode: "stderr", want: true},
		{mode: "absent"},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			c, dir := captureTestClient(t, tc.mode)
			if got := ReimsCTLAllowsSetCapture(c.Binary, c.Env); got != tc.want {
				t.Fatalf("probe = %t, want %t", got, tc.want)
			}
			if got := c.AllowsSetCapture(); got != tc.want {
				t.Fatalf("cached probe = %t, want %t", got, tc.want)
			}
			calls, err := os.ReadFile(filepath.Join(dir, "commands"))
			if err != nil || string(calls) != "set\t--help\n" {
				t.Fatalf("cached probe calls = %q, err = %v", calls, err)
			}
		})
	}
	t.Run("error", func(t *testing.T) {
		c, dir := captureTestClient(t, "error")
		if !c.AllowsSetCapture() {
			t.Fatal("unsuccessful probe disabled the legacy option")
		}
		if ReimsCTLAllowsSetCapture(c.Binary, append(c.Env, "REIMS_TEST_CTL_CAPTURE_HELP=absent")) {
			t.Fatal("successful retry did not detect removal")
		}
		if c.AllowsSetCapture() {
			t.Fatal("successful retry was not cached")
		}
		calls, err := os.ReadFile(filepath.Join(dir, "commands"))
		if err != nil || string(calls) != "set\t--help\nset\t--help\n" {
			t.Fatalf("probe calls = %q, err = %v, want one failed call and one successful call", calls, err)
		}
	})
}

func TestProbeReimsCTLSupportsCaptureConcurrent(t *testing.T) {
	c, dir := captureTestClient(t, "slow-stdout")
	const callers = 16
	start := make(chan struct{})
	results := make(chan bool, callers)
	var ready sync.WaitGroup
	ready.Add(callers)
	for range callers {
		go func() {
			ready.Done()
			<-start
			results <- c.AllowsSetCapture()
		}()
	}
	ready.Wait()
	close(start)
	for range callers {
		if !<-results {
			t.Error("concurrent probe did not report support")
		}
	}
	if !ReimsCTLAllowsSetCapture(c.Binary, append(c.Env, "REIMS_TEST_CTL_CAPTURE_HELP=absent")) {
		t.Error("concurrent probe result was not cached")
	}
	calls, err := os.ReadFile(filepath.Join(dir, "commands"))
	if err != nil || string(calls) != "set\t--help\n" {
		t.Fatalf("probe calls = %q, err = %v, want one help call", calls, err)
	}
}

func TestSetSkipsUnsupportedCapture(t *testing.T) {
	c, dir := captureTestClient(t, "absent")
	off := false
	if err := c.Set(t.Context(), SetOpts{Name: "test", Capture: &off}, nil, nil); err != nil {
		t.Fatal(err)
	}
	if err := c.Set(t.Context(), SetOpts{Name: "test", Capture: &off, CPUs: 4}, nil, nil); err != nil {
		t.Fatal(err)
	}
	calls, err := os.ReadFile(filepath.Join(dir, "commands"))
	if err != nil || string(calls) != "set\t--help\nset\ttest\t--cpus\t4\n" {
		t.Fatalf("commands = %q, err = %v", calls, err)
	}
	if err := c.Set(t.Context(), SetOpts{Capture: &off}, nil, nil); err == nil {
		t.Fatal("capture-only set with missing name accepted")
	}
}

func TestPostCreateKeepsCaptureOffWhenHelpFails(t *testing.T) {
	c, dir := captureTestClient(t, "error")
	off := false
	opts := CreateOpts{Name: "test", DiskController: "ahci", Capture: &off}
	postSet, ok := PostCreateSetOptsWithCapture(opts, c.AllowsSetCapture())
	if !ok || postSet.Capture == nil || *postSet.Capture {
		t.Fatalf("post-create options = %+v, ok = %t, want capture disabled", postSet, ok)
	}
	if err := c.Set(t.Context(), postSet, nil, nil); err != nil {
		t.Fatal(err)
	}
	calls, err := os.ReadFile(filepath.Join(dir, "commands"))
	if err != nil || string(calls) != "set\t--help\nset\t--help\nset\ttest\t--capture\tfalse\n" {
		t.Fatalf("commands = %q, err = %v, want the legacy set after failed probes", calls, err)
	}
}

func TestShowCaptureSupported(t *testing.T) {
	for _, mode := range []string{"stdout", "absent", "error"} {
		t.Run(mode, func(t *testing.T) {
			c, _ := captureTestClient(t, mode)
			detail, err := c.Show(t.Context(), "test")
			if err != nil {
				t.Fatal(err)
			}
			if want := mode != "absent"; detail.CaptureSupported != want {
				t.Fatalf("capture_supported = %t, want %t", detail.CaptureSupported, want)
			}
		})
	}
}

func TestHelperProcess(t *testing.T) {
	dir := os.Getenv("REIMS_TEST_CTL_DIR")
	if dir == "" {
		return
	}
	args := os.Args[3:]
	if len(args) < 2 {
		t.Fatalf("expected ctl command and VM name, got %q", args)
	}
	helpMode := os.Getenv("REIMS_TEST_CTL_CAPTURE_HELP")
	headlessHelpMode := os.Getenv("REIMS_TEST_CTL_HEADLESS_HELP")
	isSetHelp := slices.Equal(args, []string{"set", "--help"})
	isStartHelp := slices.Equal(args, []string{"start", "--help"})
	if isSetHelp && helpMode == "" {
		return
	}
	log, err := os.OpenFile(filepath.Join(dir, "commands"), os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	_, writeErr := fmt.Fprintln(log, strings.Join(args, "\t"))
	if closeErr := log.Close(); writeErr != nil || closeErr != nil {
		t.Fatalf("record ctl call: write %v, close %v", writeErr, closeErr)
	}
	if args[0] == os.Getenv("REIMS_TEST_CTL_FAIL") {
		os.Exit(7)
	}
	if slices.Equal(args, []string{"bluetooth", "--help"}) {
		fmt.Println("Commands:\n  scan  Discover nearby Bluetooth Classic and LE endpoints")
		return
	}
	if os.Getenv("REIMS_TEST_DEVICES") != "" {
		deviceTestCommand(t, args)
		return
	}
	if os.Getenv("REIMS_TEST_CTL_WHPX") == "1" {
		switch args[0] {
		case "show":
			fmt.Println("test\n  state  stopped\n  extra args  -cpu host")
		case "start":
			fmt.Fprintln(os.Stderr, "WHPX: Failed to enable nested virtualization, hr=80370302")
			os.Exit(1)
		case "set":
		default:
			t.Fatalf("unexpected WHPX command %q", args)
		}
		return
	}
	if headlessHelpMode != "" {
		switch {
		case isStartHelp:
			switch headlessHelpMode {
			case "slow-stdout":
				time.Sleep(150 * time.Millisecond)
				fallthrough
			case "stdout":
				fmt.Println("      --headless\n          Open no window for this start")
			case "stderr":
				fmt.Fprintln(os.Stderr, "  --headless  Open no window")
			case "absent":
				fmt.Println("Usage: reims-ctl start <NAME>\n  --headless-other")
			case "error":
				fmt.Println("  --headless")
				os.Exit(2)
			default:
				t.Fatalf("unexpected headless help mode %q", headlessHelpMode)
			}
		case slices.Equal(args, []string{"show", "test"}):
			fmt.Println("test\n  state  stopped\n  graphics  reims-vgpu\n  gpu  auto")
		case args[0] == "start":
		default:
			t.Fatalf("unexpected headless test command %q", args)
		}
		return
	}
	if helpMode != "" {
		switch {
		case isSetHelp:
			switch helpMode {
			case "slow-stdout":
				time.Sleep(200 * time.Millisecond)
				fallthrough
			case "stdout":
				fmt.Println("  --capture <BOOL>")
			case "stderr":
				fmt.Fprintln(os.Stderr, "  --capture=<BOOL>")
			case "absent":
				fmt.Println("  --capture-mode <MODE>\n  --other--capture <BOOL>")
			case "error":
				fmt.Println("  --capture <BOOL>")
				os.Exit(2)
			default:
				t.Fatalf("unexpected capture help mode %q", helpMode)
			}
		case slices.Equal(args, []string{"show", "test"}):
			fmt.Println("test\n  state  stopped")
		case slices.Equal(args, []string{"set", "test", "--cpus", "4"}):
		case helpMode == "error" && slices.Equal(args, []string{"set", "test", "--capture", "false"}):
		default:
			t.Fatalf("unexpected capture test command %q", args)
		}
		return
	}
	gpuFile := filepath.Join(dir, "gpu")
	switch args[0] {
	case "show":
		gpu, err := os.ReadFile(gpuFile)
		if err != nil {
			t.Fatal(err)
		}
		fmt.Printf("%s\n  state  %s\n  graphics  %s\n  gpu  %s\n", args[1], os.Getenv("REIMS_TEST_CTL_STATE"), os.Getenv("REIMS_TEST_CTL_GRAPHICS"), gpu)
	case "set":
		if len(args) != 4 || args[2] != "--gpu" {
			t.Fatalf("expected set <name> --gpu <path>, got %q", args)
		}
		if err := os.WriteFile(gpuFile, []byte(args[3]), 0o644); err != nil {
			t.Fatal(err)
		}
	case "start":
		if log := os.Getenv("REIMS_TEST_CTL_START_LOG"); log != "" {
			gpu, err := os.ReadFile(gpuFile)
			if err != nil {
				t.Fatal(err)
			}
			if string(gpu) == os.Getenv("REIMS_TEST_CTL_FAIL_GPU") || (string(gpu) == "auto" && os.Getenv("REIMS_TEST_CTL_FAIL_AUTO") == "true") {
				fmt.Fprintln(os.Stderr, log)
				os.Exit(1)
			}
		}
	default:
		t.Fatalf("unexpected ctl command %q", args)
	}
}

func resetHelpCache(t *testing.T, probe **helpprobe.Probe, command, flag string) {
	t.Helper()
	previous := *probe
	*probe = helpprobe.New(command, flag, host.RunHidden)
	t.Cleanup(func() { *probe = previous })
}
