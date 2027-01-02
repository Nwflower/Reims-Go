package guestlink

import (
	"math"

	"github.com/Nwflower/reims-go/internal/guesttools"
)

func ClipboardPolicy(vals map[string]any) guesttools.ClipboardPolicy {
	p := guesttools.DefaultClipboardPolicy()
	if v, ok := vals["enabled"].(bool); ok {
		p.Enabled = v
	}
	if v, ok := vals["direction"].(string); ok && v != "" {
		p.Direction = guesttools.ClipboardDirection(v)
	}
	if v, ok := vals["sync_images"].(bool); ok {
		p.SyncImages = v
	}
	switch v := vals["max_image_mb"].(type) {
	case float64:
		if v > 0 && !math.IsNaN(v) && !math.IsInf(v, 0) {
			mb := int(math.Round(v))
			if mb < 1 {
				mb = 1
			}
			if mb > 16 {
				mb = 16
			}
			p.MaxImageBytes = mb << 20
		}
	case int:
		if v > 0 {
			if v > 16 {
				v = 16
			}
			p.MaxImageBytes = v << 20
		}
	}
	if v, ok := vals["sync_files"].(bool); ok {
		p.SyncFiles = v
	}
	var fileMB float64
	switch v := vals["max_file_mb"].(type) {
	case int:
		fileMB = float64(v)
	case float64:
		fileMB = v
	}
	if fileMB > 0 && !math.IsInf(fileMB, 0) {
		p.MaxFileBytes = int(math.Round(min(max(fileMB, guesttools.MinClipboardMaxFileMB), guesttools.MaxClipboardMaxFileMB))) << 20
	}
	return p
}
