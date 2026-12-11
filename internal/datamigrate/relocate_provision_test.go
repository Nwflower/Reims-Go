package datamigrate

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/Nwflower/reims-go/internal/macos/installer"
)

func TestRelocateFinishesPendingProvisionWipeAndAbortsOnFailure(t *testing.T) {
	t.Run("finishes_pending_wipe_before_copying", func(t *testing.T) {
		src := t.TempDir()
		dst := t.TempDir()
		vmDir := filepath.Join(src, "data", "reims", "vms", "mac1")
		if err := os.MkdirAll(vmDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(vmDir, "vm.toml"), []byte("name = \"mac1\"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(vmDir, installer.ProvisionImageFilename), []byte("secret-provision-image"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(vmDir, ".reims-go-provision-wipe"), []byte("1\n"), 0o600); err != nil {
			t.Fatal(err)
		}

		switched, err := Relocate(src, dst, func() error { return nil }, nil)
		if err != nil || !switched {
			t.Fatalf("Relocate failed: switched=%v err=%v", switched, err)
		}
		dstVM := filepath.Join(dst, "data", "reims", "vms", "mac1")
		if _, err := os.Stat(filepath.Join(dstVM, "vm.toml")); err != nil {
			t.Fatalf("expected vm.toml copied to destination: %v", err)
		}
		if installer.HasProvisionImage(dstVM) || installer.HasProvisionWipePending(dstVM) {
			t.Fatal("pending provisioning media leaked into relocated destination")
		}
	})

	t.Run("aborts_relocation_when_pending_wipe_fails", func(t *testing.T) {
		src := t.TempDir()
		dst := t.TempDir()
		vmDir := filepath.Join(src, "data", "reims", "vms", "mac2")
		// Put a directory at ProvisionImageFilename so SecureRemoveProvisionImage
		// deterministically fails with non-regular error on all platforms.
		if err := os.MkdirAll(filepath.Join(vmDir, installer.ProvisionImageFilename), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(vmDir, ".reims-go-provision-wipe"), []byte("1\n"), 0o600); err != nil {
			t.Fatal(err)
		}

		activated := false
		switched, err := Relocate(src, dst, func() error {
			activated = true
			return nil
		}, nil)
		if err == nil || switched || activated {
			t.Fatalf("expected Relocate to abort on pending wipe failure, got switched=%v activated=%v err=%v", switched, activated, err)
		}
		entries, rerr := os.ReadDir(dst)
		if rerr != nil {
			t.Fatal(rerr)
		}
		if len(entries) != 0 {
			t.Fatalf("destination should remain empty after aborted relocation, got %d entries", len(entries))
		}
	})
}
