package runner

import (
	"context"
	"errors"
	"strings"

	"github.com/Nwflower/reims-go/pkg/pluginsdk"
)

type hostErrorKind uint8

const (
	hostOther hostErrorKind = iota
	hostCanceled
	hostPaused
	hostTakeover
	hostConfirmationDenied
	hostPermissionDenied
	hostStopped
	hostConfirmationRequired
)

// The RPC code alone does not distinguish these host policies. Decode the
// host message here, including legacy clients returning plain errors.
func classifyHostError(err error) hostErrorKind {
	if err == nil {
		return hostOther
	}
	if errors.Is(err, context.Canceled) {
		return hostCanceled
	}
	var rpc *pluginsdk.Error
	var msg string
	if errors.As(err, &rpc) {
		msg = rpc.Message
	} else {
		msg = err.Error()
	}
	msg = strings.ToLower(msg)
	switch {
	case strings.Contains(msg, "session_paused"):
		return hostPaused
	case strings.Contains(msg, "user_takeover"):
		return hostTakeover
	case strings.Contains(msg, "confirmation_denied"):
		return hostConfirmationDenied
	case strings.Contains(msg, "permission_denied"), strings.Contains(msg, "not_authorized"),
		strings.Contains(msg, "requires high-risk permission approval"), strings.Contains(msg, "requires permission approval"),
		strings.Contains(msg, "lacks permission"), strings.Contains(msg, "has not approved high-risk permission"):
		return hostPermissionDenied
	case strings.Contains(msg, "vm_not_running"):
		return hostStopped
	case strings.Contains(msg, "confirmation_required"):
		return hostConfirmationRequired
	}
	return hostOther
}

func (k hostErrorKind) interrupts() bool {
	switch k {
	case hostCanceled, hostPaused, hostTakeover, hostConfirmationDenied, hostPermissionDenied:
		return true
	}
	return false
}

func (k hostErrorKind) retryable() bool {
	return k == hostStopped || k == hostConfirmationRequired
}
