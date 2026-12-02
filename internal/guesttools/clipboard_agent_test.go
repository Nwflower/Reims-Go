package guesttools

import (
	"context"
	"crypto/sha256"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestGuestAgentClipboardScript(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if runtime.GOOS == "windows" {
		const gitSH = "C:/Program Files/Git/bin/sh.exe"
		if _, statErr := os.Stat(gitSH); statErr == nil {
			sh, err = gitSH, nil
		}
	}
	if err != nil {
		t.Skip("POSIX sh is unavailable")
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
	textInput := scriptSection(t, agent, "text_input_loop() {", "\ntext_input_loop &")
	hashing := scriptSection(t, agent, "hash_file() {", "update_desktop_link() {")
	_, mainLoop, _ := strings.Cut(agent, "\ntext_input_loop &")

	t.Run("hashing", func(t *testing.T) {
		t.Parallel()
		lockShellFixture(t)
		tmp := t.TempDir()
		data := []byte("first line\nsecond line\x00\xff")
		if err := os.WriteFile(filepath.Join(tmp, "payload"), data, 0o600); err != nil {
			t.Fatal(err)
		}
		script := filepath.Join(tmp, "hash-test.sh")
		code := "set -eu\nPATH=\"/usr/bin:/bin:$PATH\"\n" + hashing
		if runtime.GOOS == "windows" {
			// Git Bash ships sha256sum in place of macOS shasum.
			code += "shasum() { [ \"$1/$2\" = -a/256 ] || return 1; shift 2; sha256sum ${1+\"$@\"}; }\n"
		}
		code += "hash_file payload\nhash_png_file payload\n"
		if err := os.WriteFile(script, []byte(code), 0o600); err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, sh, script)
		cmd.Dir = tmp
		out, err := cmd.CombinedOutput()
		want := fmt.Sprintf("%x\n%x\n", sha256.Sum256(data), sha256.Sum256(append([]byte("png:"), data...)))
		if err != nil || string(out) != want {
			t.Fatalf("clipboard hashes: got %q, want %q, error %v", out, want, err)
		}
	})

	for _, group := range []struct {
		name  string
		cases []string
	}{
		{"download", []string{"failed_png", "failed_text", "missing_hash", "reencoded_png"}},
		{"download_during_copy", []string{
			"guest_changes_during_get", "cold_guest_changes_during_get", "cold_lock_during_get", "repeat_host_copy",
		}},
		{"upload_conflicts", []string{"conflict", "conflict_skipped_host"}},
		{"upload_errors", []string{"oversized", "disabled_upload", "post_error"}},
		{"direction_switch", []string{"guest_only_after_switch", "repeat_after_direction_switch"}},
		{"initial_sync", []string{"cold_guest_only", "cold_304"}},
		{"local_formats", []string{
			"empty_text_and_png_fallback", "unreadable_clipboard", "non_text_clipboard", "empty_text_clipboard",
		}},
		{"locking", []string{"stale_lock", "lock_during_get", "drop_during_get", "live_lock", "dead_lock"}},
		{"static_count", []string{"static_tiff", "static_png", "host_image_while_static"}},
		{"changing_count", []string{"new_local_png", "change_during_read", "change_during_get"}},
		{"count_after_write", []string{"change_after_write", "injection_restores_png"}},
		{"upload_retries", []string{"retry_conflict", "retry_server_error", "retry_transport_error"}},
		{"settled_uploads", []string{"settled_conflict", "settled_oversized", "settled_disabled"}},
		{"unavailable_count", []string{"count_unavailable", "count_invalid", "count_failed"}},
		{"read_recovery", []string{"info_failed_with_count", "failed_pbpaste", "read_failure_text"}},
		{"image_read_recovery", []string{"read_failure_png", "read_failure_tiff_export", "read_failure_tiff_sips"}},
		{"failed_download_recheck", []string{
			"recheck_failure_png", "recheck_failure_tiff_export", "recheck_failure_tiff_sips",
		}},
		{"worker", []string{"clipboard_worker", "clipboard_disabled", "clipboard_reenabled"}},
		{"input_restore", []string{
			"input_restores_text", "input_restores_png", "input_restores_empty", "input_restores_tiff",
		}},
		{"input_errors_and_conflicts", []string{
			"input_failed", "input_preserves_new_copy", "input_exits_with_lock",
		}},
	} {
		t.Run(group.name, func(t *testing.T) {
			t.Parallel()
			lockShellFixture(t)
			tmp := t.TempDir()
			script := filepath.Join(tmp, "clipboard-test.sh")
			code := "set -eu\nPATH=\"/usr/bin:/bin:$PATH\"\nnow=$(date +%s)\nrun_case() (\ncd \"$1\"\n" +
				agent[start:end] + textInput + clipboardShellFixture
			if group.name == "worker" {
				code += "\nif [ \"$1\" = clipboard_worker ]; then\ntext_input_loop &" + mainLoop + "\nfi\n"
			}
			code += "\n)\nfor scenario do\n    printf '%s\\n' \"$scenario\"\n    run_case \"$scenario\"\ndone\n"
			for _, name := range group.cases {
				if err := os.Mkdir(filepath.Join(tmp, name), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.WriteFile(script, []byte(code), 0o600); err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, sh, append([]string{script}, group.cases...)...)
			cmd.Dir = tmp
			if out, err := cmd.CombinedOutput(); err != nil {
				if ctx.Err() != nil {
					t.Fatalf("clipboard script: %v\n%s", ctx.Err(), out)
				}
				t.Fatalf("clipboard script: %v\n%s", err, out)
			}
		})
	}
}

const clipboardShellFixture = `
TMP_DIR=.
INJECT_LOCK=./injecting
DROP_INJECT_LOCK=./drop-injecting
CLIP_LOCK=./clip.lock
cur_pid=$$
REIMS_HOST_URL=http://stub
REIMS_TOKEN=token
printf A > local_value
: > calls
: > copies
: > clip_work
local_info="Unicode text"
flags=""
failure_kind=""
fail_during_get=0
get_code=200
get_hash=B
get_seq=8
get_kind=text
get_value=B
post_code=200
post_hash=C
post_seq=9
check_post_base=0

date() { [ "$1" = +%s ] && printf '%s\n' "$now"; }
read_file() {
    line=
    while IFS= read -r line; do
        printf '%s\n' "$line"
    done < "$1"
    printf '%s' "$line"
}
bump_clipboard_count() {
    if [ -f change_count ]; then
        printf '%s\n' "$(($(read_file change_count) + 1))" > change_count
    fi
}
hash_file() {
    printf 'sha\n' >> clip_work
    value=""
    IFS= read -r value < "$1" || :
    printf '%s' "$value"
}
hash_png_file() { printf 'png:'; hash_file "$1"; }
pbpaste() {
    read_file local_value
    [ "$flags" != failed_pbpaste ] && { [ "$failure_kind" != text ] || [ ! -f read_failure ]; }
}
pbcopy() {
    [ "$flags" != fail ] && [ "$flags" != input_failed ] || return 1
    if [ "$flags" = input_exits_with_lock ]; then
        exit 7
    fi
    IFS= read -r value || :
    printf '%s' "$value" > local_value
    rm -f reencoded
    printf 'text\n' >> copies
    bump_clipboard_count
}
osascript() {
    case "$2" in
        JavaScript)
            expect "$1/$3/$4" '-l/-e/ObjC.import("AppKit"); $.NSPasteboard.generalPasteboard.changeCount'
            [ ! -f change_count ] || read_file change_count
            case "$flags" in
                count_invalid) printf '1x\n' ;;
                count_failed) printf '12\n'; return 1 ;;
            esac
            ;;
        'clipboard info')
            printf 'info\n' >> clip_work
            [ "$flags" != unreadable_clipboard ] || return 1
            if [ -f read_failure ]; then
                case "$failure_kind" in
                    png) printf 'PNGf\n' ;;
                    tiff_*) printf 'TIFF\n' ;;
                    text) printf 'Unicode text\n' ;;
                esac
            elif [ -f reencoded ]; then
                printf 'PNGf\n'
            elif [ "$flags" = input_restores_tiff ] && [ -s copies ]; then
                printf 'Unicode text\n'
            elif [ -s local_value ] && [ "$local_info" = input ]; then
                printf 'Unicode text\n'
            else
                printf '%s\n' "$local_info"
            fi
            ;;
        'set fp to open for access'*)
            case "$6" in
                *PNGf*)
                    [ -f reencoded ] || return 1
                    read_file local_value > "$out_file"
                    if [ "$flags" = change_during_read ] ||
                        { [ "$flags" = change_after_write ] && [ -f wrote_png ]; }; then
                        printf C > local_value
                        bump_clipboard_count
                    fi
                    ;;
                *TIFF*)
                    [ "$failure_kind" != tiff_export ] || [ ! -f read_failure ] || return 1
                    printf 'tiff' > "$tiff_tmp"
                    ;;
            esac
            ;;
        'set the clipboard'*)
            [ "$flags" != fail ] || return 1
            case "$2" in
                *'as TIFF picture'*) read_file "$TMP_DIR/txt_clip_bak" > local_value; : > restored_tiff; return ;;
                *txt_clip_bak*) read_file "$TMP_DIR/txt_clip_bak" > local_value ;;
                *) printf 'B-reencoded' > local_value ;;
            esac
            : > reencoded
            : > wrote_png
            bump_clipboard_count
            ;;
    esac
}
sips() {
    printf 'sips\n' >> clip_work
    : > sips_called
    [ "$failure_kind" != tiff_sips ] || [ ! -f read_failure ] || return 1
    printf 'tiff-converted' > "$6"
}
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
    case "$url" in
        */v1/config)
            printf 'config\n' >> config_calls
            if [ "$flags" = reenable ] && [ "$(read_file config_calls)" = config ]; then
                printf '{"clipboard_enabled":false}'
            else
                printf '{"clipboard_enabled":true}'
            fi
            return
            ;;
        */v1/text-input\?wait=25)
            printf 'X-Input-Id: 4\r\n' > "$headers"
            printf injected > "$output"
            : > input_polled
            printf '200'
            return
            ;;
        */v1/text-input/ack\?id=4)
            [ -d "$CLIP_LOCK" ] || exit 1
            inject_lock_active || exit 1
            printf 'ack\n' >> calls
            if [ "$flags" = input_preserves_new_copy ]; then
                printf new > local_value
            fi
            return
            ;;
    esac
    [ ! -d "$CLIP_LOCK" ] || exit 1
    if [ "$method" = POST ]; then
        printf '%s %s\n' "$method" "$base" >> calls
        if [ "$check_post_base" = 1 ] && [ "$get_code" != 204 ] && [ "$base" != "X-Clip-Base-Seq: $get_seq" ]; then
            printf 'X-Clip-Seq: %s\r\n' "$get_seq" > "$headers"
            printf '409'
            return
        fi
        if [ "$post_code" = 200 ]; then
            read_file "$body" > host_value
        fi
        printf 'X-Clip-Hash: %s\r\nX-Clip-Seq: %s\r\n' "$post_hash" "$post_seq" > "$headers"
        [ "$post_code" != 000 ] || return 1
        printf '%s' "$post_code"
    else
        printf '%s %s\n' "$method" "$url" >> calls
        printf 'X-Clip-Hash: %s\r\nX-Clip-Seq: %s\r\nX-Clip-Kind: %s\r\n' "$get_hash" "$get_seq" "$get_kind" > "$headers"
        printf '%s' "$get_value" > "$output"
        if [ "$fail_during_get" = 1 ]; then
            printf C > local_value
            : > read_failure
            bump_clipboard_count
        elif [ "$flags" = guest_change ]; then
            printf C > local_value
            bump_clipboard_count
        elif [ "$flags" = inject_during_get ]; then
            date +%s > "$INJECT_LOCK"
            printf injected > local_value
        elif [ "$flags" = drop_during_get ]; then
            : > "$DROP_INJECT_LOCK"
            printf injected > local_value
        fi
        case "$flags:$url" in
            repeat_after_switch:*'?since=B&wait=2&accept=image') printf 304 ;;
            *) printf '%s' "$get_code" ;;
        esac
    fi
}
expect() {
    if [ "$1" != "$2" ]; then
        printf 'expected <%s>, got <%s>\n' "$2" "$1" >&2
        cat calls >&2
        exit 1
    fi
}
expect_call() {
    while IFS= read -r line; do
        case "$1:$line" in
            -Fx:"$2"|-F:*"$2"*) return 0 ;;
        esac
    done < calls
    printf 'missing call <%s>\n' "$2" >&2
    cat calls >&2
    exit 1
}
methods() {
    separator=
    while read -r method rest; do
        printf '%s%s' "$separator" "$method"
        separator=,
    done < calls
}

case "$1" in
    read_failure_*)
        failure_kind="${1#read_failure_}"
        get_code=304
        printf '11\n' > change_count
        : > read_failure
        sync_clipboard
        expect "$synced_local_cc/$last_local_hash" /empty
        expect "$(methods)" GET
        rm read_failure
        case "$failure_kind" in
            png) : > reencoded; post_hash=png:A; expected_value=A ;;
            tiff_*) local_info=TIFF; post_hash=png:tiff-converted; expected_value=tiff-converted ;;
            text) post_hash=A; expected_value=A ;;
        esac
        sync_clipboard
        expect "$(methods)/$(read_file host_value)/$synced_local_cc/$last_local_hash" "GET,POST/$expected_value/11/$post_hash"
        ;;
    recheck_failure_*)
        failure_kind="${1#recheck_failure_}"
        fail_during_get=1
        : > local_value
        printf '11\n' > change_count
        sync_clipboard
        expect "$synced_local_cc/$last_local_hash/$last_server_hash/$last_server_seq" /empty//8
        expect "$(methods)/$(read_file local_value)/$(read_file change_count)" GET/C/12
        [ ! -s copies ]
        [ ! -d "$CLIP_LOCK" ]
        ;;
    static_tiff|static_png|host_image_while_static|new_local_png|change_during_read|change_during_get|change_after_write|injection_restores_png|retry_*|settled_*|count_*|info_failed_with_count)
        get_code=304
        : > reencoded
        printf '11\n' > change_count
        case "$1" in
            static_tiff|host_image_while_static)
                rm reencoded
                local_info=TIFF
                ;;
            count_unavailable|count_invalid|count_failed)
                rm change_count
                flags="$1"
                ;;
            info_failed_with_count) flags=unreadable_clipboard ;;
            change_during_read) flags="$1" ;;
        esac
        sync_clipboard
        case "$1" in
            static_tiff|host_image_while_static)
                expect "$(paste -sd ',' clip_work)" info,sips,sha
                expect "$synced_local_cc/$synced_local_kind/$last_local_hash" 11/png/png:tiff-converted
                ;;
            count_*)
                expect "$(paste -sd ',' clip_work)" info,sha
                expect "$synced_local_cc" ""
                ;;
            info_failed_with_count)
                expect "$(paste -sd ',' clip_work)" info
                expect "$synced_local_cc/$last_local_hash" /empty
                ;;
            change_during_read)
                expect "$(paste -sd ',' clip_work)" info,sha
                expect "$synced_local_cc/$last_local_hash/$(read_file change_count)" /png:A/12
                ;;
            *)
                expect "$(paste -sd ',' clip_work)" info,sha
                expect "$synced_local_cc/$synced_local_kind/$last_local_hash" 11/png/png:A
                ;;
        esac
        : > clip_work
        case "$1" in
            static_tiff|static_png)
                sync_clipboard
                sync_clipboard
                [ ! -s clip_work ]
                expect "$(methods)" GET,GET,GET
                ;;
            host_image_while_static|change_after_write)
                get_code=200
                get_kind=png
                get_hash=png:B
                if [ "$1" = change_after_write ]; then flags="$1"; fi
                sync_clipboard
                expect "$(paste -sd ',' clip_work)" info,sha
                if [ "$1" = host_image_while_static ]; then
                    expect "$synced_local_cc/$last_local_hash" 12/png:B-reencoded
                    get_code=304
                    : > clip_work
                    sync_clipboard
                    [ ! -s clip_work ]
                    expect "$(methods)" GET,GET,GET
                else
                    expect "$synced_local_cc/$last_local_hash/$(read_file change_count)" /png:B-reencoded/13
                    flags=""
                    : > clip_work
                    sync_clipboard
                    expect "$(paste -sd ',' clip_work)" info,sha
                    expect "$(methods)/$(read_file host_value)/$synced_local_cc" GET,GET,POST/C/13
                fi
                ;;
            change_during_get)
                get_code=200
                flags=guest_change
                sync_clipboard
                expect "$(paste -sd ',' clip_work)" info,sha
                expect "$synced_local_cc/$last_local_hash/$(read_file local_value)" /png:A/C
                flags=""
                sync_clipboard
                expect "$(methods)/$(read_file host_value)/$synced_local_cc" GET,GET,POST/C/12
                ;;
            new_local_png|change_during_read|info_failed_with_count)
                flags=""
                if [ "$1" = new_local_png ]; then
                    printf C > local_value
                    bump_clipboard_count
                fi
                post_hash=png:C
                sync_clipboard
                expect "$(paste -sd ',' clip_work)" info,sha
                expect "$(methods)/$(read_file host_value)/$synced_local_cc" "GET,POST/$(read_file local_value)/$(read_file change_count)"
                ;;
            injection_restores_png)
                flags=input_restores_png
                load_conf() { if [ -f input_polled ]; then exit; fi; }
                (text_input_loop)
                expect "$(read_file local_value)/$(read_file change_count)" A/13
                : > clip_work
                sync_clipboard
                expect "$(paste -sd ',' clip_work)" info,sha
                expect "$(methods)/$synced_local_cc" GET,ack,GET/13
                : > clip_work
                sync_clipboard
                [ ! -s clip_work ]
                ;;
            retry_*|settled_*)
                printf C > local_value
                bump_clipboard_count
                case "$1" in
                    retry_conflict|settled_conflict) post_code=409 ;;
                    retry_server_error) post_code=500 ;;
                    retry_transport_error) post_code=000 ;;
                    settled_oversized) post_code=413 ;;
                    settled_disabled) post_code=204; get_code=204 ;;
                esac
                if [ "$1" = settled_conflict ]; then get_hash=""; fi
                sync_clipboard
                expect "$(paste -sd ',' clip_work)" info,sha
                : > clip_work
                post_code=200
                post_hash=png:C
                case "$1" in
                    retry_*)
                        expect "$synced_local_cc/$last_local_hash" /png:A
                        sync_clipboard
                        expect "$(paste -sd ',' clip_work)" info,sha
                        expect "$(methods)/$(read_file host_value)" GET,POST,GET,POST/C
                        ;;
                    settled_*)
                        expect "$synced_local_cc/$last_local_hash" 12/png:C
                        sync_clipboard
                        [ ! -s clip_work ]
                        expect "$(methods)" GET,POST,GET,GET
                        ;;
                esac
                expect "$synced_local_cc/$last_local_hash" 12/png:C
                ;;
            count_*)
                sync_clipboard
                sync_clipboard
                expect "$(paste -sd ',' clip_work)" info,sha,info,sha
                expect "$(methods)/$synced_local_cc" GET,GET,GET/
                ;;
        esac
        ;;
    failed_png|failed_text|missing_hash)
        [ "$1" != failed_png ] || get_kind=png
        last_local_hash=A
        last_server_hash=A
        last_server_seq=7
        if [ "$1" = missing_hash ]; then
            get_hash=""
        else
            flags=fail
        fi
        sleep() { expect "$1" 2; [ ! -d "$CLIP_LOCK" ]; printf 'backoff\n' >> sleeps; }
        sync_clipboard
        sync_clipboard
        expect "$(methods)" GET,GET
        expect "$(paste -sd ',' sleeps)" backoff,backoff
        expect "$last_local_hash/$last_server_hash/$last_server_seq/$(read_file local_value)" A/A/7/A
        ;;
    reencoded_png)
        get_kind=png
        get_hash=png:B
        sync_clipboard
        expect "$last_local_hash/$last_server_hash/$last_server_seq" png:B-reencoded/png:B/8
        get_code=304
        sync_clipboard
        expect "$(methods)" GET,GET
        expect_call -F 'since=png:B&'
        ;;
    guest_changes_during_get|cold_guest_changes_during_get)
        if [ "$1" = guest_changes_during_get ]; then
            last_local_hash=A
            last_server_hash=A
            last_server_seq=7
        fi
        previous_server_hash="$last_server_hash"
        flags=guest_change
        check_post_base=1
        sync_clipboard
        expect "$last_local_hash/$last_server_hash/$last_server_seq/$(read_file local_value)" "A/$previous_server_hash/8/C"
        flags=""
        sync_clipboard
        expect "$(methods)" GET,POST
        expect_call -Fx 'POST X-Clip-Base-Seq: 8'
        expect "$last_local_hash/$last_server_hash/$last_server_seq/$(read_file local_value)/$(read_file host_value)" C/C/9/C/C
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
        expect_call -Fx 'POST X-Clip-Base-Seq: 7'
        expect_call -F 'since=old-remote&'
        case "$1" in
            conflict_skipped_host)
                expect "$last_local_hash/$last_server_hash/$last_server_seq/$(read_file local_value)" A/old-remote/8/A
                sync_clipboard
                expect "$(methods)" POST,GET,GET
                expect "$(read_file host_value)" host-image
                printf C > local_value
                sync_clipboard
                expect "$(methods)" POST,GET,GET,POST
                expect_call -Fx 'POST X-Clip-Base-Seq: 8'
                expect "$last_local_hash/$last_server_hash/$last_server_seq/$(read_file host_value)" C/C/9/C
                ;;
            disabled_upload)
                expect "$last_local_hash/$last_server_hash/$last_server_seq/$(read_file local_value)" A/old-remote/7/A
                ;;
            *)
                expect "$last_local_hash/$last_server_hash/$last_server_seq/$(read_file local_value)" B/B/8/B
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
        expect_call -Fx 'POST X-Clip-Base-Seq: 8'
        expect "$(read_file host_value)" C
        sync_clipboard
        expect "$(methods)" GET,POST,GET
        expect "$last_local_hash/$last_server_hash/$last_server_seq" C/C/
        ;;
    repeat_after_direction_switch)
        sync_clipboard
        get_code=204
        sync_clipboard
        expect "$last_local_hash/$last_server_hash/$last_server_seq" B/B/
        printf C > local_value
        post_code=204
        get_code=200
        get_seq=9
        flags=repeat_after_switch
        sync_clipboard
        expect "$(methods)" GET,GET,POST,GET
        expect "$(tail -n 1 calls)" 'GET http://stub/v1/clipboard?since=&wait=2&accept=image'
        expect "$last_local_hash/$last_server_hash/$last_server_seq/$(read_file local_value)" B/B/9/B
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
        expect_call -Fx "$expected_base"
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
            expect_call -Fx 'POST X-Clip-Base-Seq: 9'
            expect "$last_local_hash/$last_server_hash/$last_server_seq/$(read_file host_value)" D/D/11/D
        fi
        ;;
    empty_text_and_png_fallback)
        local_info="Unicode text, PNGf, TIFF"
        : > local_value
        expect "$(read_local_clipboard ./clip_in)" png
        expect "$(read_file ./clip_in)" tiff-converted
        ;;
    repeat_host_copy)
        sync_clipboard
        get_seq=9
        sync_clipboard
        expect "$(read_file copies)" text
        expect "$last_local_hash/$last_server_hash/$last_server_seq" B/B/9
        expect_call -Fx 'GET http://stub/v1/clipboard?since=B&wait=2&accept=image&since_seq=8'
        get_seq=10
        printf C > local_value
        post_code=409
        sync_clipboard
        expect "$(methods)" GET,GET,POST,GET
        expect_call -Fx 'GET http://stub/v1/clipboard?since=B&wait=2&accept=image&since_seq=9'
        expect "$last_local_hash/$last_server_hash/$last_server_seq/$(read_file local_value)" B/B/10/B
        ;;
    stale_lock)
        printf '1\n' > "$INJECT_LOCK"
        sync_clipboard
        [ ! -f "$INJECT_LOCK" ]
        expect "$(read_file local_value)" B
        printf A > local_value
        : > "$INJECT_LOCK"
        sleep() { expect "$1" 1; }
        sync_clipboard
        expect "$(methods)" GET
        [ -f "$INJECT_LOCK" ]
        touch -t 200001010000 "$INJECT_LOCK"
        post_code=409
        sync_clipboard
        [ ! -f "$INJECT_LOCK" ]
        expect "$(read_file local_value)" B
        ;;
    cold_lock_during_get)
        flags=inject_during_get
        sync_clipboard
        expect "$last_local_hash/$last_server_hash/$last_server_seq" A//
        rm -f "$INJECT_LOCK"
        flags=""
        printf C > local_value
        sync_clipboard
        expect "$(methods)" GET,POST
        expect "$last_local_hash/$last_server_hash/$last_server_seq/$(read_file host_value)" C/C/9/C
        ;;
    lock_during_get|drop_during_get)
        last_server_hash=A
        last_server_seq=7
        last_local_hash=A
        flags=inject_during_get
        if [ "$1" = drop_during_get ]; then flags=drop_during_get; fi
        sync_clipboard
        expect "$last_local_hash/$last_server_hash/$last_server_seq/$(read_file local_value)" A/A/7/injected
        expect "$(methods)" GET
        [ ! -s copies ]
        ;;
    live_lock)
        (
            cur_pid=$(sh -c 'echo $PPID')
            acquire_clip_lock
            printf '1\n' > "$CLIP_LOCK/at"
            printf '%s:1\n' "$cur_pid" > "$INJECT_LOCK"
            : > ready
            waits=0
            while [ ! -f checked ] && [ "$waits" -lt 250 ]; do
                sleep 0.02
                waits=$((waits + 1))
            done
            release_clip_lock
        ) &
        holder=$!
        trap 'kill "$holder" 2>/dev/null || true; wait "$holder" 2>/dev/null || true' EXIT
        waits=0
        while [ ! -f ready ] && [ "$waits" -lt 250 ]; do
            sleep 0.02
            waits=$((waits + 1))
        done
        [ -f ready ]
        [ "$(read_file "$CLIP_LOCK/pid")" != "$$" ]
        inject_lock_active
        sleep() { expect "$1" 1; }
        sync_clipboard
        [ -d "$CLIP_LOCK" ]
        [ -f "$INJECT_LOCK" ]
        [ ! -s calls ]
        : > checked
        wait "$holder"
        trap - EXIT
        if inject_lock_active; then exit 1; fi
        [ ! -f "$INJECT_LOCK" ]
        ;;
    dead_lock)
        (cur_pid=$(sh -c 'echo $PPID'); acquire_clip_lock)
        [ -d "$CLIP_LOCK" ]
        dead_pid=$(read_file "$CLIP_LOCK/pid")
        if kill -0 "$dead_pid" 2>/dev/null; then exit 1; fi
        mkdir "$CLIP_LOCK.reaping.$dead_pid"
        sync_clipboard
        expect "$(read_file local_value)" B
        [ ! -d "$CLIP_LOCK" ]
        [ ! -d "$CLIP_LOCK.reaping.$dead_pid" ]
        ;;
    unreadable_clipboard|non_text_clipboard|empty_text_clipboard|failed_pbpaste)
        flags="$1"
        case "$1" in
            non_text_clipboard) local_info="picture" ;;
            empty_text_clipboard)
                : > local_value
                printf '11\n' > change_count
                ;;
        esac
        last_local_hash=previous
        get_code=304
        sync_clipboard
        expect "$(read_local_clipboard ./clip_in)" empty
        expect "$(methods)" GET
        [ ! -f host_value ]
        if [ "$1" = empty_text_clipboard ]; then
            last_local_hash=empty
            sync_clipboard
            expect "$synced_local_cc/$last_local_hash" 11/empty
        fi
        ;;
    clipboard_worker)
        text_input_loop() { :; }
        drop_events_loop() { :; }
        load_conf() { :; }
        sync_clipboard() { printf 'clip\n' >> calls; exit; }
        apply_host_config() { :; }
        ensure_webdav_mount() {
            wait "$CLIPBOARD_PID" || expect "$?" 127
            expect "$(read_file calls)" clip
            exit
        }
        ;;
    clipboard_disabled)
        printf '0\n' > clip_enabled
        load_conf() { printf 'conf\n' >> calls; }
        sleep() { expect "$1" 3; printf '1\n' > clip_enabled; }
        sync_clipboard() { expect "$(methods)" conf,conf; exit; }
        clipboard_loop
        ;;
    clipboard_reenabled)
        printf '0\n' > clip_enabled
        flags=reenable
        load_conf() { :; }
        sleep() { expect "$1" 3; expect "$(read_file clip_enabled)" 0; }
        sync_clipboard() {
            expect "$(paste -sd ',' config_calls)" config,config
            expect "$(read_file clip_enabled)" 1
            exit
        }
        clipboard_loop
        ;;
    input_*)
        flags="$1"
        local_info=input
        case "$1" in
            input_restores_empty) : > local_value ;;
            input_restores_png) : > reencoded ;;
            input_restores_tiff) local_info=TIFF ;;
        esac
        load_conf() {
            if [ -f input_polled ]; then
                [ ! -f "$INJECT_LOCK" ]
                exit
            fi
        }
        status=0
        (text_input_loop) || status=$?
        [ ! -f "$INJECT_LOCK" ]
        [ ! -d "$CLIP_LOCK" ]
        case "$1" in
            input_exits_with_lock)
                expect "$status" 7
                [ ! -s calls ]
                ;;
            input_failed)
                expect "$status" 0
                expect "$(read_file local_value)" A
                [ ! -s calls ] && [ ! -s copies ]
                ;;
            *)
                expect "$status" 0
                expect "$(read_file calls)" ack
                case "$1" in
                    input_restores_text) expect "$(read_file local_value)" A ;;
                    input_restores_png)
                        [ -f reencoded ]
                        expect "$(read_file local_value)" A
                        ;;
                    input_restores_empty) [ ! -s local_value ] ;;
                    input_restores_tiff)
                        [ -f restored_tiff ]
                        [ ! -f sips_called ]
                        expect "$(read_file local_value)" tiff
                        ;;
                    input_preserves_new_copy) expect "$(read_file local_value)" new ;;
                esac
                ;;
        esac
        ;;
esac
`
