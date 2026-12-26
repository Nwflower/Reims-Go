package reims

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/Nwflower/reims-go/internal/host"
)

func TestPhysicalTargetEligibilityAndCreateArgs(t *testing.T) {
	candidate := host.RawDiskCandidate{DevicePath: `\\.\PhysicalDrive3`, DiskNumber: 3, Identity: "disk-3", Offline: true, SizeBytes: 256 << 30}
	if got := installDisks([]host.RawDiskCandidate{candidate}); len(got) != 1 {
		t.Fatalf("eligible disk missing: %+v", got)
	}
	for _, edit := range []func(*host.RawDiskCandidate){
		func(d *host.RawDiskCandidate) { d.Offline = false },
		func(d *host.RawDiskCandidate) { d.ReadOnly = true },
		func(d *host.RawDiskCandidate) { d.Identity = "" },
		func(d *host.RawDiskCandidate) { d.PartitionNumber = 1 },
		func(d *host.RawDiskCandidate) { d.DevicePath = `\\.\PhysicalDrive0` },
	} {
		bad := candidate
		edit(&bad)
		if len(installDisks([]host.RawDiskCandidate{bad})) != 0 {
			t.Errorf("accepted unsafe candidate %+v", bad)
		}
	}
	if len(installDisks([]host.RawDiskCandidate{candidate, candidate})) != 0 {
		t.Fatal("accepted ambiguous hardware identity")
	}
	args, err := BuildCreateArgs(CreateOpts{Name: "test", MacOS: "tahoe", Offline: true, Disk: candidate.DevicePath, DiskSize: "128G", PhysicalDiskID: candidate.Identity})
	if err != nil || !slices.Contains(args, "--offline") || !slices.Contains(args, "--macos") || !slices.Contains(args, "in-place") || slices.Contains(args, "--disk-size") || slices.Contains(args, candidate.Identity) {
		t.Fatalf("create args %q: %v", args, err)
	}
}

func TestPhysicalSystemDiskBlocksCreateAndLaunchWithoutMatchingIdentity(t *testing.T) {
	const path = `\\.\PhysicalDrive3`
	for _, tc := range []struct {
		name, saved, current string
		available            bool
	}{
		{name: "missing binding", current: "disk-3", available: true},
		{name: "missing probe identity", saved: "disk-3", available: true},
		{name: "disk replaced at same number", saved: "disk-3", current: "disk-new", available: true},
		{name: "old runtime", saved: "disk-3", current: "disk-3"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			c := &Client{imagesDir: filepath.Join(root, "images"), registryDir: filepath.Join(root, "registry"),
				Binary: os.Args[0], Env: append(os.Environ(), "REIMS_TEST_CTL_DIR="+root)}
			if tc.available {
				c.listPhysicalDisks = func() ([]host.RawDiskCandidate, error) {
					return []host.RawDiskCandidate{{DevicePath: path, DiskNumber: 3, Identity: tc.current, Offline: true, SizeBytes: 256 << 30}}, nil
				}
			}
			opts := CreateOpts{Name: "physical", Disk: path, PhysicalDiskID: tc.saved}
			if err := c.Create(t.Context(), opts, io.Discard, io.Discard); err == nil {
				t.Fatal("created a VM without a verified physical disk identity")
			}
			vm := testDiskVM(t, opts.Name, filepath.Join(root, "vm"), path)
			writeTestRegistrations(t, c, vm)
			if tc.saved != "" {
				if err := savePhysicalBinding(vm.Directory, tc.saved); err != nil {
					t.Fatal(err)
				}
			}
			if err := c.Start(t.Context(), vm.Name, io.Discard, io.Discard); err == nil {
				t.Fatal("started a VM without a verified physical disk identity")
			}
			if _, err := os.Stat(filepath.Join(root, "commands")); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("ctl was called for an unsafe physical disk: %v", err)
			}
		})
	}
}

func TestPhysicalSystemDiskChecksIdentityAfterRuntimePreflight(t *testing.T) {
	const path = `\\.\PhysicalDrive3`
	root := t.TempDir()
	candidate := host.RawDiskCandidate{DevicePath: path, DiskNumber: 3, Identity: "disk-3", Offline: true, SizeBytes: 256 << 30}
	c := &Client{
		imagesDir: filepath.Join(root, "images"), registryDir: filepath.Join(root, "registry"),
		Binary: os.Args[0], Env: append(os.Environ(), "REIMS_TEST_CTL_DIR="+root),
		listPhysicalDisks: func() ([]host.RawDiskCandidate, error) { return []host.RawDiskCandidate{candidate}, nil },
	}
	vm := testDiskVM(t, "physical", filepath.Join(root, "vm"), path)
	writeTestRegistrations(t, c, vm)
	if err := savePhysicalBinding(vm.Directory, candidate.Identity); err != nil {
		t.Fatal(err)
	}
	if err := c.Start(t.Context(), vm.Name, io.Discard, io.Discard); err != nil {
		t.Fatalf("verified disk was refused: %v", err)
	}
	c.checkLaunch = func(context.Context, io.Writer) error {
		candidate.Identity = "replacement"
		return nil
	}
	if err := c.Start(t.Context(), vm.Name, io.Discard, io.Discard); err == nil {
		t.Fatal("started after the runtime preflight observed a disk replacement")
	}
	log, err := os.ReadFile(filepath.Join(root, "commands"))
	if err != nil || string(log) != "start\tphysical\n" {
		t.Fatalf("expected a single ctl start: %q (%v)", log, err)
	}
}
