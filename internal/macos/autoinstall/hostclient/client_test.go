package hostclient

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/Nwflower/reims-go/internal/macos/autoinstall/ocr"
	"github.com/Nwflower/reims-go/pkg/pluginsdk"
)

func TestHandleDownloadProgressFIFOEvictionPreservesRecentEarlyEvents(t *testing.T) {
	var c *InProcessClient
	c = NewInProcessClient(func(_ context.Context, method string, _ any, out any) error {
		if method != "host/download.start" {
			return nil
		}
		// Simulate 65 earlier unclaimed early events arriving right around our
		// download's early completion: FIFO eviction must only drop the oldest
		// entries, never our fresh download's event.
		c.HandleDownloadProgress(pluginsdk.DownloadEvent{
			ID:     "dl-target",
			Status: "done",
			Path:   "/tmp/target.onnx",
		})
		for i := 0; i < 63; i++ {
			c.HandleDownloadProgress(pluginsdk.DownloadEvent{
				ID:     fmt.Sprintf("dl-noise-%d", i),
				Status: "done",
				Path:   "/tmp/noise",
			})
		}
		b, _ := json.Marshal(map[string]any{"id": "dl-target"})
		return json.Unmarshal(b, out)
	})

	// Seed 20 older stale events first so adding dl-target + 63 noise crosses 64
	// and evicts only the older stale events while keeping dl-target intact.
	for i := 0; i < 20; i++ {
		c.HandleDownloadProgress(pluginsdk.DownloadEvent{
			ID:     fmt.Sprintf("dl-old-%d", i),
			Status: "done",
			Path:   "/tmp/old",
		})
	}

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	got, err := c.DownloadAndWait(ctx, ocr.DownloadOptions{
		URL:    "https://example.com/target.onnx",
		SHA256: "abc",
		Dest:   "/tmp/target.onnx",
	})
	if err != nil {
		t.Fatalf("DownloadAndWait timed out or failed due to early-event clear: %v", err)
	}
	if got != "/tmp/target.onnx" {
		t.Fatalf("DownloadAndWait path = %q, want /tmp/target.onnx", got)
	}
}
