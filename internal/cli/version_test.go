package cli

import (
	"testing"

	"github.com/Nwflower/reims-go/internal/version"
)

func TestCLIVersionFlags(t *testing.T) {
	want := "reims-go " + version.Version + "\n"
	for _, args := range [][]string{
		{"version"},
		{"-v"},
		{"--version"},
	} {
		dataRoot := t.TempDir()
		fullArgs := append([]string{"--data-root", dataRoot}, args...)
		out, err := captureStdout(t, func() error {
			_, err := run(fullArgs)
			return err
		})
		if err != nil {
			t.Errorf("run(%v) error = %v", fullArgs, err)
		}
		if out != want {
			t.Errorf("run(%v) output = %q, want %q", fullArgs, out, want)
		}
	}
}
