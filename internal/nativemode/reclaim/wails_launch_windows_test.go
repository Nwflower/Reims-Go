//go:build windows

package reclaim

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/Nwflower/reims-go/internal/nativemode/journal"
	"github.com/Nwflower/reims-go/internal/nativemode/prociso"
)

// The copied test executable records argv and exits without running any tests
// (including for roles that are not valid Go test flags).
func TestMain(m *testing.M) {
	if dir := os.Getenv("REIMS_TEST_TRUSTED_LAUNCH"); dir != "" && desktopName.MatchString(filepath.Base(os.Args[0])) {
		raw, _ := json.Marshal(os.Args[1:])
		if os.WriteFile(filepath.Join(dir, "args.json"), raw, 0600) != nil {
			os.Exit(1)
		}
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func TestLaunchPinnedDesktopImages(t *testing.T) {
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	image, err := os.ReadFile(self)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		role TrustedLaunchRole
		args []string
	}{
		{"reims-go.exe", RoleDesktopDefault, nil},
		{"reims-go-v1.2.3.exe", RoleDesktopUI, []string{"--desktop-ui"}},
	} {
		root := t.TempDir()
		t.Setenv("REIMS_TEST_TRUSTED_LAUNCH", root)
		path := filepath.Join(root, tc.name)
		if err := os.WriteFile(path, image, 0700); err != nil {
			t.Fatal(err)
		}
		digest, err := HashFileSHA256(path)
		if err != nil {
			t.Fatal(err)
		}
		pid, err := LaunchTrustedRole(path, digest, tc.role)
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		if ct, ok := journal.ProcessCreateTime100ns(pid); ok {
			err = prociso.WaitProcessExit(ctx, pid, uint64(ct))
		}
		cancel()
		if err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(filepath.Join(root, "args.json"))
		if errors.Is(err, os.ErrNotExist) {
			t.Fatal("trusted process did not start")
		}
		var got []string
		if err != nil || json.Unmarshal(data, &got) != nil || !slices.Equal(got, tc.args) {
			t.Fatalf("argv %s: %v", data, err)
		}
	}
}
