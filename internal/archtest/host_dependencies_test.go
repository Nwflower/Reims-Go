package archtest

import (
	"strings"
	"testing"

	"github.com/Nwflower/reims-go/internal/executil"
)

// Check Go's complete platform-specific dependency graph, including edges
// through third-party packages that a repository-only import walk cannot see.
func TestStandaloneHostDependencies(t *testing.T) {
	for _, platform := range []string{"windows", "linux"} {
		t.Run(platform, func(t *testing.T) {
			cmd := executil.CommandHidden(t.Context(), "go", "list", "-f", `{{.ImportPath}} {{join .Deps " "}}`,
				"./cmd/reims-host", "./internal/linux/vmmproto")
			cmd.Dir = "../.."
			cmd.Env = append(cmd.Environ(), "GOOS="+platform, "GOARCH=amd64", "CGO_ENABLED=0")
			var stderr strings.Builder
			cmd.Stderr = &stderr
			out, err := cmd.Output()
			if err != nil {
				t.Fatalf("go list: %v: %s", err, stderr.String())
			}
			lines := strings.Split(strings.TrimSpace(string(out)), "\n")
			if len(lines) != 2 {
				t.Fatalf("expected two dependency lists, got %q", out)
			}
			for _, line := range lines {
				packages := strings.Fields(line)
				if len(packages) < 2 {
					t.Fatalf("missing dependency list: %q", line)
				}
				forbidden := []string{
					modulePath + "/internal/driver",
					modulePath + "/internal/linux/vmmdriver",
					modulePath + "/internal/plugin",
					modulePath + "/internal/runtime",
					modulePath + "/internal/selfupdate",
					modulePath + "/internal/corectl",
					modulePath + "/internal/coreipc",
					modulePath + "/internal/tray",
					modulePath + "/internal/distro",
					modulePath + "/internal/version",
					modulePath + "/internal/config",
					modulePath + "/locales",
					"image/png",
					"github.com/Microsoft/go-winio",
					"github.com/klauspost/compress",
					"github.com/wailsapp/wails/v2",
				}
				if packages[0] == modulePath+"/internal/linux/vmmproto" {
					forbidden = append(forbidden, "crypto/x509", "golang.org/x/text")
				}
				for _, dep := range packages[1:] {
					for _, root := range forbidden {
						if isSubtree(dep, root) {
							t.Errorf("%s depends on %s", packages[0], dep)
						}
					}
				}
			}
		})
	}
}
