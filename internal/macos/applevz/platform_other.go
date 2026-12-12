//go:build !darwin

package applevz

import (
	"context"
	"errors"
	"os"
	"os/exec"

	"github.com/Nwflower/reims-go/internal/filelock"
)

// The shared schema and inventory compile on other platforms. Probe never
// permits runner operations there, so process and open flags are Darwin-only.
const safeOpenFlags = 0

func tryStatusLock(file *os.File) (bool, error) { return filelock.TryLock(file) }

func detachRunner(*exec.Cmd) {}

func interruptInstaller(process *os.Process) error { return process.Kill() }

func sharedFile(os.FileInfo) bool { return false }

func verifySignature(context.Context, string) error { return errors.New("Nivfold requires macOS") }
