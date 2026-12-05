//go:build !windows

package ocr

import (
	"context"
	"errors"
	"image"
)

func ListWinOCRLanguages() ([]string, int, error) {
	return nil, 0, errors.New("winocr is only supported on Windows")
}

type WinOCREngine struct{}

func NewWinOCREngine(_ string) (*WinOCREngine, error) {
	return nil, errors.New("winocr is only supported on Windows")
}

func (e *WinOCREngine) Name() string      { return "winocr" }
func (e *WinOCREngine) MaxDimension() int { return 0 }
func (e *WinOCREngine) Recognize(_ context.Context, _ image.Image) (Result, error) {
	return Result{}, errors.New("winocr is only supported on Windows")
}
func (e *WinOCREngine) Close() error { return nil }
