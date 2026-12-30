package vmuse

import (
	"context"
	"encoding/base64"
	"errors"
	"image"

	"github.com/Nwflower/reims-go/internal/thumb"
	"github.com/Nwflower/reims-go/pkg/pluginproto"
)

// Screenshot performs the existing crop, scaling and encoding after capture.
// Payload size is measured on the encoded binary image before Base64.
func Screenshot(ctx context.Context, req pluginproto.ScreenshotParams, path, frameFormat, outFormat string, maxWidth int) (pluginproto.ScreenshotResult, error) {
	size := StartSpan(ctx, ThumbSize)
	sourceSize, err := thumb.Size(path, frameFormat)
	size.End()
	if err != nil {
		return pluginproto.ScreenshotResult{}, err
	}
	decode := StartSpan(ctx, ThumbDecodeScale)
	frame, result, err := loadFrame(req, path, frameFormat, outFormat, maxWidth, sourceSize)
	decode.End()
	if err != nil {
		return pluginproto.ScreenshotResult{}, err
	}
	encode := StartSpan(ctx, ThumbEncode)
	var encoded []byte
	if outFormat == "png" {
		encoded, err = thumb.PNG(frame)
	} else {
		encoded, err = thumb.JPEG(frame, 84)
	}
	encode.End()
	if err != nil {
		return pluginproto.ScreenshotResult{}, err
	}
	bounds := frame.Bounds()
	result.Width = bounds.Dx()
	result.Height = bounds.Dy()
	b64 := StartSpan(ctx, HostBase64)
	result.Data = base64.StdEncoding.EncodeToString(encoded)
	b64.End()
	TraceFromContext(ctx).imageSize(result.SourceWidth, result.SourceHeight, result.Width, result.Height, len(encoded))
	return result, nil
}

func loadFrame(req pluginproto.ScreenshotParams, path, frameFormat, outFormat string, maxWidth int, sourceSize image.Point) (image.Image, pluginproto.ScreenshotResult, error) {
	var (
		err   error
		frame image.Image
		blank bool
	)
	mimeType := "image/jpeg"
	if outFormat == "png" {
		mimeType = "image/png"
	}
	result := pluginproto.ScreenshotResult{
		MIMEType: mimeType, SourceWidth: sourceSize.X, SourceHeight: sourceSize.Y,
	}
	if req.MaxEdge != nil {
		var cropRect *image.Rectangle
		if req.Region != nil {
			mapped := regionToSource(*req.Region, req.Width, req.Height, sourceSize)
			r := image.Rect(mapped.X, mapped.Y, mapped.X+mapped.Width, mapped.Y+mapped.Height)
			cropRect = &r
		}
		var actualCrop image.Rectangle
		frame, actualCrop, blank, err = thumb.LoadRegionFrame(path, frameFormat, cropRect, *req.MaxEdge)
		if err != nil {
			return nil, result, err
		}
		if cropRect != nil {
			result.Region = &pluginproto.Region{
				X: actualCrop.Min.X, Y: actualCrop.Min.Y,
				Width: actualCrop.Dx(), Height: actualCrop.Dy(),
			}
		}
	} else if req.Region == nil {
		// A blank frame is a normal screen state during boot, login and display
		// switches. Return it with a flag so pollers can keep waiting through it.
		frame, blank, err = thumb.LoadPreviewFrame(path, frameFormat, maxWidth)
		if err != nil {
			return nil, result, err
		}
	} else if req.MaxWidth == 0 && outFormat == "png" {
		mapped := regionToSource(*req.Region, req.Width, req.Height, sourceSize)
		r := image.Rect(mapped.X, mapped.Y, mapped.X+mapped.Width, mapped.Y+mapped.Height)
		var actualCrop image.Rectangle
		frame, actualCrop, blank, err = thumb.LoadRegionFrame(path, frameFormat, &r, 0)
		if err != nil {
			return nil, result, err
		}
		result.Region = &pluginproto.Region{
			X: actualCrop.Min.X, Y: actualCrop.Min.Y,
			Width: actualCrop.Dx(), Height: actualCrop.Dy(),
		}
	} else {
		full, err := thumb.Load(path, frameFormat)
		if err != nil {
			return nil, result, err
		}
		var applied pluginproto.Region
		region := regionToSource(*req.Region, req.Width, req.Height, full.Bounds().Size())
		result.SourceWidth, result.SourceHeight = full.Bounds().Dx(), full.Bounds().Dy()
		frame, applied, err = regionFrame(full, region, maxWidth)
		if err != nil {
			return nil, result, err
		}
		blank = thumb.Blank(full)
		result.Region = &applied
	}

	result.Blank = blank
	return frame, result, nil
}

// regionFrame cuts region from a full-resolution frame, clipped to
// the screen, and shrinks the cut to at most maxWidth pixels wide. It returns
// the region that was actually used.
func regionFrame(full image.Image, region pluginproto.Region, maxWidth int) (image.Image, pluginproto.Region, error) {
	area := image.Rect(region.X, region.Y, region.X+region.Width, region.Y+region.Height).Intersect(full.Bounds())
	if area.Empty() {
		return nil, pluginproto.Region{}, errors.New("region does not intersect the screen")
	}
	sub, ok := full.(interface {
		SubImage(image.Rectangle) image.Image
	})
	if !ok {
		return nil, pluginproto.Region{}, errors.New("screen frame cannot be cropped")
	}
	applied := pluginproto.Region{X: area.Min.X, Y: area.Min.Y, Width: area.Dx(), Height: area.Dy()}
	return thumb.Scale(sub.SubImage(area), maxWidth), applied, nil
}

// regionToSource maps a region given in a refW x refH image of the
// screen onto the source frame, widening it outward so no selected pixel is
// lost to rounding.
func regionToSource(region pluginproto.Region, refW, refH int, source image.Point) pluginproto.Region {
	if refW <= 0 || refH <= 0 {
		return region
	}
	x0 := region.X * source.X / refW
	y0 := region.Y * source.Y / refH
	x1 := ((region.X+region.Width)*source.X + refW - 1) / refW
	y1 := ((region.Y+region.Height)*source.Y + refH - 1) / refH
	return pluginproto.Region{X: x0, Y: y0, Width: x1 - x0, Height: y1 - y0}
}
