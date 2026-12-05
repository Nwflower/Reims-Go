package vision

import (
	"context"
	"image"

	"github.com/Nwflower/reims-go/internal/macos/autoinstall/ocr"
)

// VisualLocator abstracts screen text/button localization so the pure-local
// implementation can be swapped or extended in the future.
type VisualLocator interface {
	ScanROI(ctx context.Context, img image.Image, roiName string, anchor *image.Point) (ROIScan, error)
	ScanButtons(ctx context.Context, img image.Image, roiName string) ([]ButtonBox, error)
}

// ROIScan combines OCR lines mapped back into source framebuffer coordinates
// with the scanned rectangle.
type ROIScan struct {
	ROI   image.Rectangle
	Lines []ocr.Line
	Text  string
}

// LocalLocator implements dual-channel local visual understanding:
//   - small-text channel (menu_bar, menu_dropdown, body, terminal, login_band): 2x bicubic upscale + local OCR
//   - accent-button channel (action_bar, modal): blue component detection + invert/stretch OCR verification
type LocalLocator struct {
	Engine ocr.Engine
}

func NewLocalLocator(engine ocr.Engine) *LocalLocator {
	return &LocalLocator{Engine: engine}
}

func (l *LocalLocator) ScanROI(ctx context.Context, img image.Image, roiName string, anchor *image.Point) (ROIScan, error) {
	b := img.Bounds()
	roi := ResolveROI(roiName, b.Dx(), b.Dy(), anchor)
	if roi.Empty() {
		return ROIScan{}, nil
	}
	cropped := Crop(img, roi)
	scale := 1.0
	pad := 0
	input := cropped
	maxDim := l.Engine.MaxDimension()
	switch roiName {
	case "menu_bar", "menu_dropdown", "title_band", "body", "modal", "terminal", "login_band":
		needsDarkPrep := roiName == "menu_bar" || roiName == "menu_dropdown" || roiName == "terminal" || roiName == "login_band"
		scaleCap := maxDim
		if needsDarkPrep && scaleCap > darkOCRPad*2 {
			// Reserve border padding added by PrepareDarkTextForOCR so dark-mode
			// crops on 1080p/HiDPI displays never exceed WinOCR's MaxImageDimension.
			scaleCap -= darkOCRPad * 2
		}
		input, scale = Upscale2x(cropped, scaleCap)
		if needsDarkPrep {
			input, pad = PrepareDarkTextForOCR(input)
		}
	default:
		if maxDim > 0 && (cropped.Bounds().Dx() > maxDim || cropped.Bounds().Dy() > maxDim) {
			input, scale = Upscale2x(cropped, maxDim)
		}
	}
	res, err := l.Engine.Recognize(ctx, input)
	if err != nil {
		return ROIScan{}, err
	}
	lines := make([]ocr.Line, 0, len(res.Lines))
	for _, ln := range res.Lines {
		mapped := ocr.Line{
			Text: ln.Text,
			Rect: mapRectBack(ln.Rect, roi, pad, scale),
		}
		for _, w := range ln.Words {
			mapped.Words = append(mapped.Words, ocr.Word{
				Text: w.Text,
				Rect: mapRectBack(w.Rect, roi, pad, scale),
			})
		}
		lines = append(lines, mapped)
	}
	return ROIScan{ROI: roi, Lines: lines, Text: res.Text}, nil
}

func (l *LocalLocator) ScanButtons(ctx context.Context, img image.Image, roiName string) ([]ButtonBox, error) {
	b := img.Bounds()
	roi := ResolveROI(roiName, b.Dx(), b.Dy(), nil)
	buttons := DetectAccentButtons(img, roi)
	maxDim := l.Engine.MaxDimension()
	for i := range buttons {
		crop := Crop(img, buttons[i].Rect)
		inv := invertAndStretchWithMaxDim(crop, maxDim)
		if res, err := l.Engine.Recognize(ctx, inv); err == nil {
			buttons[i].Text = res.Text
		}
	}
	return buttons, nil
}

func mapRectBack(r image.Rectangle, roi image.Rectangle, pad int, scale float64) image.Rectangle {
	if scale <= 0 {
		scale = 1
	}
	mapped := image.Rect(
		roi.Min.X+int(float64(r.Min.X-pad)/scale),
		roi.Min.Y+int(float64(r.Min.Y-pad)/scale),
		roi.Min.X+int(float64(r.Max.X-pad)/scale),
		roi.Min.Y+int(float64(r.Max.Y-pad)/scale),
	)
	clamped := mapped.Intersect(roi)
	if clamped.Empty() {
		return mapped
	}
	return clamped
}
