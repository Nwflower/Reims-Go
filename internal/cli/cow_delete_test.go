package cli

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/i18n"
	"github.com/Nwflower/reims-go/internal/macos/installer"
	rt "github.com/Nwflower/reims-go/internal/runtime"
)

func TestMain(m *testing.M) {
	root := os.Getenv("REIMS_TEST_COW_DELETE_ROOT")
	if root != "" && strings.HasPrefix(strings.ToLower(filepath.Base(os.Args[0])), "reims-ctl") {
		args := os.Args[1:]
		switch {
		case len(args) == 2 && args[0] == "show" && args[1] == "parent":
			fmt.Printf("parent\n  state      stopped\n  directory  %s\n", filepath.Join(root, "parent"))
			os.Exit(0)
		case len(args) == 2 && args[0] == "list" && args[1] == "--json":
			err := json.NewEncoder(os.Stdout).Encode([]driver.VMListItem{
				{Name: "parent", Dir: filepath.Join(root, "parent"), State: "stopped"},
				{Name: "child", Dir: filepath.Join(root, "child"), State: "stopped"},
			})
			if err == nil {
				os.Exit(0)
			}
		}
		fmt.Fprintln(os.Stderr, "unexpected fixture command", args)
		os.Exit(2)
	}
	os.Exit(m.Run())
}

func TestDeleteCoWParentPreservesProvision(t *testing.T) {
	if isAppleCreateDriver(defaultCreateDriver()) {
		t.Skip("requires the Reims vGPU guest driver")
	}
	root := t.TempDir()
	cfg := config.Config{DataRoot: root, ActiveRuntime: "test-rt"}
	if err := cfg.EnsureDirs(); err != nil {
		t.Fatal(err)
	}
	regDir := filepath.Join(cfg.XDGConfigDir(), "reims-ctl")
	t.Setenv("REIMS_CTL_CONFIG_DIR", regDir)
	t.Setenv("REIMS_TEST_COW_DELETE_ROOT", root)

	write := func(path string, data []byte, mode os.FileMode) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, mode); err != nil {
			t.Fatal(err)
		}
	}
	read := func(path string) []byte {
		t.Helper()
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	rtDir := filepath.Join(cfg.RuntimesDir(), cfg.ActiveRuntime)
	manifest, err := json.Marshal(rt.Manifest{SchemaVersion: 2, Commit: cfg.ActiveRuntime, Kind: rt.DefaultKind, RuntimeAPI: "1.0.0"})
	if err != nil {
		t.Fatal(err)
	}
	write(filepath.Join(rtDir, "manifest.json"), manifest, 0o600)
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	write((rt.Installed{Dir: rtDir}).ControlPath(), read(self), 0o700)

	parent, child := filepath.Join(root, "parent"), filepath.Join(root, "child")
	regFile := filepath.Join(regDir, "vms.toml")
	registrations := []byte(fmt.Sprintf("[[vm]]\nname='parent'\ndir=%q\n[[vm]]\nname='child'\ndir=%q\n", parent, child))
	write(regFile, registrations, 0o600)
	base := filepath.Join(parent, "disk.qcow2")
	write(filepath.Join(parent, "vm.toml"), []byte("disk='disk.qcow2'\n"), 0o600)
	write(filepath.Join(child, "vm.toml"), []byte("disk='overlay.qcow2'\n"), 0o600)
	header := make([]byte, 104)
	copy(header, "QFI\xfb")
	binary.BigEndian.PutUint32(header[4:8], 3)
	write(base, header, 0o600)
	binary.BigEndian.PutUint64(header[8:16], uint64(len(header)))
	binary.BigEndian.PutUint32(header[16:20], uint32(len(base)))
	write(filepath.Join(child, "overlay.qcow2"), append(header, base...), 0o600)

	image := installer.ProvisionImagePath(parent)
	write(image, bytes.Repeat([]byte{0xe3, 0x17}, 40000), 0o600)
	hash := sha256.Sum256(read(image))
	markers := map[string][]byte{
		".reims-go-provision-staged": []byte("staged sentinel\n"),
		".reims-go-provision-ready":  []byte("ready sentinel\n"),
	}
	for name, data := range markers {
		write(filepath.Join(parent, name), data, 0o600)
	}
	pending := filepath.Join(parent, ".reims-go-provision-wipe")
	for _, hadPending := range []bool{false, true} {
		if hadPending {
			write(pending, []byte("pending sentinel\n"), 0o600)
		}
		err := cmdVM(&cfg, i18n.EnUS, []string{"delete", "--driver", driver.BuiltinReimsMacOSDriverID, "parent"}, false)
		var coded *i18n.CodedError
		if !errors.As(err, &coded) || coded.Code != "E_COW_BACKING_IN_USE" || coded.Params["clone"] != "child" {
			t.Fatalf("delete = %v, want backing-in-use for child", err)
		}
		if got := sha256.Sum256(read(image)); got != hash {
			t.Fatalf("provision SHA-256 = %x, want %x", got, hash)
		}
		for name, want := range markers {
			if !bytes.Equal(read(filepath.Join(parent, name)), want) {
				t.Fatalf("changed marker %s", name)
			}
		}
		if hadPending {
			if string(read(pending)) != "pending sentinel\n" {
				t.Fatal("changed pending-wipe marker")
			}
		} else if _, err := os.Lstat(pending); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("pending-wipe marker should be absent: %v", err)
		}
		if !bytes.Equal(read(regFile), registrations) {
			t.Fatal("changed parent or clone registration")
		}
	}
}
