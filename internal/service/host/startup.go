package host

import "context"

// Startup tracks the desktop client's launch. A nil Startup is a finished one.
type Startup struct {
	rootOpened chan struct{}
	finished   chan struct{}
}

func NewStartup() *Startup {
	return &Startup{rootOpened: make(chan struct{}), finished: make(chan struct{})}
}

// RootOpened records that the data folder's status is known. Call it once.
func (s *Startup) RootOpened() { close(s.rootOpened) }

// Finish records that the drivers were published or failed to. Call it once.
func (s *Startup) Finish() { close(s.finished) }

// RootReady is the nonblocking gate for writes and event callbacks.
func (s *Startup) RootReady() bool {
	if s == nil {
		return true
	}
	select {
	case <-s.rootOpened:
		return true
	default:
		return false
	}
}

// WaitRoot returns false when startup was canceled before publication.
func (s *Startup) WaitRoot(ctx context.Context) bool {
	if s.RootReady() {
		return true
	}
	select {
	case <-s.rootOpened:
		return true
	case <-ctx.Done():
		return false
	}
}

// Starting reports whether Finish is still to come.
func (s *Startup) Starting() bool {
	if s == nil {
		return false
	}
	select {
	case <-s.finished:
		return false
	default:
		return true
	}
}
