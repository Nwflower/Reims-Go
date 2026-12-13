// SPDX-License-Identifier: GPL-2.0-or-later

package usb

import (
	"os"
	"strconv"
	"testing"
	"time"
)

// TestClaimPortGivesEachDeviceItsOwnPort is the reason claims exist: the window
// and the command line read the same state files and would otherwise both pick
// the lowest free port.
func TestClaimPortGivesEachDeviceItsOwnPort(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()
	first, releaseFirst, ok := ClaimPort(dir, `USB\VID_0001&PID_0001\A`, now)
	if !ok {
		t.Fatal("the first claim was refused")
	}
	defer releaseFirst()
	second, releaseSecond, ok := ClaimPort(dir, `USB\VID_0001&PID_0001\B`, now)
	if !ok {
		t.Fatal("the second claim was refused")
	}
	defer releaseSecond()
	if first == second {
		t.Fatalf("two devices claimed port %d", first)
	}
	if got := ClaimOfDevice(dir, `USB\VID_0001&PID_0001\A`); got != first {
		t.Fatalf("the first device's claim is on port %d, want %d", got, first)
	}
	if got := ClaimOfDevice(dir, `USB\VID_0001&PID_0001\B`); got != second {
		t.Fatalf("the second device's claim is on port %d, want %d", got, second)
	}
}

// TestClaimPortIsFreedByItsRelease: a caller that never started its session
// gives the port back, and the next caller takes the same lowest port.
func TestClaimPortIsFreedByItsRelease(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()
	port, release, ok := ClaimPort(dir, `USB\VID_0001&PID_0001\A`, now)
	if !ok {
		t.Fatal("the claim was refused")
	}
	if !ClaimHeld(dir, port) {
		t.Fatal("a fresh claim is not held")
	}
	release()
	if ClaimHeld(dir, port) {
		t.Fatal("a released claim is still held")
	}
	again, releaseAgain, ok := ClaimPort(dir, `USB\VID_0001&PID_0001\B`, now)
	if !ok {
		t.Fatal("the port was not free after its release")
	}
	defer releaseAgain()
	if again != port {
		t.Fatalf("the freed port %d was not taken again: got %d", port, again)
	}
}

// TestClaimPortTakesOverAStaleClaim: a claim left by a caller that died before
// its session started must not keep the port out of use for good.
func TestClaimPortTakesOverAStaleClaim(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(StateDir(dir), 0o755); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	path := claimPath(dir, 0)
	if err := os.WriteFile(path, []byte(`USB\VID_0001&PID_0001\A`), 0o644); err != nil {
		t.Fatal(err)
	}
	old := now.Add(-2 * claimStale)
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatal(err)
	}
	port, release, ok := ClaimPort(dir, `USB\VID_0001&PID_0001\B`, now)
	if !ok {
		t.Fatal("a stale claim was not taken over")
	}
	defer release()
	if port != 0 {
		t.Fatalf("the stale claim held port 0, but the new one is on port %d", port)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(raw) != `USB\VID_0001&PID_0001\B` {
		t.Fatalf("the claim names %q, want the second device", string(raw))
	}
}

// TestClaimPortRefusesWhenAllPortsAreTaken: four devices fill the VM, and the
// fifth is refused instead of sharing a port.
func TestClaimPortRefusesWhenAllPortsAreTaken(t *testing.T) {
	dir := t.TempDir()
	now := time.Now()
	var releases []func()
	for i := 0; i < Ports; i++ {
		_, release, ok := ClaimPort(dir, "device-"+strconv.Itoa(i), now)
		if !ok {
			t.Fatalf("claim %d of %d was refused", i+1, Ports)
		}
		releases = append(releases, release)
	}
	if _, _, ok := ClaimPort(dir, "one-more", now); ok {
		t.Fatalf("a %dth device was given a port", Ports+1)
	}
	for _, release := range releases {
		release()
	}
}
