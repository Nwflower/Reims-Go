//go:build !windows

package webcam

import (
	"context"
	"errors"
)

type unsupportedFrameSource struct{}

func (unsupportedFrameSource) Open(context.Context, uint8) error { return errors.ErrUnsupported }
func (unsupportedFrameSource) WaitNextFrame(context.Context, uint64, uint8) (uint64, []byte) {
	return 0, nil
}
func (unsupportedFrameSource) Close() {}

func platformSupported() bool                    { return false }
func listPlatformCameras() ([]CameraDevice, error) { return nil, nil }
func newPlatformFrameSource(string, func(string, ...any)) FrameSource {
	return unsupportedFrameSource{}
}
