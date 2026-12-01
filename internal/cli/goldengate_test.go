package cli

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/Nwflower/reims-go/internal/driver/reims"
	"github.com/Nwflower/reims-go/internal/goldengate"
)

func TestVMCreateOpenCoreFlag(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "custom opencore.qcow2")
	disk := filepath.Join(dir, "disk.qcow2")
	for _, file := range []string{path, disk, filepath.Join(dir, "OVMF_CODE.fd"), filepath.Join(dir, "OVMF_VARS.fd")} {
		if err := os.WriteFile(file, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	opts, _, err := parseVMCreate("en-US", []string{"--opencore", path, "demo"})
	if err != nil || opts.OpenCore != path || opts.MacOS != "tahoe" {
		t.Fatalf("create options = %+v, %v", opts, err)
	}
	argv, err := reims.BuildCreateArgs(opts)
	i := slices.Index(argv, "--opencore")
	if err != nil || i < 0 || i+1 == len(argv) || argv[i+1] != path {
		t.Fatalf("create args = %v, %v", argv, err)
	}
	if _, _, err := parseVMCreate("en-US", []string{"--opencore"}); err == nil {
		t.Fatal("accepted --opencore without a value")
	}
	opts, _, err = parseVMCreate("en-US", []string{"--disk", disk, "--disk-mode", "copy", "--opencore", path, "demo"})
	if err != nil || opts.Disk != disk || opts.DiskMode != "copy" || opts.SourceMode != "disk" ||
		opts.MacOS != "" || opts.OpenCore != path {
		t.Fatalf("disk-based create options = %+v, %v", opts, err)
	}
	if _, _, err := parseVMCreate("en-US", []string{"--disk", "missing.qcow2", "demo"}); err == nil {
		t.Fatal("accepted a missing disk")
	}
}

type testGoldenGateStatus struct {
	Build string `json:"build"`
}

func (s testGoldenGateStatus) String() string { return "Golden Gate " + s.Build }

func TestVMGoldenGateStatusFlags(t *testing.T) {
	backend := GoldenGateBackend{
		Status: func() (fmt.Stringer, error) { return testGoldenGateStatus{Build: "26B131"}, nil },
	}
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"goldengate-status"}, "Golden Gate 26B131"},
		{[]string{"goldengate-status", "--json"}, `"build": "26B131"`},
	} {
		var output bytes.Buffer
		if err := runGoldenGate(backend, tc.args, &output); err != nil || !strings.Contains(output.String(), tc.want) {
			t.Fatalf("%v output = %s, %v", tc.args, output.String(), err)
		}
	}
	if err := runGoldenGate(backend, []string{"goldengate-status", "extra"}, &bytes.Buffer{}); err == nil {
		t.Fatal("accepted a positional argument for goldengate-status")
	}
}

func TestVMImportGoldenGateFlags(t *testing.T) {
	backend := GoldenGateBackend{
		Import: func(opts goldengate.ImportOptions) (*goldengate.BuildResult, error) {
			if opts.Name != "gg" || opts.DiskPath != "system.qcow2" || opts.OpenCorePath != "opencore.qcow2" ||
				opts.EFIDir != "boot" || opts.Dir != "vms/gg" || opts.CPUs != 6 || opts.Memory != "12G" ||
				opts.Resolution != "1920x1080" || opts.GPU != "auto" || !opts.InjectReimsGPU || !opts.Start {
				t.Fatalf("import options = %+v", opts)
			}
			return &goldengate.BuildResult{Name: opts.Name}, nil
		},
	}
	args := []string{"import-goldengate", "--name", "gg", "--disk", "system.qcow2", "--opencore", "opencore.qcow2",
		"--efi-dir", "boot", "--dir", "vms/gg", "--cpus", "6", "--resolution", "1920x1080", "--inject-reims-gpu", "--start"}
	var output bytes.Buffer
	if err := runGoldenGate(backend, args, &output); err != nil || !strings.Contains(output.String(), `"name": "gg"`) {
		t.Fatalf("import output = %s, %v", output.String(), err)
	}
	backend.Import = func(opts goldengate.ImportOptions) (*goldengate.BuildResult, error) {
		return nil, goldengate.ValidateImportOptions(opts)
	}
	if err := runGoldenGate(backend, []string{"import-goldengate"}, &output); err == nil || !strings.Contains(err.Error(), "invalid VM name") {
		t.Fatalf("missing name error = %v", err)
	}
	if err := runGoldenGate(backend, []string{"import-goldengate", "--cpus", "six"}, &output); err == nil {
		t.Fatal("accepted a non-numeric CPU count")
	}
}

func TestVMBuildGoldenGateFlags(t *testing.T) {
	backend := GoldenGateBackend{
		Build: func(opts goldengate.BuildOptions) (*goldengate.BuildResult, error) {
			if opts.Name != "gg" || opts.DonorVM != "tahoe" || !opts.DownloadIPSW || opts.IPSWPath != "" ||
				opts.KDKPath != "KDK.dmg" || opts.Dir != "vms/gg" || opts.WorkDir != "work" || opts.DiskSize != "80G" ||
				opts.CPUs != 4 || opts.Memory != "16G" || opts.Resolution != "1920x1080" || opts.GPU != "auto" ||
				!opts.InjectReimsGPU || !opts.Start || opts.SSHUser != "builder" || opts.ReleaseManifestPath != "release.json" ||
				opts.ReleaseSignaturePath != "release.sig" || !opts.AllowUnsignedRelease {
				t.Fatalf("build options = %+v", opts)
			}
			return &goldengate.BuildResult{Name: opts.Name, StartError: "fixture start failure"}, nil
		},
	}
	args := []string{"build-goldengate", "--name", "gg", "--donor", "tahoe", "--download-ipsw", "--kdk", "KDK.dmg",
		"--dir", "vms/gg", "--work-dir", "work", "--cpus", "4", "--memory", "16G", "--resolution", "1920x1080",
		"--inject-reims-gpu", "--start", "--ssh-user", "builder", "--release-manifest", "release.json",
		"--release-signature", "release.sig", "--allow-unsigned-release"}
	var output bytes.Buffer
	if err := runGoldenGate(backend, args, &output); err != nil || !strings.Contains(output.String(), `"name": "gg"`) ||
		!strings.Contains(output.String(), `"startError": "fixture start failure"`) {
		t.Fatalf("build output = %s, %v", output.String(), err)
	}
	backend.Build = func(opts goldengate.BuildOptions) (*goldengate.BuildResult, error) {
		return nil, goldengate.ValidateBuildOptions(opts)
	}
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"--name", "same", "--donor", "same"}, "invalid donor VM name"},
		{[]string{"--name", "gg", "--donor", "tahoe", "--disk-size", "79G"}, "at least 80G"},
		{[]string{"--name", "gg", "--donor", "tahoe", "--ipsw", "a.ipsw", "--download-ipsw"}, "provide a local IPSW"},
	} {
		err := runGoldenGate(backend, append([]string{"build-goldengate"}, tc.args...), &output)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Fatalf("build %v error = %v, want %q", tc.args, err, tc.want)
		}
	}
}
