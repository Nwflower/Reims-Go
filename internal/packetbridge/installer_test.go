package packetbridge

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Nwflower/reims-go/internal/fetch"
	"github.com/Nwflower/reims-go/internal/i18n"
)

func TestInstallCancellationDuringDownloadOnlyStopsWaiting(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	const body = "test installer"
	resume := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cancel()
		select {
		case <-resume:
		case <-time.After(5 * time.Second):
			t.Error("caller did not stop waiting for the download")
		}
		fmt.Fprint(w, body)
	}))
	defer server.Close()

	dest := filepath.Join(t.TempDir(), "installer")
	downloaded := make(chan error, 1)
	err := waitForInstall(ctx, func(installCtx context.Context) error {
		sum := fmt.Sprintf("%x", sha256.Sum256([]byte(body)))
		_, err := fetch.Resume(installCtx, server.Client(), server.URL, dest, 0, sum, nil)
		downloaded <- err
		return err
	})
	close(resume)
	var pending *i18n.CodedError
	if !errors.As(err, &pending) || pending.Key != "network.err.npcap_install_pending" || !errors.Is(err, context.Canceled) {
		t.Errorf("waitForInstall = %v, want pending", err)
	}
	select {
	case err := <-downloaded:
		if err != nil {
			t.Fatalf("background download failed: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("background download did not finish")
	}
}

func TestInstallQueuedPastCallerDeadline(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		acquired := make(chan struct{})
		err := waitForInstall(ctx, func(installCtx context.Context) error {
			<-acquired
			if err := installCtx.Err(); err != nil {
				t.Errorf("queued installation inherited caller timeout: %v", err)
			}
			return nil
		})
		close(acquired)
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("waitForInstall = %v, want caller timeout", err)
		}
	})
}

func TestInstallAlreadyCancelledDoesNotStart(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	err := waitForInstall(ctx, func(context.Context) error {
		t.Error("started installation with an already cancelled context")
		return nil
	})
	if err != context.Canceled {
		t.Fatalf("waitForInstall = %v, want context.Canceled", err)
	}
}
