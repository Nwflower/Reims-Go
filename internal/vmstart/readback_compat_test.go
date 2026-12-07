package vmstart

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeVMConfig(t *testing.T, dir, text string) string {
	t.Helper()
	path := filepath.Join(dir, vmConfigFile)
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func readVMConfig(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// A settings file that names no graphics is reims-vgpu's, as reims-ctl reads it;
// apple-gfx is reims-vgpu's alias, and only vmware-svga draws in QEMU's window.
func TestUsesReimsVGPU(t *testing.T) {
	cases := []struct {
		name string
		text string
		want bool
	}{
		{"names no graphics", "name = \"mt\"\ndisk = \"disk.qcow2\"\n", true},
		{"reims-vgpu", "graphics = \"reims-vgpu\"\n", true},
		{"apple-gfx is reims-vgpu's alias", "graphics = \"apple-gfx\"\n", true},
		{"vmware-svga draws in QEMU's window", "graphics = \"vmware-svga\"\n", false},
		{"a comment naming it is not the setting", "# graphics = \"reims-vgpu\"\ngraphics = \"vmware-svga\"\n", false},
		{"a trailing comment does not hide it", "graphics = \"vmware-svga\"  # old\n", false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := parseVMCompatConfig(c.text).UsesReimsVGPU(); got != c.want {
				t.Errorf("UsesReimsVGPU = %v, want %v, for:\n%s", got, c.want, c.text)
			}
		})
	}
}

// The GPU a VM is pinned to, as vm.toml names it.
func TestParseVMCompatConfigReadsTheGpuTable(t *testing.T) {
	text := "graphics = \"reims-vgpu\"\n\n[gpu]\ndriver_file = \"C:\\\\VulkanRT\\\\nv-vk64.json\"\nselect = \"10de:1ba1\"\nname = \"GTX 1070\"\n\n[display]\nresolution = \"1920x1080\"\n"
	cfg := parseVMCompatConfig(text)
	// The value is read as the file has it: a Windows path keeps the doubled
	// backslashes serde wrote.
	if cfg.GPUDriverFile != `C:\\VulkanRT\\nv-vk64.json` {
		t.Errorf("GPUDriverFile = %q", cfg.GPUDriverFile)
	}
	if cfg.GPUSelect != "10de:1ba1" {
		t.Errorf("GPUSelect = %q", cfg.GPUSelect)
	}
	if cfg.GPUName != "GTX 1070" {
		t.Errorf("GPUName = %q", cfg.GPUName)
	}
	// A key outside [gpu] is not one of its fields.
	if cfg := parseVMCompatConfig("name = \"mt\"\n"); cfg.GPUName != "" {
		t.Errorf("a top-level name read as the GPU's: %q", cfg.GPUName)
	}
}

// A vm.toml without an [extra_env] section gets one, and the switches are in
// it, with every line that was there kept.
func TestEnsureReadbackCompatAppendsTheSection(t *testing.T) {
	dir := t.TempDir()
	original := "name = \"mt\"\ngraphics = \"reims-vgpu\"\ndisk = \"disk.qcow2\"\n"
	path := writeVMConfig(t, dir, original)

	result, err := EnsureReadbackCompat(dir)
	if err != nil {
		t.Fatalf("EnsureReadbackCompat: %v", err)
	}
	if !result.Changed {
		t.Fatal("Changed = false, want true")
	}
	got := readVMConfig(t, path)
	for _, want := range []string{
		original,
		"[extra_env]",
		`REIMS_VGPU_FORCE_SCANOUT_DRAW = "1"`,
		`REIMS_VGPU_READBACK_PRESENT = "1"`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("vm.toml lacks %q:\n%s", want, got)
		}
	}

	// A second start leaves it alone.
	result, err = EnsureReadbackCompat(dir)
	if err != nil {
		t.Fatalf("second EnsureReadbackCompat: %v", err)
	}
	if result.Changed {
		t.Error("second call changed the file")
	}
}

// An [extra_env] section that is already there keeps its own keys, and gains the
// switches beside them.
func TestEnsureReadbackCompatKeepsTheSection(t *testing.T) {
	dir := t.TempDir()
	original := "graphics = \"reims-vgpu\"\n\n[extra_env]\nKEEP_ME = \"yes\"\n\n[display]\nresolution = \"1920x1080\"\n"
	path := writeVMConfig(t, dir, original)

	if _, err := EnsureReadbackCompat(dir); err != nil {
		t.Fatalf("EnsureReadbackCompat: %v", err)
	}
	got := readVMConfig(t, path)
	for _, want := range []string{
		`KEEP_ME = "yes"`,
		`REIMS_VGPU_FORCE_SCANOUT_DRAW = "1"`,
		`REIMS_VGPU_READBACK_PRESENT = "1"`,
		"[display]",
		`resolution = "1920x1080"`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("vm.toml lacks %q:\n%s", want, got)
		}
	}
	// The switches belong to [extra_env], before [display].
	section := got[strings.Index(got, "[extra_env]"):]
	if display := strings.Index(section, "[display]"); display >= 0 &&
		strings.Contains(section[display:], "REIMS_VGPU") {
		t.Errorf("a switch landed in [display]:\n%s", got)
	}
}

// A header with spaces inside its brackets or a comment after it is the same
// section: matching it loosely would append a second [extra_env], which no TOML
// parser accepts.
func TestEnsureReadbackCompatReadsSpacedAndCommentedHeaders(t *testing.T) {
	for _, header := range []string{"[ extra_env ]", "[extra_env]  # the VM's environment", "[extra_env]\t# env"} {
		t.Run(header, func(t *testing.T) {
			dir := t.TempDir()
			original := "graphics = \"reims-vgpu\"\n\n" + header + "\nKEEP_ME = \"yes\"\n"
			path := writeVMConfig(t, dir, original)

			if _, err := EnsureReadbackCompat(dir); err != nil {
				t.Fatalf("EnsureReadbackCompat: %v", err)
			}
			got := readVMConfig(t, path)
			if count := strings.Count(got, "extra_env"); count != 1 {
				t.Errorf("%d extra_env headers, want 1:\n%s", count, got)
			}
			if !strings.Contains(got, `REIMS_VGPU_READBACK_PRESENT = "1"`) {
				t.Errorf("the switch is missing:\n%s", got)
			}
			if !strings.Contains(got, `KEEP_ME = "yes"`) {
				t.Errorf("the section's own key is gone:\n%s", got)
			}
		})
	}
}

// A switch that is there with the wrong value is set, not added again, and its
// trailing comment stays.
func TestEnsureReadbackCompatSetsAValueAndKeepsItsComment(t *testing.T) {
	dir := t.TempDir()
	original := "graphics = \"reims-vgpu\"\n\n[extra_env]\nREIMS_VGPU_FORCE_SCANOUT_DRAW = \"2\"  # raise it\n"
	path := writeVMConfig(t, dir, original)

	if _, err := EnsureReadbackCompat(dir); err != nil {
		t.Fatalf("EnsureReadbackCompat: %v", err)
	}
	got := readVMConfig(t, path)
	if strings.Count(got, "REIMS_VGPU_FORCE_SCANOUT_DRAW") != 1 {
		t.Errorf("the switch is written twice:\n%s", got)
	}
	if !strings.Contains(got, `REIMS_VGPU_FORCE_SCANOUT_DRAW = "1"  # raise it`) {
		t.Errorf("the switch or its comment was lost:\n%s", got)
	}
}

// A switch a person turned off stays off, and the file is not written at all.
func TestEnsureReadbackCompatKeepsASwitchTurnedOff(t *testing.T) {
	dir := t.TempDir()
	original := "graphics = \"reims-vgpu\"\n\n[extra_env]\nREIMS_VGPU_READBACK_PRESENT = \"0\"  # I know\n"
	path := writeVMConfig(t, dir, original)

	result, err := EnsureReadbackCompat(dir)
	if err != nil {
		t.Fatalf("EnsureReadbackCompat: %v", err)
	}
	if !result.KeptOff {
		t.Error("KeptOff = false, want true")
	}
	if result.Changed {
		t.Error("Changed = true, want false")
	}
	if got := readVMConfig(t, path); got != original {
		t.Errorf("vm.toml changed:\n%s", got)
	}
}

// A VM whose graphics are vmware-svga's is left as it was.
func TestEnsureReadbackCompatLeavesOtherGraphics(t *testing.T) {
	dir := t.TempDir()
	original := "name = \"old\"\ngraphics = \"vmware-svga\"\n"
	path := writeVMConfig(t, dir, original)

	result, err := EnsureReadbackCompat(dir)
	if err != nil {
		t.Fatalf("EnsureReadbackCompat: %v", err)
	}
	if result.Changed || result.KeptOff {
		t.Errorf("result = %+v, want nothing done", result)
	}
	if got := readVMConfig(t, path); got != original {
		t.Errorf("vm.toml changed:\n%s", got)
	}
}

// A rewrite the TOML parser would refuse is never written: vm.toml stays as it
// was, readable by reims-ctl.
func TestEnsureReadbackCompatValidatesTheRewrite(t *testing.T) {
	dir := t.TempDir()
	// An array of tables named extra_env, which a plain [extra_env] cannot sit
	// beside.
	original := "graphics = \"reims-vgpu\"\n\n[[extra_env]]\nA = \"1\"\n"
	path := writeVMConfig(t, dir, original)

	result, err := EnsureReadbackCompat(dir)
	if err == nil {
		t.Fatalf("EnsureReadbackCompat = %+v, want an error for an unparseable rewrite", result)
	}
	if result.Changed {
		t.Error("Changed = true for a refused rewrite")
	}
	if got := readVMConfig(t, path); got != original {
		t.Errorf("vm.toml changed despite the refusal:\n%s", got)
	}
}
