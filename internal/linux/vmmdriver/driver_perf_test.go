package vmmdriver

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/plugin"
)

const routerVMCount = 100

func newCountingRouter(t testing.TB) (*driver.Router, *int) {
	t.Helper()
	root := t.TempDir()
	d := Options{DataRoot: func() string { return root }}.NewDriver()
	for i := range routerVMCount {
		name := fmt.Sprintf("vm-%03d", i)
		dir := filepath.Join(d.vmsRoot(), name)
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := driver.WriteOwnerDriver(dir, d.ID()); err != nil {
			t.Fatal(err)
		}
		cfg := fmt.Sprintf(`{"name":%q,"cpus":2,"memory_mib":1024}`, name)
		if err := os.WriteFile(filepath.Join(dir, configFilename), []byte(cfg), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	reads := 0
	d.readConfigFile = func(path string) ([]byte, error) {
		reads++
		return os.ReadFile(path)
	}
	reg := plugin.NewRegistry(nil)
	reg.RegisterGuestDriver(&plugin.Scope{}, d.ID(), d)
	router := driver.NewRouter(reg, d.dataRoot)
	router.SetStateTable(driver.NewStateTable())
	return router, &reads
}

func TestRouterListConfigReads(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		router, reads := newCountingRouter(t)
		for _, scenario := range []string{"empty", "expired"} {
			*reads = 0
			vms, err := router.ListAllVMs(t.Context())
			if err != nil || len(vms) != routerVMCount {
				t.Fatalf("%s: listed %d VMs, err=%v", scenario, len(vms), err)
			}
			if *reads != routerVMCount {
				t.Errorf("%s: got %d config reads, want one per VM (%d)", scenario, *reads, routerVMCount)
			}
			for _, vm := range vms {
				if vm.State != "stopped" || vm.Ready == nil || *vm.Ready || !vm.Headless || vm.PID != nil {
					t.Fatalf("%s: unexpected session state: %+v", scenario, vm)
				}
				if err := router.StateTable().Report(driver.ReportedState{Ref: vm.Ref(), State: "running"}); err != nil {
					t.Fatal(err)
				}
			}
			time.Sleep(driver.HostedReportMaxAge + time.Second)
		}
	})
}

func BenchmarkRouterList(b *testing.B) {
	router, reads := newCountingRouter(b)
	ctx := b.Context()
	for b.Loop() {
		vms, err := router.ListAllVMs(ctx)
		if err != nil || len(vms) != routerVMCount {
			b.Fatalf("listed %d VMs, err=%v", len(vms), err)
		}
	}
	b.ReportMetric(float64(*reads)/float64(b.N), "config-reads/op")
}
