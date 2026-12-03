package qmp

import (
	"context"
	"errors"
)

// Screendump asks QEMU to write the current frame of console 0 to path as a
// binary PPM and returns "ppm". PPM rather than PNG on purpose: QEMU encodes
// the dump on its main loop, and on a 2880×1620 reims-vgpu console PNG took
// ~820 ms there against ~35 ms for PPM (measured 2026-11-28, QEMU 11.1), so
// PNG would stall the guest each time the page refreshes its thumbnail.
func (c *Conn) Screendump(path string) (string, error) {
	return ScreendumpDisplay(c, path, "", 0)
}

// ScreendumpDisplay writes a binary PPM from the requested display device and
// head. An empty device selects QEMU's primary console.
func ScreendumpDisplay(q Executor, path, device string, head int) (string, error) {
	if q == nil {
		return "", errors.New("QMP session is unavailable")
	}
	if head < 0 || (device == "" && head != 0) {
		return "", errors.New("invalid QMP display head")
	}
	args := map[string]any{"filename": path, "format": "ppm"}
	if device != "" {
		args["device"] = device
		args["head"] = head
	}
	if err := q.Execute("screendump", args); err != nil {
		return "", err
	}
	return "ppm", nil
}

// ScreendumpVM connects to a running VM's QMP socket and writes one frame.
func ScreendumpVM(ctx context.Context, vmDir, path string) (string, error) {
	q, err := Dial(ctx, "unix", SocketPath(vmDir))
	if err != nil {
		return "", err
	}
	defer q.Close()
	return q.Screendump(path)
}
