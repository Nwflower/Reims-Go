package guesttools

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func TestGuestAgentClipboardScript(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		sh = "C:/Program Files/Git/bin/sh.exe"
		if _, err := os.Stat(sh); err != nil {
			t.Skip("POSIX sh is unavailable")
		}
	}
	agent := string(GuestAgentScript())
	start := strings.Index(agent, "read_local_clipboard() {")
	end := strings.Index(agent, "sync_files() {")
	if start < 0 || end <= start {
		t.Fatal("missing generated clipboard code")
	}
	if !regexp.MustCompile(`agent_version\\":([6-9]|[1-9][0-9]+)[,\}]`).MatchString(agent) {
		t.Fatal("clipboard sync requires agent version 6 or newer")
	}
	if !strings.Contains(agent[start:end], `-H "Content-Type: $ct" ${1+"$@"}`) {
		t.Fatal("POST must guard empty positional arguments under Bash 3.2 set -u")
	}

	for _, name := range []string{
		"failed_png", "failed_text", "reencoded_png", "guest_changes_during_get",
		"conflict", "conflict_skipped_host", "oversized", "disabled_upload", "post_error",
		"guest_only_after_switch", "cold_guest_only", "cold_304", "empty_text_and_png_fallback",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			lockShellFixture(t)
			tmp := t.TempDir()
			script := filepath.Join(tmp, "clipboard-test.sh")
			code := "set -eu\n" + agent[start:end] + clipboardShellFixture
			if err := os.WriteFile(script, []byte(code), 0o600); err != nil {
				t.Fatal(err)
			}
			cmd := exec.Command(sh, script, name)
			cmd.Dir = tmp
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Fatalf("clipboard script: %v\n%s", err, out)
			}
		})
	}
}

const clipboardShellFixture = `
PATH="/usr/bin:/bin:$PATH"
TMP_DIR=.
INJECT_LOCK=./injecting
REIMS_HOST_URL=http://stub
REIMS_TOKEN=token
printf A > local_value
: > calls
local_info="Unicode text"
flags=""
get_code=200
get_hash=B
get_seq=8
get_kind=text
get_value=B
post_code=200
post_hash=C
post_seq=9
check_post_base=0

hash_file() { cat "$1"; }
hash_png_file() { printf 'png:'; cat "$1"; }
pbpaste() { cat local_value; }
pbcopy() {
    [ "$flags" != fail ] || return 1
    cat > local_value
}
osascript() {
    case "$2" in
        'clipboard info')
            if [ -f reencoded ]; then
                printf 'PNGf\n'
            else
                printf '%s\n' "$local_info"
            fi
            ;;
        'set fp to open for access'*)
            case "$6" in
                *PNGf*)
                    [ -f reencoded ] || return 1
                    cat local_value > ./clip_in
                    ;;
                *TIFF*) printf 'tiff' > ./clip_in.tiff ;;
            esac
            ;;
        'set the clipboard'*)
            [ "$flags" != fail ] || return 1
            printf 'B-reencoded' > local_value
            : > reencoded
            ;;
    esac
}
sips() { printf 'tiff-converted' > "$6"; }
curl() {
    method=GET
    headers=""
    output=""
    base=""
    body=""
    url=""
    while [ "$#" -gt 0 ]; do
        case "$1" in
            -X) method="$2"; shift ;;
            -D) headers="$2"; shift ;;
            -o) output="$2"; shift ;;
            --data-binary) body="${2#@}"; shift ;;
            -H)
                case "$2" in
                    'X-Clip-Base-Seq: '*) base="$2" ;;
                esac
                shift
                ;;
            http://*) url="$1" ;;
        esac
        shift
    done
    if [ "$method" = POST ]; then
        printf '%s %s\n' "$method" "$base" >> calls
        if [ "$check_post_base" = 1 ] && [ "$get_code" != 204 ] && [ "$base" != "X-Clip-Base-Seq: $get_seq" ]; then
            printf 'X-Clip-Seq: %s\r\n' "$get_seq" > "$headers"
            printf '409'
            return
        fi
        if [ "$post_code" = 200 ]; then
            cat "$body" > host_value
        fi
        printf 'X-Clip-Hash: %s\r\nX-Clip-Seq: %s\r\n' "$post_hash" "$post_seq" > "$headers"
        printf '%s' "$post_code"
    else
        printf '%s %s\n' "$method" "$url" >> calls
        printf 'X-Clip-Hash: %s\r\nX-Clip-Seq: %s\r\nX-Clip-Kind: %s\r\n' "$get_hash" "$get_seq" "$get_kind" > "$headers"
        printf '%s' "$get_value" > "$output"
        if [ "$flags" = guest_change ]; then
            printf C > local_value
        fi
        printf '%s' "$get_code"
    fi
}
expect() {
    if [ "$1" != "$2" ]; then
        printf 'expected <%s>, got <%s>\n' "$2" "$1" >&2
        cat calls >&2
        exit 1
    fi
}
methods() { awk '{print $1}' calls | paste -sd ',' -; }

case "$1" in
    failed_png|failed_text)
        [ "$1" != failed_png ] || get_kind=png
        last_local_hash=A
        last_server_hash=A
        last_server_seq=7
        flags=fail
        sync_clipboard
        sync_clipboard
        expect "$(methods)" GET,GET
        expect "$last_local_hash/$last_server_hash/$last_server_seq/$(cat local_value)" A/A/7/A
        ;;
    reencoded_png)
        get_kind=png
        get_hash=png:B
        sync_clipboard
        expect "$last_local_hash/$last_server_hash/$last_server_seq" png:B-reencoded/png:B/8
        get_code=304
        sync_clipboard
        expect "$(methods)" GET,GET
        grep -F 'since=png:B&' calls
        ;;
    guest_changes_during_get)
        last_local_hash=A
        last_server_hash=A
        last_server_seq=7
        flags=guest_change
        check_post_base=1
        sync_clipboard
        expect "$last_local_hash/$last_server_hash/$last_server_seq/$(cat local_value)" A/A/8/C
        flags=""
        sync_clipboard
        expect "$(methods)" GET,POST
        grep -Fx 'POST X-Clip-Base-Seq: 8' calls
        expect "$last_local_hash/$last_server_hash/$last_server_seq/$(cat local_value)/$(cat host_value)" C/C/9/C/C
        ;;
    conflict|conflict_skipped_host|oversized|disabled_upload|post_error)
        last_local_hash=old
        last_server_hash=old-remote
        last_server_seq=7
        case "$1" in
            conflict) post_code=409 ;;
            conflict_skipped_host)
                get_code=304
                get_hash=""
                check_post_base=1
                printf host-image > host_value
                ;;
            oversized) post_code=413 ;;
            disabled_upload) post_code=204; get_code=304; get_hash=old-remote; get_seq=7 ;;
            post_error) post_code=500 ;;
        esac
        sync_clipboard
        expect "$(methods)" POST,GET
        grep -Fx 'POST X-Clip-Base-Seq: 7' calls
        grep -F 'since=old-remote&' calls
        case "$1" in
            conflict_skipped_host)
                expect "$last_local_hash/$last_server_hash/$last_server_seq/$(cat local_value)" A/old-remote/8/A
                sync_clipboard
                expect "$(methods)" POST,GET,GET
                expect "$(cat host_value)" host-image
                printf C > local_value
                sync_clipboard
                expect "$(methods)" POST,GET,GET,POST
                grep -Fx 'POST X-Clip-Base-Seq: 8' calls
                expect "$last_local_hash/$last_server_hash/$last_server_seq/$(cat host_value)" C/C/9/C
                ;;
            disabled_upload)
                expect "$last_local_hash/$last_server_hash/$last_server_seq/$(cat local_value)" A/old-remote/7/A
                ;;
            *)
                expect "$last_local_hash/$last_server_hash/$last_server_seq/$(cat local_value)" B/B/8/B
                ;;
        esac
        if [ "$1" = oversized ]; then
            get_code=304
            sync_clipboard
            expect "$(methods)" POST,GET,GET
        fi
        ;;
    guest_only_after_switch)
        sync_clipboard
        expect "$last_local_hash/$last_server_hash/$last_server_seq" B/B/8
        check_post_base=1
        get_code=204
        get_seq=9
        post_seq=10
        printf 'new host' > host_value
        printf C > local_value
        sync_clipboard
        expect "$(methods)" GET,POST
        grep -Fx 'POST X-Clip-Base-Seq: 8' calls
        expect "$(cat host_value)" C
        sync_clipboard
        expect "$(methods)" GET,POST,GET
        expect "$last_local_hash/$last_server_hash/$last_server_seq" C/C/
        ;;
    cold_guest_only|cold_304)
        get_code=204
        expected_base="POST "
        if [ "$1" = cold_304 ]; then
            get_code=304
            get_hash=""
            expected_base="POST X-Clip-Base-Seq: 8"
        fi
        sync_clipboard
        expect "$last_local_hash/$last_server_hash" A/
        printf C > local_value
        sync_clipboard
        expect "$(methods)" GET,POST
        grep -Fx "$expected_base" calls
        expect "$last_local_hash/$last_server_hash/$last_server_seq" C/C/9
        if [ "$1" = cold_guest_only ]; then
            check_post_base=1
            get_seq=10
            post_seq=11
            post_hash=D
            printf 'new host' > host_value
            printf D > local_value
            sync_clipboard
            expect "$(methods)" GET,POST,POST
            grep -Fx 'POST X-Clip-Base-Seq: 9' calls
            expect "$last_local_hash/$last_server_hash/$last_server_seq/$(cat host_value)" D/D/11/D
        fi
        ;;
    empty_text_and_png_fallback)
        local_info="Unicode text, PNGf, TIFF"
        : > local_value
        expect "$(read_local_clipboard ./clip_in)" png
        expect "$(cat ./clip_in)" tiff-converted
        ;;
esac
`
