//go:build !windows

package guesttools

import (
	"slices"
	"sync"
)

type OSClipboard struct {
	mu    sync.Mutex
	kind  ClipKind
	data  []byte
	files []string
	seq   uint32
}

func (c *OSClipboard) SequenceNumber() uint32 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.seq
}

func (c *OSClipboard) ReadText() (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.kind != ClipText {
		return "", nil
	}
	return string(c.data), nil
}

func (c *OSClipboard) WriteText(text string) error {
	_, err := c.writeClipboard(ClipPayload{Kind: ClipText, Data: []byte(text)}, nil)
	return err
}

func (c *OSClipboard) Read() (ClipPayload, error) {
	payload, _, err := c.readClipboard(true, true)
	return payload, err
}

func (c *OSClipboard) readClipboard(wantImage, wantFiles bool) (ClipPayload, uint32, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	var content ClipPayload
	if wantImage || c.kind != ClipPNG {
		content = ClipPayload{Kind: c.kind, Data: slices.Clone(c.data)}
	}
	if wantFiles {
		content = withClipboardFiles(slices.Clone(c.files), content)
	}
	return content, c.seq, nil
}

func (c *OSClipboard) WritePNG(pngBytes []byte) error {
	_, err := c.writeClipboard(ClipPayload{Kind: ClipPNG, Data: pngBytes}, nil)
	return err
}

func (c *OSClipboard) writeClipboard(payload ClipPayload, baseSeq *uint32) (uint32, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if baseSeq != nil && c.seq != *baseSeq {
		return c.seq, errClipboardConflict
	}
	c.files = slices.Clone(payload.Files)
	if payload.Kind == ClipFiles {
		content := ClipPayload{}
		if payload.companion != nil {
			content = *payload.companion
		}
		payload = content
	}
	c.kind = payload.Kind
	c.data = slices.Clone(payload.Data)
	c.seq++
	return c.seq, nil
}
