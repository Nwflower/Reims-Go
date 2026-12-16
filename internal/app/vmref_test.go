package app

import (
	"testing"
	"time"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/host"
)

func TestSameNamedVMMemoryStatesUseDriverQualifiedKeys(t *testing.T) {
	a := &App{
		vm: vmInventoryController{
			transitions:    map[string]string{},
			pendingChanges: map[string][]PendingChange{},
			diskPaths:      map[string]cachedDiskPath{},
			procSamples:    map[string]host.ProcessSample{},
		},
	}
	aKey := vmKeyForDriver("test.driver.a", "shared")
	bKey := vmKeyForDriver("test.driver.b", "shared")
	if aKey == bKey {
		t.Fatal("same-named VMs share a key")
	}
	a.vm.transitions[aKey] = "starting"
	a.vm.pendingChanges[bKey] = []PendingChange{{Field: "memory"}}
	a.vm.diskPaths[aKey] = cachedDiskPath{path: "a", at: time.Now()}
	a.vm.procSamples[bKey] = host.ProcessSample{}
	if len(a.vm.transitions) != 1 || a.vm.transitions[bKey] != "" {
		t.Fatalf("transitions = %+v", a.vm.transitions)
	}
	if len(a.vm.pendingChanges[aKey]) != 0 || len(a.vm.pendingChanges[bKey]) != 1 {
		t.Fatalf("pending = %+v", a.vm.pendingChanges)
	}
	if len(a.vm.diskPaths) != 1 || len(a.vm.procSamples) != 1 {
		t.Fatal("driver-qualified cache keys collided")
	}
	a.cfg = &config.Config{DataRoot: t.TempDir()}
	if a.thumbPath("test.driver.a", "shared") == a.thumbPath("test.driver.b", "shared") {
		t.Fatal("same-named VMs share a thumbnail path")
	}
}
