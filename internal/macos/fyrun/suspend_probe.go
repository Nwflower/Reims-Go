package fyrun

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"os/exec"
	"time"

	"github.com/Nwflower/reims-go/internal/host"
)

type suspendSupport struct {
	Supported bool   `json:"supported"`
	Reason    string `json:"reason"`
}

func (s suspendSupport) allowed(err error) bool {
	if err != nil {
		log.Printf("FyRun suspend probe: %v", err)
		return false
	}
	if s.Reason != "" {
		log.Printf("FyRun suspend probe: %q", s.Reason)
	}
	return s.Supported
}

// ProbeSuspend is for offline inventory only. A running VM must report the
// capability of the engine and graphics library it actually loaded.
func ProbeSuspend(ctx context.Context, exe, dll string) bool {
	cmd := exec.CommandContext(ctx, exe, "probe", "suspend", "--gpu-dylib", dll)
	host.HideConsole(cmd)
	raw, err := cmd.Output()
	var result suspendSupport
	if err == nil {
		err = json.Unmarshal(raw, &result)
	}
	return result.allowed(err)
}

func liveSuspend(ctx context.Context, endpoint string, rpc suspendRPC) (suspendSupport, error) {
	raw, err := rpc(ctx, endpoint, "hello", map[string]int{"protocol": 1})
	if err != nil {
		return suspendSupport{}, err
	}
	var hello struct {
		Suspend *suspendSupport `json:"persistent_suspend"`
	}
	if err = json.Unmarshal(raw, &hello); err != nil {
		return suspendSupport{}, err
	}
	if hello.Suspend == nil {
		return suspendSupport{}, errors.New("missing persistent_suspend")
	}
	return *hello.Suspend, nil
}

func RunningSuspendSupported(ctx context.Context, endpoint string) bool {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	result, err := liveSuspend(ctx, endpoint, callRPC)
	return result.allowed(err)
}
