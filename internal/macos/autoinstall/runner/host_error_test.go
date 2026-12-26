package runner

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/Nwflower/reims-go/pkg/pluginsdk"
)

func TestClassifyHostError(t *testing.T) {
	for _, tc := range []struct {
		err  error
		want hostErrorKind
	}{
		{nil, hostOther},
		{fmt.Errorf("vm_not_running: %w", context.Canceled), hostCanceled},
		{fmt.Errorf("screenshot: %w", &pluginsdk.Error{Message: "SESSION_PAUSED"}), hostPaused},
		{errors.New("user_takeover"), hostTakeover},
		{errors.New("permission_denied: vm_not_running"), hostPermissionDenied},
		{errors.New("requires high-risk permission approval"), hostPermissionDenied},
		{errors.New("confirmation_denied"), hostConfirmationDenied},
		{errors.New("vm_not_running"), hostStopped},
		{errors.New("confirmation_required"), hostConfirmationRequired},
		{errors.New("unknown"), hostOther},
	} {
		if got := classifyHostError(tc.err); got != tc.want {
			t.Errorf("%v: got %v, want %v", tc.err, got, tc.want)
		}
	}
}
