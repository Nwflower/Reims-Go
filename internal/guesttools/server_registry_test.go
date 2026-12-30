package guesttools

import (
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
		gen, old := s.reserveRegistration(key)
		prepared := prepareMounts(cfg, old)
		if replace {
			s.RegisterVM(VMConfig{VMName: cfg.VMName, Token: "new"})
		} else {
			s.UnregisterVM(cfg.VMName)
		}
		s.commitRegistration(key, gen, cfg, prepared)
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
