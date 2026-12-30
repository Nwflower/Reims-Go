package sessionoverlay

import (
	"testing"
	"time"
)

func TestOwnerDiscoveryBackoff(t *testing.T) {
	var d ownerDiscovery
	start := time.Now()
	probes := 0
	find := func(uint32) uintptr { probes++; return 0 }
	for _, step := range []struct{ second, delay uint32 }{{0, 40}, {1, 100}, {2, 250}, {4, 500}, {30, 500}} {
		now := start.Add(time.Duration(step.second) * time.Second)
		before := probes
		d.probe(now, 7, find)
		d.probe(now.Add(time.Millisecond), 7, find)
		if d.delay != step.delay || probes != before+1 {
			t.Fatalf("at %ds: delay %d, probes %d", step.second, d.delay, probes-before)
		}
	}
	d = ownerDiscovery{} // wmOwnerEvent
	now := start.Add(30*time.Second + time.Millisecond)
	d.probe(now, 7, find)
	if d.delay != timerDiscoverMs {
		t.Fatal("window event did not restore fast discovery")
	}
	if got := d.probe(d.next, 7, func(uint32) uintptr { return 8 }); got != 8 || d.delay != 0 {
		t.Fatal("successful discovery must clear backoff")
	}
}
