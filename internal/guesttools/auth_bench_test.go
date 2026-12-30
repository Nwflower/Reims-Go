package guesttools

import (
	"fmt"
	"sync"
	"testing"
)

func BenchmarkAuthenticateToken(b *testing.B) {
	s := NewTransportServer(nil)
	var tokens [50]string
	for i := range tokens {
		tokens[i] = fmt.Sprintf("%064x", i+1)
		cfg := VMConfig{VMName: fmt.Sprintf("vm%d", i), Token: tokens[i], DriveSharingEnabled: true, DriveRoots: map[string]string{}, DriveVolumes: map[string]string{}}
		for j := range 10 {
			drive := string(rune('A' + j))
			cfg.SharedDrives = append(cfg.SharedDrives, drive)
			cfg.DriveRoots[drive] = "/drives/" + drive
			cfg.DriveVolumes[drive] = "volume-" + drive
			cfg.ResolvedFolders = append(cfg.ResolvedFolders, ResolvedSharedFolder{ID: fmt.Sprintf("folder%d", j), Name: "Share " + drive, RootPath: "/folders/" + drive})
		}
		s.RegisterVM(cfg)
	}
	const workers = 8
	b.ReportAllocs()
	b.ResetTimer()
	var wg sync.WaitGroup
	for w := range workers {
		wg.Go(func() {
			for i := w; i < b.N; i += workers {
				vm := s.authenticateToken(tokens[i%len(tokens)])
				if vm == nil || len(vm.resolvedFolders)+len(vm.sharedDriveRoots) != 20 {
					b.Error("missing registration")
					return
				}
			}
		})
	}
	wg.Wait()
}
