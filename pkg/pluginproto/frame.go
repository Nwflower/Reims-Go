package pluginproto

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
)

// MaxRPCFrameBytes caps the JSON-RPC body. Large blobs travel via file paths.
const MaxRPCFrameBytes = 8 << 20

const (
	maxHeaderLines = 64
	maxHeaderBytes = 8 << 10
)

// ReadFrame reads one Content-Length frame. Reuse r for subsequent frames
// because it may already have buffered part of the next one.
func ReadFrame(r *bufio.Reader) ([]byte, error) {
	length, remaining := -1, maxHeaderBytes
	for lines := 0; ; lines++ {
		if lines >= maxHeaderLines {
			return nil, errors.New("RPC header line limit exceeded")
		}
		var line []byte
		for {
			part, err := r.ReadSlice('\n')
			remaining -= len(part)
			if remaining < 0 {
				return nil, errors.New("RPC headers exceed 8 KiB limit")
			}
			line = append(line, part...)
			if err == bufio.ErrBufferFull {
				continue
			}
			if err == io.EOF && (lines > 0 || len(line) > 0) {
				return nil, io.ErrUnexpectedEOF
			}
			if err != nil {
				return nil, err
			}
			break
		}
		header := strings.TrimRight(string(line), "\r\n")
		if header == "" {
			break
		}
		k, v, ok := strings.Cut(header, ":")
		if ok && strings.EqualFold(strings.TrimSpace(k), "Content-Length") {
			n, err := strconv.Atoi(strings.TrimSpace(v))
			if length >= 0 || err != nil || n < 0 || n > MaxRPCFrameBytes {
				return nil, fmt.Errorf("invalid or duplicate Content-Length %q", v)
			}
			length = n
		}
	}
	if length < 0 {
		return nil, errors.New("missing Content-Length header")
	}
	payload := make([]byte, length)
	if _, err := io.ReadFull(r, payload); err != nil {
		if err == io.EOF {
			err = io.ErrUnexpectedEOF
		}
		return nil, err
	}
	return payload, nil
}

// WriteFrame writes one Content-Length frame. The caller serializes writes.
func WriteFrame(w io.Writer, payload []byte) error {
	if len(payload) > MaxRPCFrameBytes {
		return fmt.Errorf("RPC frame exceeds %d bytes", MaxRPCFrameBytes)
	}
	header := "Content-Length: " + strconv.Itoa(len(payload)) + "\r\n\r\n"
	if n, err := io.WriteString(w, header); err != nil {
		return err
	} else if n != len(header) {
		return io.ErrShortWrite
	}
	if n, err := w.Write(payload); err != nil {
		return err
	} else if n != len(payload) {
		return io.ErrShortWrite
	}
	return nil
}
