package coreipc

import (
	"context"
	"encoding/json"
	"errors"
)

var (
	ErrMethodNotFound = errors.New("coreipc: no handler")
	ErrReentrantDepth = errors.New("coreipc: reentrant depth exceeded")
)

var errorCodes = [...]struct {
	code string
	err  error
}{
	{"busy", ErrBusy},
	{"canceled", context.Canceled},
	{"deadline_exceeded", context.DeadlineExceeded},
	{"method_not_found", ErrMethodNotFound},
	{"invalid_frame", ErrProtocol},
	{"reentrant_depth", ErrReentrantDepth},
	{"too_large", ErrTooLarge},
	{"closed", ErrClosed},
}

type wireError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// Keep the remote text intact even when forwarding an error across several
// callbacks. Only the code, never a match on text, establishes identity.
type remoteError struct {
	message string
	cause   error
}

func (e *remoteError) Error() string { return e.message }
func (e *remoteError) Unwrap() error { return e.cause }

func decodeError(body []byte) error {
	var e wireError
	if json.Unmarshal(body, &e) != nil || e.Code == "" || e.Message == "" {
		return ErrProtocol
	}
	for _, entry := range errorCodes {
		if entry.code == e.Code {
			return &remoteError{e.Message, entry.err}
		}
	}
	return errors.New(e.Message)
}

func encodeError(err error) []byte {
	e := wireError{Code: "handler", Message: err.Error()}
	for _, entry := range errorCodes {
		if errors.Is(err, entry.err) {
			e.Code = entry.code
			break
		}
	}
	if len(e.Message) > 0 && len(e.Message) <= smallResponse {
		if body, _ := json.Marshal(e); len(body) <= smallResponse {
			return body
		}
	}
	e.Message = "coreipc: remote handler failed"
	body, _ := json.Marshal(e)
	return body
}

// The reader can reject a request under mu without running a JSON codec.
var (
	busyBody    = encodeError(ErrBusy)
	missingBody = encodeError(ErrMethodNotFound)
)

func failure(id uint64, body []byte) frame {
	return frame{kind: Resp, id: id, flags: failed, body: body}
}
