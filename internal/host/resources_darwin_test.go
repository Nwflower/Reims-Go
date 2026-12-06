package host

import (
	"reflect"
	"testing"
)

func TestDarwinDataFreeGBFallsBackToNearestProbeableParent(t *testing.T) {
	var paths []string
	got := darwinDataFreeGB("/data/private/vms", func(path string) (float64, bool) {
		paths = append(paths, path)
		return 20, path == "/data"
	})
	if want := []string{"/data/private/vms", "/data/private", "/data"}; got != 20 || !reflect.DeepEqual(paths, want) {
		t.Fatalf("got %g GiB and probed %v; want 20 GiB and %v", got, paths, want)
	}
}

func TestDarwinDataFreeGBStopsOnKnownZeroOrRoot(t *testing.T) {
	for _, path := range []string{"/full", "/"} {
		count := 0
		got := darwinDataFreeGB(path, func(string) (float64, bool) {
			count++
			return 0, path == "/full"
		})
		if got != 0 || count != 1 {
			t.Fatalf("%s: got %g GiB and %d probes; want 0 GiB and one probe", path, got, count)
		}
	}
}
