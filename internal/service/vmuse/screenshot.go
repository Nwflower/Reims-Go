package vmuse

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"errors"
	"fmt"
	"image"
	"strings"
	"sync"

	"github.com/Nwflower/reims-go/internal/thumb"
	"github.com/Nwflower/reims-go/pkg/pluginproto"
)

// Each live binding has one primary display. A resize and a subsequent
// return to the previous resolution still invalidate prior frame IDs.
type displayState struct {
	mu         sync.Mutex
	size       image.Point
	generation uint64
}
type displayKey struct{}

func (b Binding) WithDisplay(ctx context.Context) context.Context {
	if b.display == nil {
		return ctx
	}
	return context.WithValue(ctx, displayKey{}, b.display)
}
func observeDisplay(ctx context.Context, size image.Point) uint64 {
	state, _ := ctx.Value(displayKey{}).(*displayState)
	if state == nil {
		return 0
	}
	state.mu.Lock()
	defer state.mu.Unlock()
	if state.size != size {
		state.size = size
		state.generation++
	}
	return state.generation
}

const MaxImageBytes = 5 << 20

func ValidateShot(req pluginproto.ScreenshotParams) (string, error) {
	format := strings.ToLower(strings.TrimSpace(req.Format))
	if format == "" {
		format = "jpeg"
	}
	if format != "jpeg" && format != "png" {
		return "", errors.New("unsupported screenshot format")
	}
	if req.MaxEdge != nil && (*req.MaxEdge < 0 || *req.MaxEdge > 16384) {
		return "", errors.New("invalid max_edge")
	}
	if req.Width < 0 || req.Height < 0 || req.Width > 1e6 || req.Height > 1e6 || (req.Width == 0) != (req.Height == 0) {
		return "", errors.New("invalid reference dimensions")
	}
	switch req.CoordSpace {
	case "", "source", "norm":
	case "image":
		if req.Width == 0 {
			return "", errors.New("image coordinates require reference dimensions")
		}
	default:
		return "", errors.New("invalid coord_space")
	}
	if r := req.Region; r != nil && (r.Width <= 0 || r.Height <= 0 || r.Width > 1e6 || r.Height > 1e6 || r.X < -1e6 || r.Y < -1e6 || r.X > 1e6 || r.Y > 1e6) {
		return "", errors.New("invalid region")
	}
	return format, nil
}

func shotOptions(req pluginproto.ScreenshotParams, source image.Point, format string, maxWidth int) thumb.Options {
	options := thumb.Options{MaxWidth: maxWidth}
	if req.MaxEdge != nil {
		options.MaxWidth = 0
		options.MaxEdge = *req.MaxEdge
	}
	if req.Region != nil {
		w, h := req.Width, req.Height
		switch req.CoordSpace {
		case "source":
			w, h = 0, 0
		case "norm":
			w, h = pluginproto.NormalizedExtent, pluginproto.NormalizedExtent
		}
		r := regionToSource(*req.Region, w, h, source)
		rect := image.Rectangle{Min: image.Pt(r.X, r.Y), Max: image.Pt(r.X+r.Width, r.Y+r.Height)}
		options.Region = &rect
		if req.MaxWidth == 0 && format == "png" {
			options.MaxWidth = 0
		}
	}
	return options
}

// The digest covers every output pixel. A small luminance signature is also
// exposed for similarity heuristics, never as proof of equality or readiness.
func fingerprint(img *image.RGBA) (string, string) {
	pixels := sha256.Sum256(img.Pix)
	var gray [160 * 90]byte
	for y := range 90 {
		row := img.Pix[(y*img.Rect.Dy()/90)*img.Stride:]
		for x := range 160 {
			p := row[4*(x*img.Rect.Dx()/160):]
			gray[y*160+x] = byte((77*uint32(p[0]) + 150*uint32(p[1]) + 29*uint32(p[2])) >> 8)
		}
	}
	return fmt.Sprintf("rgba1:%x", pixels), fmt.Sprintf("gray1:%x", sha256.Sum256(gray[:]))
}

// Screenshot uses a scoped opaque frame ID. Without a proven instance
// binding a caller may still observe the screen, but cannot skip a frame.
func Screenshot(ctx context.Context, req pluginproto.ScreenshotParams, path, frameFormat, outFormat string, maxWidth int, instance string, budget int, before ...func(image.Point) error) (pluginproto.ScreenshotResult, error) {
	var result pluginproto.ScreenshotResult
	if err := ctx.Err(); err != nil {
		return result, err
	}
	size := StartSpan(ctx, ThumbSize)
	var decode Span
	started := false
	frame, err := thumb.ReadFrame(path, frameFormat, func(source image.Point) thumb.Options {
		size.End()
		started = true
		decode = StartSpan(ctx, ThumbDecodeScale)
		options := shotOptions(req, source, outFormat, maxWidth)
		options.Context = ctx
		if len(before) > 0 {
			options.Err = before[0](source)
		}
		return options
	})
	if !started {
		size.End()
	} else {
		decode.End()
	}
	if err != nil {
		return result, err
	}
	if err := ctx.Err(); err != nil {
		return result, err
	}
	crop := frame.Crop
	applied := pluginproto.Region{X: crop.Min.X, Y: crop.Min.Y, Width: crop.Dx(), Height: crop.Dy()}
	img := frame.Image.(*image.RGBA)
	result = pluginproto.ScreenshotResult{MIMEType: "image/" + outFormat, CoordSpace: "source",
		SourceWidth: frame.Source.X, SourceHeight: frame.Source.Y, Width: img.Rect.Dx(), Height: img.Rect.Dy(),
		Blank: frame.Blank, AppliedRegion: &applied}
	if req.Region != nil {
		result.Region = &applied
	}
	result.FrameHash, result.GrayThumb = fingerprint(img)
	result.DisplayGen = fmt.Sprintf("%x", sha256.Sum256([]byte(fmt.Sprint(instance, "/primary/", frame.Source, "/", observeDisplay(ctx, frame.Source)))))
	result.FrameID = fmt.Sprintf("v1:%x", sha256.Sum256([]byte(fmt.Sprint(result.DisplayGen, crop, img.Rect, outFormat, result.FrameHash, result.Blank))))
	result.Unchanged = instance != "" && req.IfChangedSince == result.FrameID
	if req.MetaOnly || (req.ReturnImage != nil && !*req.ReturnImage) || result.Unchanged {
		TraceFromContext(ctx).imageSize(result.SourceWidth, result.SourceHeight, result.Width, result.Height, 0)
		return result, ctx.Err()
	}
	encode := StartSpan(ctx, ThumbEncode)
	var encoded []byte
	limit := thumb.EncodeLimit{Context: ctx, Bytes: budget / 4 * 3}
	if outFormat == "png" {
		encoded, err = thumb.PNGFast(img, limit)
	} else {
		encoded, err = thumb.JPEG(img, 84, limit)
	}
	encode.End()
	if err != nil {
		return result, err
	}
	if err := ctx.Err(); err != nil {
		return result, err
	}
	if base64.StdEncoding.EncodedLen(len(encoded)) > budget {
		return result, thumb.ErrImageBudget
	}
	b64 := StartSpan(ctx, HostBase64)
	result.Data = base64.StdEncoding.EncodeToString(encoded)
	b64.End()
	TraceFromContext(ctx).imageSize(result.SourceWidth, result.SourceHeight, result.Width, result.Height, len(encoded))
	return result, ctx.Err()
}

// regionToSource maps a region given in a refW x refH image of the
// screen onto the source frame, widening it outward so no selected pixel is
// lost to rounding.
func regionToSource(region pluginproto.Region, refW, refH int, source image.Point) pluginproto.Region {
	if refW <= 0 || refH <= 0 {
		return region
	}
	axis := func(start, length, size, ref int) (int, int) {
		// Clip before rounding so negative endpoints never grow onto the screen.
		a := int64(max(0, min(start, ref)))
		b := int64(max(0, min(start+length, ref)))
		return int(a * int64(size) / int64(ref)), int((b*int64(size) + int64(ref) - 1) / int64(ref))
	}
	x0, x1 := axis(region.X, region.Width, source.X, refW)
	y0, y1 := axis(region.Y, region.Height, source.Y, refH)
	return pluginproto.Region{X: x0, Y: y0, Width: x1 - x0, Height: y1 - y0}
}
