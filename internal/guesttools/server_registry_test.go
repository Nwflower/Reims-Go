package guesttools

import (
	"context"
	"net"
	"strconv"
	"sync"
	"testing"
	"time"
)

func TestAuthSnapshotRotationAndRevocation(t *testing.T) {
	s := NewTransportServer(nil)
	cfg := VMConfig{VMName: "test", Token: "first", DriveSharingEnabled: true,
		SharedDrives: []string{"D"}, DriveRoots: map[string]string{"D": "root"},
		DriveVolumes:    map[string]string{"D": "volume"},
		ResolvedFolders: []ResolvedSharedFolder{{ID: "docs", Name: "Docs", RootPath: "docs"}}}
	s.RegisterVM(cfg)
	old := s.authenticateToken(cfg.Token)
	if old == nil || old != s.authenticateToken(cfg.Token) || !s.Status(cfg.VMName, time.Minute).Connected {
		t.Fatal("missing snapshot or lastSeen")
	}
	s.RegisterVM(cfg)
	if s.authenticateToken(cfg.Token).vmMounts != old.vmMounts {
		t.Fatal("identical registration replaced mounts")
	}
	cfg.DriveRoots["D"] = "changed"
	cfg.DriveVolumes["D"] = "changed"
	cfg.ResolvedFolders[0].Name = "Changed"
	s.SetPreventSleep(cfg.VMName, true)
	s.SetTimezone(cfg.VMName, cfg.Token, "off")
	s.SetWindowReporting(cfg.VMName, true)
	cur := s.authenticateToken(cfg.Token)
	if cur == old || !cur.preventSleep || cur.guestTimezone != "off" || cur.windowReportGen == 0 ||
		old.preventSleep || old.windowReportGen != 0 || old.guestTimezone != "" || cur.sharedDriveRoots["D"] != "root" ||
		cur.driveVolumeGUIDs["D"] != "volume" || cur.resolvedFolders["docs"].Name != "Docs" {
		t.Fatal("snapshot was mutated")
	}
	cfg.Token = "second"
	s.RegisterVM(cfg)
	if s.authenticateToken(old.token) != nil || s.UnregisterVMIfGen(cfg.VMName, old.regGen) {
		t.Fatal("old token or generation accepted")
	}
	next := s.authenticateToken(cfg.Token)
	if next == nil || next.sharedDriveRoots["D"] != "changed" || next.windowReportGen != 0 ||
		!s.UnregisterVMIfGen(cfg.VMName, next.regGen) || s.authenticateToken(cfg.Token) != nil {
		t.Fatal("rotation or unregister failed")
	}
}

func TestAmbiguousTokenFailsClosed(t *testing.T) {
	s := NewTransportServer(nil)
	for _, name := range []string{"a", "b", "c"} {
		s.RegisterVM(VMConfig{VMName: name, Token: "same"})
	}
	s.UnregisterVM("a")
	if s.authenticateToken("same") != nil {
		t.Fatal("ambiguous registration accepted")
	}
	s.RegisterVM(VMConfig{VMName: "b", Token: "different"})
	if vm := s.authenticateToken("same"); vm == nil || vm.name != "c" {
		t.Fatal("remaining token owner missing")
	}
}

func TestStaleRootPreparationCannotPublish(t *testing.T) {
	s := NewTransportServer(nil)
	cfg := VMConfig{VMName: "test", Token: "first", SharedDir: t.TempDir()}
	key := vmRegistryKey("", cfg.VMName)
	for _, replace := range []bool{false, true} {
		s.mu.Lock()
		gen, old := s.reserveLocked(key)
		s.mu.Unlock()
		prepared := prepareMounts(cfg, old)
		if replace {
			s.RegisterVM(VMConfig{VMName: cfg.VMName, Token: "new"})
		} else {
			s.UnregisterVM(cfg.VMName)
		}
		s.commitRegistration(key, gen, cfg, prepared, false)
		if s.authenticateToken(cfg.Token) != nil || (s.authenticateToken("new") != nil) != replace {
			t.Fatal("obsolete preparation won")
		}
	}
}

func TestConcurrentAuthAndRegistration(t *testing.T) {
	s := NewTransportServer(nil)
	cfg := VMConfig{VMName: "test", Token: "first"}
	s.RegisterVM(cfg)
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for range 500 {
				if snap := s.authenticateToken("first"); snap != nil && snap.token != "first" {
					t.Error("token mismatch")
					return
				}
				s.Status("test", time.Minute)
			}
		})
	}
	for range 50 {
		s.SetWindowReporting("test", true)
		s.RegisterVM(VMConfig{VMName: "test", Token: "second"})
		s.UnregisterVM("test")
		s.RegisterVM(cfg)
	}
	wg.Wait()
}

func TestGuestToolsLastVMClosesFallbackPortAndWatcher(t *testing.T) {
	for _, preferred := range []int{DefaultPort, MaxPort + 1, -1} {
		s := NewServer(&memClipboard{})
		defer s.Close(context.Background())
		port, err := s.Start(preferred)
		if err != nil {
			t.Fatal(err)
		}
		c := VMConfig{VMName: "mac", Token: "session"}
		if p, err := s.ActivateVM(c); err != nil || p != port {
			t.Fatalf("activate: %d %v", p, err)
		}
		addr := net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
		conn, err := net.DialTimeout("tcp", addr, time.Second)
		if err != nil {
			t.Fatal(err)
		}
		conn.Close()
		s.UnregisterVM(c.VMName)
		if conn, err = net.DialTimeout("tcp", addr, time.Second); err == nil {
			conn.Close()
			t.Fatal("still listening")
		}
		deadline := time.Now().Add(time.Second)
		for s.IsClipboardWatcherRunning() {
			if time.Now().After(deadline) {
				t.Fatal("clipboard still polling")
			}
			time.Sleep(time.Millisecond)
		}
	}
}

func TestGuestToolsRevokeBeforeMountCommit(t *testing.T) {
	s := NewTransportServer(nil)
	defer s.Close(context.Background())
	c := VMConfig{VMName: "mac", SharedDir: t.TempDir()}
	c.SetIntegration(true)
	key := vmRegistryKey("", c.VMName)
	s.mu.Lock()
	gen, old := s.reserveLocked(key)
	s.mu.Unlock()
	mounts := prepareMounts(c, old)
	disabled := c
	disabled.SetIntegration(false)
	s.RegisterVM(disabled)
	if _, _, err := s.commitRegistration(key, gen, c, mounts, true); err == nil || s.HasVM(key) || s.Port() != 0 {
		t.Fatal("obsolete reservation published")
	}
}

func TestInstanceReceiptSurvivesRefreshButNotReplacement(t *testing.T) {
	s := NewTransportServer(nil)
	defer s.Close(context.Background())
	c := VMConfig{VMName: "mac", Token: "stable", InstanceGen: 1}
	_, id, err := s.RegisterWithReceipt(c, true)
	if err != nil {
		t.Fatal(err)
	}
	first := s.RegistrationGen("mac")
	c.PreventSleep = true
	s.RegisterVM(c)
	if s.RegistrationGen("mac") == first || !s.UnregisterVMIfInstance("mac", id) {
		t.Fatal("refresh broke instance cleanup")
	}
	c.InstanceGen++
	if _, err := s.ActivateVM(c); err != nil {
		t.Fatal(err)
	}
	if s.UnregisterVMIfInstance("mac", id) || !s.HasVM("mac") {
		t.Fatal("stale cleanup deleted successor")
	}
}
