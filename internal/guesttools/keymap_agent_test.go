package guesttools

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestGuestAgentKeymapScript(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		sh = "C:/Program Files/Git/bin/sh.exe"
		if _, err := os.Stat(sh); err != nil {
			t.Skip("POSIX sh is unavailable")
		}
	}
	agent := string(GuestAgentScript())
	start := strings.Index(agent, "apply_hidutil_carrier() {")
	end := strings.Index(agent, "load_conf() {")
	if start < 0 || end <= start || !strings.Contains(agent, `"agent_version\":`+strconv.Itoa(CurrentAgentVersion)+`,\"keymap_active\":$keymap_active`) {
		t.Fatal("missing guest keymap script or current agent version in status")
	}
	for _, input := range []string{"(null)", "(\n)", "({ HIDKeyboardModifierMappingSrc = 30064771184; HIDKeyboardModifierMappingDst = 30064771299; })"} {
		t.Run(input, func(t *testing.T) {
			t.Parallel()
			lockShellFixture(t)
			dir := t.TempDir()
			fixture := keymapShellFixture + strings.ReplaceAll(agent[start:end], "/usr/bin/hidutil", "hidutil")
			fixture += "\nprintf '%s\\n' \"$1\" > state\nsync_keymap_carrier '{}'\n"
			fixture += "[ \"$keymap_carrier_clean\" = 1 ]\nrm state\nsync_keymap_carrier '{}'\n[ ! -f state ]\n"
			cmd := exec.Command(sh, "-c", fixture, "fixture", input)
			cmd.Dir = dir
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("shell fixture: %v\n%s", err, out)
			}
			gets, err := os.ReadFile(filepath.Join(dir, "get.log"))
			if err != nil || strings.TrimSpace(string(gets)) != "get" {
				t.Fatalf("expected exactly one hidutil read: %q, %v", gets, err)
			}
			got, err := os.ReadFile(filepath.Join(dir, "set.log"))
			if strings.Contains(input, "30064771184") {
				if err != nil || strings.TrimSpace(string(got)) != `{"UserKeyMapping":[]}` {
					t.Fatalf("disable output = %q, %v", got, err)
				}
			} else if !os.IsNotExist(err) {
				t.Fatalf("empty input should require no write: %q, %v", got, err)
			}
		})
	}
	for _, teardown := range []string{"disable", "exit", "uninstall"} {
		t.Run(teardown, func(t *testing.T) {
			t.Parallel()
			lockShellFixture(t)
			dir := t.TempDir()
			fixture := keymapShellFixture + strings.ReplaceAll(agent[start:end], "/usr/bin/hidutil", "hidutil") + keymapShellExercise
			if teardown == "uninstall" {
				uninstall := string(GuestUninstallScript())
				start := strings.Index(uninstall, "apply_hidutil_carrier() {")
				end := strings.Index(uninstall, "if ! unmount_reims_shares;")
				if start < 0 || end <= start {
					t.Fatal("missing uninstall carrier cleanup")
				}
				fixture += strings.ReplaceAll(uninstall[start:end], "/usr/bin/hidutil", "hidutil")
				fixture += "\ntrap - EXIT\n"
			}
			script := filepath.Join(dir, "keymap.sh")
			if err := os.WriteFile(script, []byte(fixture), 0o600); err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command(sh, script, teardown)
			cmd.Dir = dir
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("shell fixture: %v\n%s", err, out)
			}
			data, err := os.ReadFile(filepath.Join(dir, "set.log"))
			if err != nil {
				t.Fatal(err)
			}
			lines := strings.Split(strings.TrimSpace(string(data)), "\n")
			if len(lines) != 2 {
				t.Fatalf("expected one enable and one removal, got %s", data)
			}
			for i, line := range lines {
				var result struct {
					Mappings []struct {
						Src uint64 `json:"HIDKeyboardModifierMappingSrc"`
						Dst uint64 `json:"HIDKeyboardModifierMappingDst"`
					} `json:"UserKeyMapping"`
				}
				if err := json.Unmarshal([]byte(line), &result); err != nil {
					t.Fatal(err)
				}
				want := map[uint64]uint64{0x700000039: 0x7000000E0}
				if i == 0 {
					want[0x70000006F] = 0x7000000E2
					want[0x700000070] = 0x7000000E3
					want[0x700000071] = 0x7000000E7
					want[0x700000073] = 0x7000000E6
				}
				for _, pair := range result.Mappings {
					if want[pair.Src] != pair.Dst || pair.Dst == 0 {
						t.Fatalf("unexpected pair %+v", pair)
					}
					delete(want, pair.Src)
				}
				if len(want) != 0 {
					t.Fatalf("missing mappings: %v", want)
				}
			}
		})
	}
}

const keymapShellFixture = `set -eu
PATH="/usr/bin:/bin:$PATH"
CAFFEINATE_PID=
TEXT_INPUT_PID=
CLIPBOARD_PID=
INJECT_LOCK=./injecting
keymap_active=false
keymap_applied=false
report_status() { [ "$1" = "1" ] && [ "$keymap_active" = "false" ]; }
hidutil() {
    case "$2" in
        --get) printf "get\n" >> get.log; cat state ;;
        --set)
            printf '%s\n' "$3" >> set.log
            printf '%s\n' "$3" | sed 's/{"UserKeyMapping":\[/(/; s/\]}$/)/; s/"HIDKeyboardModifierMappingSrc":/HIDKeyboardModifierMappingSrc = /g; s/,"HIDKeyboardModifierMappingDst":/; HIDKeyboardModifierMappingDst = /g' > state
            ;;
        *) return 1 ;;
    esac
}
printf '%s\n' '({' 'HIDKeyboardModifierMappingSrc = 0x700000039;' 'HIDKeyboardModifierMappingDst = 0x7000000E0;' '})' > state
`

const keymapShellExercise = `
sync_keymap_carrier '{"keymap_carrier_enabled": true}'
[ "$keymap_active" = "true" ]
sync_keymap_carrier '{"keymap_carrier_enabled":true}'
[ "$keymap_active" = "true" ]
if [ "$1" = "disable" ]; then
    sync_keymap_carrier '{"keymap_carrier_enabled":false}'
    [ "$keymap_active" = "false" ]
fi
`

func TestKeymapCarrierStatusHandshake(t *testing.T) {
	srv := NewTransportServer(nil)
	srv.RegisterVM(VMConfig{VMName: "mac", Token: "token"})
	srv.SetKeymapCarrier("mac", true)
	var statuses []bool
	srv.SetStatusChangeHandler(func(name string) {
		statuses = append(statuses, srv.Status(name, time.Minute).KeymapActive)
	})
	config := httptest.NewRequest("GET", "/v1/config", nil)
	config.Header.Set("Authorization", "Bearer token")
	w := httptest.NewRecorder()
	srv.handleConfig(w, config)
	if !strings.Contains(w.Body.String(), `"keymap_carrier_enabled":true`) {
		t.Fatalf("guest config = %s", w.Body)
	}
	for _, body := range []string{
		`{"agent_version":9,"keymap_active":true}`,
		`{"agent_version":10,"keymap_active":true}`,
		`{"agent_version":10,"keymap_active":true}`,
		`{"agent_version":10,"keymap_active":false}`,
	} {
		req := httptest.NewRequest("POST", "/v1/status", strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer token")
		w := httptest.NewRecorder()
		srv.handleStatus(w, req)
		if w.Code != 200 {
			t.Fatalf("status = %d: %s", w.Code, w.Body)
		}
	}
	if len(statuses) != 3 || statuses[0] || !statuses[1] || statuses[2] {
		t.Fatalf("callbacks = %v", statuses)
	}
}
