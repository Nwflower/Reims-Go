package pluginsdk

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"

	"github.com/Nwflower/reims-go/pkg/pluginproto"
)

// NetworkAttachRequest asks a network provider to serve one VM's uplink.
type NetworkAttachRequest = pluginproto.NetworkAttachParams

// NetworkDetachRequest asks a network provider to stop serving one VM.
type NetworkDetachRequest = pluginproto.NetworkDetachParams

// NetworkProvider serves the uplinks a plugin declares under
// contributes.networkProviders. Attach must return only after it listens on
// req.SocketPath, and must accept the same VM again. Detach must close the
// listener and connections for the VM and remove the socket file.
type NetworkProvider interface {
	Attach(ctx context.Context, req NetworkAttachRequest) error
	Detach(ctx context.Context, req NetworkDetachRequest) error
}

// ErrNetworkFrame reports a frame whose length prefix is outside the range the
// qemu-stream transport allows.
var ErrNetworkFrame = errors.New("network frame length out of range")

// HandleNetworkProvider registers network/attach and network/detach.
func (s *Server) HandleNetworkProvider(p NetworkProvider) {
	s.Handle(pluginproto.NetworkAttachMethod, func(ctx context.Context, raw json.RawMessage) (any, error) {
		var req NetworkAttachRequest
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		if req.Transport != pluginproto.NetworkTransportQEMUStream {
			return nil, fmt.Errorf("unsupported network transport %q", req.Transport)
		}
		if req.SocketPath == "" || req.Ref.Name == "" {
			return nil, errors.New("network attach request is missing the VM or socket path")
		}
		if err := p.Attach(ctx, req); err != nil {
			return nil, err
		}
		return pluginproto.NetworkAttachResult{Listening: true}, nil
	})
	s.Handle(pluginproto.NetworkDetachMethod, func(ctx context.Context, raw json.RawMessage) (any, error) {
		var req NetworkDetachRequest
		if err := json.Unmarshal(raw, &req); err != nil {
			return nil, err
		}
		if err := p.Detach(ctx, req); err != nil {
			return nil, err
		}
		return pluginproto.OKResult{OK: true}, nil
	})
}

// ReadNetworkFrame reads one qemu-stream frame into buf, growing it when
// needed, and returns the frame. The returned slice aliases buf.
func ReadNetworkFrame(r io.Reader, buf []byte) ([]byte, error) {
	var header [4]byte
	if _, err := io.ReadFull(r, header[:]); err != nil {
		return nil, err
	}
	n := binary.BigEndian.Uint32(header[:])
	if n < pluginproto.MinNetworkFrameBytes || n > pluginproto.MaxNetworkFrameBytes {
		return nil, ErrNetworkFrame
	}
	if cap(buf) < int(n) {
		buf = make([]byte, n)
	}
	buf = buf[:n]
	if _, err := io.ReadFull(r, buf); err != nil {
		if errors.Is(err, io.EOF) {
			err = io.ErrUnexpectedEOF
		}
		return nil, err
	}
	return buf, nil
}

// WriteNetworkFrame writes one qemu-stream frame with a single Write call, so
// concurrent writers that serialize their calls never interleave frames.
func WriteNetworkFrame(w io.Writer, frame []byte) error {
	if len(frame) < pluginproto.MinNetworkFrameBytes || len(frame) > pluginproto.MaxNetworkFrameBytes {
		return ErrNetworkFrame
	}
	packet := make([]byte, 4+len(frame))
	binary.BigEndian.PutUint32(packet, uint32(len(frame)))
	copy(packet[4:], frame)
	_, err := w.Write(packet)
	return err
}
