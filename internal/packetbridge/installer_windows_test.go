//go:build windows

package packetbridge

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Nwflower/reims-go/internal/i18n"
)

func stubInstallerHooks(t *testing.T) {
	t.Helper()
	origAcquire := acquireInstallGuard
	origAvail := checkAvailable
	origDownload := downloadInstaller
	origVerify := verifyInstallerFile
	origExec := execInstaller
	t.Cleanup(func() {
		acquireInstallGuard = origAcquire
		checkAvailable = origAvail
		downloadInstaller = origDownload
		verifyInstallerFile = origVerify
		execInstaller = origExec
	})
}

func TestEnsureInstalledContinuesInBackgroundWhenCanceledDuringDownload(t *testing.T) {
	stubInstallerHooks(t)

	var installed atomic.Bool
	downloadStarted := make(chan struct{})
	allowFinishDownload := make(chan struct{})
	installFinished := make(chan error, 1)

	acquireInstallGuard = func() (func(), error) { return func() {}, nil }
	checkAvailable = func() error {
		if installed.Load() {
			return nil
		}
		return errors.New("not installed")
	}
	downloadInstaller = func(ctx context.Context, dst string) (string, error) {
		close(downloadStarted)
		<-allowFinishDownload
		if err := ctx.Err(); err != nil {
			return "", err
		}
		return dst, nil
	}
	verifyInstallerFile = func(string) error { return nil }
	execInstaller = func(ctx context.Context, _ string) error {
		if err := ctx.Err(); err != nil {
			installFinished <- err
			return err
		}
		installed.Store(true)
		installFinished <- nil
		return nil
	}

	ctx, cancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	go func() {
		errCh <- EnsureInstalled(ctx, t.TempDir(), nil, nil)
	}()

	<-downloadStarted
	cancel()

	var coded *i18n.CodedError
	if err := <-errCh; !errors.As(err, &coded) || coded.Code != "E_NETWORK_NPCAP_INSTALL_PENDING" {
		t.Fatalf("expected E_NETWORK_NPCAP_INSTALL_PENDING, got %v", err)
	}

	close(allowFinishDownload)
	select {
	case err := <-installFinished:
		if err != nil {
			t.Fatalf("background install failed after caller cancel: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for background install to finish")
	}
	if !installed.Load() {
		t.Fatal("expected background install to complete")
	}
	// Ensure background goroutine has released installMu before test cleanup restores hooks.
	installMu.Lock()
	installMu.Unlock()
}

func TestEnsureInstalledContinuesInBackgroundWhenCanceledBeforeLock(t *testing.T) {
	stubInstallerHooks(t)

	var installed atomic.Bool
	installFinished := make(chan error, 1)

	acquireInstallGuard = func() (func(), error) { return func() {}, nil }
	checkAvailable = func() error {
		if installed.Load() {
			return nil
		}
		return errors.New("not installed")
	}
	downloadInstaller = func(ctx context.Context, dst string) (string, error) {
		if err := ctx.Err(); err != nil {
			return "", err
		}
		return dst, nil
	}
	verifyInstallerFile = func(string) error { return nil }
	execInstaller = func(ctx context.Context, _ string) error {
		if err := ctx.Err(); err != nil {
			installFinished <- err
			return err
		}
		installed.Store(true)
		installFinished <- nil
		return nil
	}

	installMu.Lock()
	ctx, cancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	go func() {
		errCh <- EnsureInstalled(ctx, t.TempDir(), nil, nil)
	}()

	time.Sleep(20 * time.Millisecond)
	cancel()

	var coded *i18n.CodedError
	if err := <-errCh; !errors.As(err, &coded) || coded.Code != "E_NETWORK_NPCAP_INSTALL_PENDING" {
		installMu.Unlock()
		t.Fatalf("expected E_NETWORK_NPCAP_INSTALL_PENDING, got %v", err)
	}
	installMu.Unlock()

	select {
	case err := <-installFinished:
		if err != nil {
			t.Fatalf("background install failed after pre-lock cancel: %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for background install to finish")
	}
	if !installed.Load() {
		t.Fatal("expected background install to complete")
	}
	installMu.Lock()
	installMu.Unlock()
}

func TestEnsureInstalledPreCanceledContextDoesNotStartInstall(t *testing.T) {
	stubInstallerHooks(t)

	var started atomic.Bool
	acquireInstallGuard = func() (func(), error) {
		started.Store(true)
		return func() {}, nil
	}
	checkAvailable = func() error { return errors.New("not installed") }

	ctx, cancel := context.WithCancel(context.Background())
	cancel()

	err := EnsureInstalled(ctx, t.TempDir(), nil, nil)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
	if started.Load() {
		t.Fatal("expected pre-canceled context not to start installation")
	}
}
