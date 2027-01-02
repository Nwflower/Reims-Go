package guesttools

import (
	"bytes"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestEmbeddedGuestScriptsLFAndPlaceholders(t *testing.T) {
	scripts := map[string][]byte{
		"guest-tools.sh":                    GuestAgentScript(),
		"Install-Reims-Tools.command":       GuestInstallScript(),
		"Uninstall-Reims-Tools.command":     GuestUninstallScript(),
		"Apply-Prevent-Sleep-pmset.command": GuestPmsetScript(),
		"Apply-Timezone.command":            []byte(guestApplyTimezone),
	}
	for name, body := range scripts {
		if len(body) == 0 {
			t.Fatalf("%s is empty", name)
		}
		if !bytes.HasPrefix(body, []byte("#!/bin/sh\n")) {
			t.Errorf("%s does not start with LF shebang", name)
		}
		if bytes.Contains(body, []byte("\r\n")) {
			t.Errorf("%s contains CRLF line endings", name)
		}
		if strings.Contains(string(body), "__REIMS_") {
			t.Errorf("%s contains unresolved placeholder token", name)
		}
	}

	files := ToolsDiskFiles(VMConfig{VMName: "test-vm", Port: 9999, Token: "tok"})
	modes := map[string]uint16{}
	for _, f := range files {
		modes[f.Name] = f.Mode
		rc, err := f.Open()
		if err != nil {
			t.Fatalf("open %s: %v", f.Name, err)
		}
		data, err := io.ReadAll(rc)
		_ = rc.Close()
		if err != nil {
			t.Fatalf("read %s: %v", f.Name, err)
		}
		if int64(len(data)) != f.Size {
			t.Errorf("%s size mismatch: got %d, header %d", f.Name, len(data), f.Size)
		}
		if bytes.Contains(data, []byte("\r\n")) {
			t.Errorf("%s on ToolsDiskFiles contains CRLF", f.Name)
		}
	}
	if modes["config"] != 0o100600 {
		t.Errorf("config mode = %o, want 0100600", modes["config"])
	}
	for _, execFile := range []string{"guest-tools.sh", "Install-Reims-Tools.command", "Uninstall-Reims-Tools.command", "Apply-Timezone.command"} {
		if modes[execFile] != 0o100755 {
			t.Errorf("%s mode = %o, want 0100755", execFile, modes[execFile])
		}
	}
}

func TestGuestShellScriptsHideBearerTokenFromCurlArgv(t *testing.T) {
	scripts := map[string]string{
		"guest-tools.sh":                    string(GuestAgentScript()),
		"Install-Reims-Tools.command":       string(GuestInstallScript()),
		"Uninstall-Reims-Tools.command":     string(GuestUninstallScript()),
		"Apply-Prevent-Sleep-pmset.command": string(GuestPmsetScript()),
		"Apply-Timezone.command":            guestApplyTimezone,
		"Apply-Host-DNS.command":            normalizeLF(string(guestApplyHostDNS)),
		"Disable-Host-DNS.command":          normalizeLF(string(guestDisableHostDNS)),
		"set-timezone.sh":                   guestTimezoneHelper,
		"file_sync.sh":                      normalizeLF(guestFileSync),
		"drop_agent.sh":                     normalizeLF(guestDropAgent),
	}
	for name, body := range scripts {
		if strings.Contains(body, `-H "Authorization: Bearer`) ||
			strings.Contains(body, `-H 'Authorization: Bearer`) ||
			strings.Contains(body, `--header "Authorization: Bearer`) ||
			strings.Contains(body, `--header 'Authorization: Bearer`) {
			t.Errorf("%s passes Bearer token in curl argv", name)
		}
	}

	sh, err := exec.LookPath("sh")
	if runtime.GOOS == "windows" {
		gitSh := filepath.Join(os.Getenv("ProgramFiles"), "Git", "bin", "sh.exe")
		if _, statErr := os.Stat(gitSh); statErr == nil {
			sh, err = gitSh, nil
		}
	}
	if err != nil {
		t.Skip("POSIX sh is unavailable")
	}
	lockShellFixture(t)
	cmd := exec.Command(sh, "-s")
	cmd.Dir = t.TempDir()
	cmd.Stdin = strings.NewReader("set -eu\n" + normalizeLF(rawGuestCurlHelpers) + `
curl() {
    [ "$1" = -K ] && [ "$2" = - ] || return 1
    for arg do
        case "$arg" in
            *"$REIMS_TOKEN"*) return 1 ;;
        esac
    done
    cat > captured
    printf '%s\n' "$3" > url
}

REIMS_TOKEN='0123456789abcdef'
reims_curl http://10.0.2.2:19847/v1/ping
[ "$(cat captured)" = 'header = "Authorization: Bearer 0123456789abcdef"' ]
[ "$(cat url)" = 'http://10.0.2.2:19847/v1/ping' ]

REIMS_TOKEN='a\b"c$HOME` + "`id`" + `\'
reims_curl http://10.0.2.2:19847/v1/config
expected='header = "Authorization: Bearer a\\b\"c$HOME` + "`id`" + `\\"'
[ "$(cat captured)" = "$expected" ]

curl() { echo "unexpected curl invocation" >&2; exit 1; }
REIMS_TOKEN=""
! reims_curl http://10.0.2.2:19847/v1/ping
REIMS_TOKEN="bad
token"
! reims_curl http://10.0.2.2:19847/v1/ping
REIMS_TOKEN="bad$(printf '\r')token"
! reims_curl http://10.0.2.2:19847/v1/ping
`)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("reims_curl helper test failed: %v\n%s", err, out)
	}
}
