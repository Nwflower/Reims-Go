package overlay

import (
	"runtime"
	"sync"
	"testing"
	"time"
)

func TestOverlayCloseRetry(t *testing.T) {
	for _, success := range []int{3, 10} {
		calls := 0
		postClose(make(chan struct{}), time.Now().Add(2*time.Second), func() bool { calls++; return calls == success })
		if calls != min(success, 6) {
			t.Fatalf("unexpected post count %d", calls)
		}
	}
	postClose(make(chan struct{}), time.Now(), func() bool { t.Fatal("post after deadline"); return false })
}

func TestOverlayConcurrentClose(t *testing.T) {
	wm, err := StartWindowManager(nil)
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(wm.Close)
	}
	wg.Wait()
	wm.Close()
	select {
	case <-wm.done:
	case <-time.After(time.Second):
		t.Fatal("UI thread did not terminate")
	}
	if wm.cardHWND != 0 || wm.brushes != nil {
		t.Fatal("window resources retained")
	}
}
func TestOverlayBrushLifetime(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	wm := &WindowManager{}
	defer wm.releaseBrushes()
	br := wm.brush(0x001C1814)
	if br == 0 || wm.brush(0x001C1814) != br || len(wm.brushes) != 1 {
		t.Fatal("brush was not reused")
	}
	wm.releaseBrushes()
	if wm.brushes != nil {
		t.Fatal("brush cache retained")
	}
}
