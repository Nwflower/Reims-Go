package selfupdate_test

import (
	"runtime"
	"testing"

	"github.com/Nwflower/reims-go/internal/host"
	"github.com/Nwflower/reims-go/internal/selfupdate"
	"github.com/Nwflower/reims-go/internal/updatesupport"
)

func TestUpdateSupportMatchesHost(t *testing.T) {
	err := selfupdate.Supported()
	switch {
	case updatesupport.DevBuild:
		if err != selfupdate.ErrDevBuild || err != updatesupport.ErrDevBuild {
			t.Fatalf("development build returned %v, want shared ErrDevBuild", err)
		}
	case runtime.GOOS == "windows" && runtime.GOARCH == "amd64":
		if err != nil {
			t.Fatal(err)
		}
	default:
		if err == nil || err.Error() != "in-app update is only supported on Windows AMD64" {
			t.Fatalf("unsupported build returned %v", err)
		}
	}
	if update := host.Platform().Update; (update == "automatic") != (err == nil) {
		t.Fatalf("host reports %q, Supported returned %v", update, err)
	}
}
