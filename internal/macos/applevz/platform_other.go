//go:build !darwin

package applevz

import (
	"context"
	"errors"
	"io"
	"os"

	"github.com/Nwflower/reims-go/internal/driver"
	"github.com/Nwflower/reims-go/internal/filelock"
	"github.com/Nwflower/reims-go/internal/plugin"
)

// The read-only inventory compiles on non-Darwin hosts so data migration and
// cross-platform VM discovery still observe existing apple-vz directories.
// Execution, runner probing, and restore-image operations are Darwin-only.
const safeOpenFlags = 0

var errDarwinOnly = errors.New("Apple virtualization requires Apple silicon macOS")

func tryStatusLock(file *os.File) (bool, error) { return filelock.TryLock(file) }

func sharedFile(os.FileInfo) bool { return false }

func RunnerFile() os.FileInfo { return nil }

func RecommendedSchema(_, _ int) *plugin.SettingsSchema { return nil }

func (*Driver) CreateSchema() *plugin.SettingsSchema   { return nil }
func (*Driver) SettingsSchema() *plugin.SettingsSchema { return nil }

func (*Driver) ValidateCreate(context.Context, driver.CreateRequest) []driver.ValidationIssue {
	return []driver.ValidationIssue{{Message: errDarwinOnly.Error()}}
}

func (*Driver) Create(context.Context, driver.CreateRequest, io.Writer, io.Writer) error {
	return errDarwinOnly
}

func (*Driver) ValidateSet(context.Context, driver.SetRequest) []driver.ValidationIssue {
	return []driver.ValidationIssue{{Message: errDarwinOnly.Error()}}
}

func (*Driver) Set(context.Context, driver.SetRequest, io.Writer, io.Writer) error {
	return errDarwinOnly
}

func (*Driver) Start(context.Context, driver.StartRequest) (driver.StartResult, error) {
	return driver.StartResult{}, errDarwinOnly
}

func (*Driver) Stop(context.Context, string, bool, io.Writer, io.Writer) error {
	return errDarwinOnly
}

func (*Driver) Delete(context.Context, string, bool, io.Writer, io.Writer) error {
	return errDarwinOnly
}

func (*Driver) ShowWindow(context.Context, string) error { return errDarwinOnly }

func (*Driver) Probe(context.Context) error { return errDarwinOnly }

func (*Driver) Recommendations(context.Context) (int, int, error) { return 0, 0, errDarwinOnly }

func (*Driver) LatestRestoreImage(context.Context) (RestoreImage, error) {
	return RestoreImage{}, errDarwinOnly
}

func (*Driver) InspectRestoreImage(context.Context, string) (RestoreImage, error) {
	return RestoreImage{}, errDarwinOnly
}
