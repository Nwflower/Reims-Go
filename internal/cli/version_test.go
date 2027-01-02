package cli

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/Nwflower/reims-go/internal/version"
)

func TestCLIVersionFlags(t *testing.T) {
	root := t.TempDir()
	t.Setenv("REIMS_GO_LOCATION_FILE", t.TempDir()) // a directory cannot be read as location.json
	t.Setenv("REIMS_GO_DATA_ROOT", root)
	if err := os.WriteFile(filepath.Join(root, "reims-go.json"), []byte("{"), 0o600); err != nil {
		t.Fatal(err)
	}
	want := "reims-go " + version.Version + "\n"
	for _, args := range [][]string{
		{"version"},
		{"-v"},
		{"--version"},
		{"--data-root", root, "version"},
	} {
		out, err := captureStdout(t, func() error {
			_, err := run(args)
			return err
		})
		if err != nil {
			t.Errorf("run(%v) error = %v", args, err)
		}
		if out != want {
			t.Errorf("run(%v) output = %q, want %q", args, out, want)
		}
	}
}

func TestVersionStillValidatesArgumentsAndIsolation(t *testing.T) {
	if _, err := run([]string{"--version", "--invalid"}); err == nil {
		t.Fatal("accepted invalid version flags")
	}
	t.Setenv("REIMS_GO_FIRST_RUN", "1")
	t.Setenv("REIMS_GO_LOCATION_FILE", "")
	if _, err := run([]string{"--version"}); err == nil {
		t.Fatal("skipped first-run isolation")
	}
}

func TestHelpPrecedesVersion(t *testing.T) {
	t.Setenv("REIMS_GO_DATA_ROOT", t.TempDir())
	usage, err := captureStdout(t, func() error {
		_, err := run([]string{"--help"})
		return err
	})
	if err != nil || usage == "" {
		t.Fatalf("help: %v", err)
	}
	for _, args := range [][]string{{"--help", "--version"}, {"--version", "--help"}, {"-v", "-h"}, {"-h", "version"}} {
		out, err := captureStdout(t, func() error {
			_, err := run(args)
			return err
		})
		if err != nil || out != usage {
			t.Fatalf("run(%v) did not show usage: %q, %v", args, out, err)
		}
	}
}
