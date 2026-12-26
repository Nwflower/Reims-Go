package vm

import (
	"context"
	"errors"
	"testing"

	"github.com/Nwflower/reims-go/internal/guesttools"
)

func TestPrefetchBootAssetsCancellationAndFallback(t *testing.T) {
	var logs []string
	log := func(s string) { logs = append(logs, s) }
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	fetch := func() error { return errors.New("network error") }
	if err := PrefetchBootAssets(ctx, false, fetch, log); err != nil || len(logs) != 0 {
		t.Fatalf("disabled: %v %v", err, logs)
	}
	if err := PrefetchBootAssets(ctx, true, fetch, log); err != nil || len(logs) != 1 {
		t.Fatalf("retry: %v %v", err, logs)
	}
	if err := PrefetchBootAssets(ctx, true, func() error { cancel(); return fetch() }, log); !errors.Is(err, context.Canceled) || len(logs) != 1 {
		t.Fatalf("canceled: %v %v", err, logs)
	}
}

func TestProvisionValidationPrecedesBridgeAndImage(t *testing.T) {
	var files []guesttools.ProvisionFile
	invalid := errors.New("bad input")
	_, err := PrepareProvision(ProvisionOptions{
		Dir: t.TempDir(), Name: "guest", InstallTools: true,
		Validate: func() error { return invalid },
		Bridge:   func() (*guesttools.Server, int, error) { t.Fatal("bridge started"); return nil, 0, nil },
		Build:    func() (string, error) { t.Fatal("image built"); return "", nil },
	}, &files)
	if !errors.Is(err, invalid) {
		t.Fatal(err)
	}
	for _, state := range []string{"running", "paused"} {
		if err := CheckProvisionTarget("guest", "dir", state, func(string) bool { return true }); err == nil {
			t.Errorf("allowed overwrite when %s", state)
		}
	}
}
