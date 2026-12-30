package appwindow

import (
	"context"
	"image"

	"github.com/Nwflower/reims-go/internal/thumb"
)

type ViewerFrame struct {
	Image *thumb.BGRA
	Tag   uint64
	shape viewerShape
}

type viewerShape struct {
	outline image.Rectangle
	caption image.Rectangle
	radius  image.Point
}

type ViewerEventKind uint8

const (
	ViewerFocus ViewerEventKind = iota + 1
	ViewerClose
	ViewerMouseMove
	ViewerMouseButton
	ViewerMouseWheel
	ViewerKey
)

type ViewerEvent struct {
	Kind          ViewerEventKind
	FrameTag      uint64
	X, Y          int
	Width, Height int
	Button        int // 0 = left, 1 = right, 2 = middle
	Delta         int // 120 units per wheel detent
	VirtualKey    uint32
	Down          bool
}

type ViewerOptions struct {
	Title   string
	Initial ViewerFrame
	// Frame takes exclusive ownership of the spare bitmap and transfers
	// the returned image to the viewer until it is offered for reuse.
	Frame func(context.Context, *thumb.BGRA) (ViewerFrame, error)
	Input func(ViewerEvent) // Runs on the window thread and must return promptly.
}
