package guesttools

const clipboardShellFixtureHarness = `
TMP_DIR=.
APP_DIR=.
DROP_MOUNT=./drop_mount
CLIP_CACHE=./clip_cache
INJECT_LOCK=./injecting
DROP_INJECT_LOCK=./drop-injecting
CLIP_LOCK=./clip.lock
cur_pid=$$
REIMS_HOST_URL=http://stub
REIMS_TOKEN=token
REIMS_VM="Mac VM"
printf owned > mount_owner
printf A > local_value
: > calls
: > copies
: > clip_work
local_info="Unicode text"
flags=""
permission_choice=""
failure_kind=""
fail_during_get=0
get_code=200
get_hash=B
get_seq=8
get_kind=text
get_value=B
get_receipt=""
post_code=200
post_hash=C
post_seq=9
check_post_base=0
offer_ack=0
offer_recheck=0
ack_hash=aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa
ack_nonce=ABCDEFGHIJKLMNOPQRSTUVWXYZ

# MSYS cannot apply RLIMIT_FSIZE. The fixture still verifies the archive and HTTP flow.
case "${OSTYPE:-}" in
    msys*) ulimit() { [ "$1" = -f ] && [ "$2" -gt 0 ]; } ;;
esac

date() { [ "$1" = +%s ] && printf '%s\n' "$now"; }
# Retry backoffs need no wall time. Keep the real delay for cross-process
# synchronization below and let scenarios assert their own backoff policy.
sleep() { case "$1" in 1|2|3|5) : ;; *) command sleep "$1" ;; esac; }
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
hash_files_file() { printf 'files:'; read_file "$1"; }
urlencode() { [ "$1" = "$REIMS_VM" ] && printf 'Mac%%20VM'; }
is_reims_dav_mounted() {
    [ "$1" = "$DROP_MOUNT" ] && [ "$2" = '/dav-drop/Mac%20VM/' ] && [ "$(read_file mount_owner)" = owned ]
}
ensure_drop_webdav_mount() {
    echo ensure >> mounts
    if [ ! -s mount_owner ]; then printf owned > mount_owner; fi
}
unmount_shared_folder() { echo unmount >> mounts; : > mount_owner; }
drop_mount_readable() {
    printf 'check\n' >> permission_checks
    return 2
}
pbpaste() {
    case "$flags" in
        inject_read) : > "$INJECT_LOCK" ;;
        inject_finish)
            : > "$INJECT_LOCK"
            printf 'temporary IME text'
            mv -f "$INJECT_LOCK" "$INJECT_LOCK.completed"
            return
            ;;
    esac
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
    if [ "$flags" = probe_after_write ]; then : > probe_failed; fi
}
osascript() {
    case "$2" in
        JavaScript)
            if [ "$3" = -e ]; then
                expect "$1/$3/$4" '-l/-e/ObjC.import("AppKit"); $.NSPasteboard.generalPasteboard.changeCount'
                if [ "$flags" = typed_files ] && [ -f test-pasteboard.json ]; then
                    node -p 'require("./test-pasteboard.json").changeCount'
                elif [ -f change_count ]; then
                    read_file change_count
                fi
                case "$flags" in
                    count_invalid) printf '1x\n' ;;
                    count_failed) printf '12\n'; return 1 ;;
                esac
                return
            fi
            [ "$1" = -l ] && [ "$3" = "$APP_DIR/drop-resolve.js" ] || return 1
            case "$4" in
                read-clip-files)
                    if [ "$flags" = failed_file_probe ]; then return 1; fi
                    if [ "$flags" = typed_files ]; then
                        node "$PASTEBOARD_FIXTURE" "$3" read-clip-files
                    else
                        read_file local_value
                    fi
                    ;;
                write-clip-files)
                    { [ "$6" = "$DROP_MOUNT" ] || [ "$6/${8:-}" = "$CLIP_CACHE/cache" ]; } &&
                        [ "$(read_file "$5")" = "$get_value" ] || return 1
                    if [ -n "$permission_choice" ]; then
                        [ -d "$CLIP_LOCK" ] || exit 1
                        printf '%s %s\n' "$6" "$7" >> permission_writes
                    fi
                    echo write >> writes
                    if [ "$flags" = typed_files ]; then
                        node "$PASTEBOARD_FIXTURE" "$3" write-clip-files "$5" "$6" "$7" "${8:-}" || return 1
                        : > file_clip
                    elif [ "$flags" = stale ] || { [ "$flags" = heal ] && [ ! -f mounts ]; }; then
                        echo remount
                    else
                        printf 'file:///shared/item' > local_value
                        : > file_clip
                        bump_clipboard_count
                        echo ok
                    fi
                    ;;
                probe-mount)
                    [ ! -d "$CLIP_LOCK" ] || exit 1
                    expect "$#/$5" "5/$DROP_MOUNT"
                    printf '%s\n' "$permission_choice" >> permission_prompts
                    case "$permission_choice" in
                        deny) printf 'denied\n' ;;
                        allow|allow_changed)
                            printf '{}\n' > test-hosted-probe-errors.json
                            if [ "$permission_choice" = allow_changed ]; then
                                printf '%s\n' '{"changeCount":2,"items":[{"public.utf8-plain-text":"new guest copy"}]}' > test-pasteboard.json
                            fi
                            printf 'ok\n'
                            ;;
                        *) return 1 ;;
                    esac
                    ;;
                clip-manifest-id|validate-clip-archive)
                    node "$PASTEBOARD_FIXTURE" "$3" "$4" "$5" "${6:-}" ;;
                local-clip-paths)
                    [ "$flags" != hosted_upload ] || return 0
                    if [ "$flags" = changed_upload ]; then printf '2\n' > change_count; fi
                    printf '%s\n' "$PWD/guest files/a.txt" "$PWD/guest tree" ;;
                *) return 1 ;;
            esac
            ;;
        'clipboard info')
            printf 'info\n' >> clip_work
            [ "$flags" != unreadable_clipboard ] || return 1
            if [ -f probe_failed ]; then
                printf 'Unicode text\n'
                return 1
            elif [ -f file_clip ]; then
                printf '«class furl», Unicode text\n'
            elif [ -f read_failure ]; then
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
            if [ "$flags" = probe_after_write ]; then : > probe_failed; fi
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
    auth=""
    method=GET
    headers=""
    accept=""
    output=""
    base=""
    request_ack=""
    acknowledged_seq=""
    acknowledged_hash=""
    acknowledged_generation=""
    acknowledged_request=""
    receipt_capability=""
    receipt_request=""
    body=""
    archive_upload=""
    url=""
    while [ "$#" -gt 0 ]; do
        case "$1" in
            -K)
                [ "$2" = - ] || exit 1
                IFS= read -r auth || exit 1
                if IFS= read -r extra || [ -n "$extra" ]; then exit 1; fi
                shift
                ;;
            -X) method="$2"; shift ;;
            -D) headers="$2"; shift ;;
            -o) output="$2"; shift ;;
            --data-binary) body="${2#@}"; shift ;;
            --upload-file) archive_upload="$2"; shift ;;
            -H)
                case "$2" in
                    'Authorization: Bearer '*) exit 1 ;;
                    'X-Clip-Base-Seq: '*) base="$2" ;;
                    'X-Reims-Clipboard-Ack: '*) request_ack="${2#*: }" ;;
                    'X-Clip-Seq: '*) acknowledged_seq="${2#*: }" ;;
                    'X-Clip-Hash: '*) acknowledged_hash="${2#*: }" ;;
                    'X-Reims-Clipboard-Generation: '*) acknowledged_generation="${2#*: }" ;;
                    'X-Reims-Clipboard-Request: '*) acknowledged_request="${2#*: }" ;;
                    'X-Reims-Clipboard-File-Receipt: '*) receipt_capability="$2" ;;
                    'X-Reims-Clipboard-File-Request: '*) receipt_request="${2#*: }" ;;
                    'Accept: '*) accept="$2" ;;
                esac
                shift
                ;;
            http://*) url="$1" ;;
        esac
        shift
    done
    [ "$auth" = "header = \"Authorization: Bearer $REIMS_TOKEN\"" ] || exit 1
    case "$url" in
        */v1/clipboard/files/applied)
            [ ! -d "$CLIP_LOCK" ] || exit 1
            [ "$method" = POST ] && [ -n "$get_receipt" ] || exit 1
            expect "$receipt_request/$acknowledged_seq/$acknowledged_hash" "$get_receipt/$get_seq/$get_hash"
            printf 'FILE-ACK\n' >> calls
            return ;;
        */v1/clipboard\?format=tar\&drop_id=clip-0123456789abcdef)
            [ ! -d "$CLIP_LOCK" ] || exit 1
            cp guest-fallback.tar "$output" || exit 1
            if [ -f change_during_archive ]; then
                printf '%s\n' '{"changeCount":3,"items":[{"public.utf8-plain-text":"new guest copy"}]}' > test-pasteboard.json
            fi
            printf 'DOWNLOAD %s\n' "$url" >> calls
            printf '200'
            return ;;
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
        */v1/clipboard/applied)
            [ ! -d "$CLIP_LOCK" ] || exit 1
            expect "$method/$acknowledged_seq/$acknowledged_hash/$acknowledged_generation/$acknowledged_request" \
                "POST/$get_seq/$get_hash/14/$ack_nonce"
            printf 'ACK %s\n' "$url" >> calls
            return
            ;;
    esac
    [ ! -d "$CLIP_LOCK" ] || exit 1
    if [ -n "$archive_upload" ]; then
        [ "$method" = POST ] || exit 1
        tar -tf "$archive_upload" > upload-contents || exit 1
        printf 'UPLOAD %s\n' "$base" >> calls
        if [ "$flags" = retry_archive_upload ] && [ ! -f retry_archive_once ]; then
            : > retry_archive_once
            printf '503'
        else
            printf '200'
        fi
        return
    fi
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
        if [ "$get_kind" = files ] && [ "$get_code" = 200 ] && [ "$flags" != ignore_since ] && [ "$offer_recheck" != 1 ]; then
            case "$url" in
                *"since=$get_hash&"*'&since_seq='*)
                    if [ "${url##*&since_seq=}" = "$get_seq" ]; then get_code=304; fi ;;
                *"since=$get_hash&"*) get_code=304 ;;
            esac
        fi
        if [ "$flags" = legacy_host ] && [ "$accept" != 'Accept: image/png' ]; then
            case "$url" in *'&accept=image') ;; *) get_code=304 ;; esac
        fi
        if [ "$get_code" = 204 ] && [ ! -f explicit_disabled_seq ]; then
            : > "$headers"
        else
            printf 'X-Clip-Hash: %s\r\nX-Clip-Seq: %s\r\nX-Clip-Kind: %s\r\n' "$get_hash" "$get_seq" "$get_kind" > "$headers"
            if [ "$offer_ack/$get_code" = 1/200 ]; then
                expect "$request_ack" 1
                printf 'X-Reims-Clipboard-Ack: 1\r\nX-Reims-Clipboard-Generation: 14\r\nX-Reims-Clipboard-Request: %s\r\n' "$ack_nonce" >> "$headers"
                if [ "$offer_recheck" = 1 ]; then
                    printf 'X-Reims-Clipboard-Recheck: 1\r\n' >> "$headers"
                fi
            fi
        fi
        if [ -n "$get_receipt" ] && [ "$get_code" = 200 ]; then
            expect "$receipt_capability" 'X-Reims-Clipboard-File-Receipt: 1'
            printf 'x-rEiMs-Clipboard-File-Request: %s\r\n' "$get_receipt" >> "$headers"
        fi
        printf '%s' "$get_value" > "$output"
        if [ "$fail_during_get" = 1 ]; then
            printf C > local_value
            : > read_failure
            bump_clipboard_count
        elif [ "$flags" = guest_change ]; then
            printf C > local_value
            bump_clipboard_count
        elif [ "$flags" = inject_during_get ] || [ "$flags" = inject_get ]; then
            date +%s > "$INJECT_LOCK"
            if [ "$flags" = inject_during_get ]; then printf injected > local_value; fi
        elif [ "$flags" = drop_during_get ]; then
            : > "$DROP_INJECT_LOCK"
            printf injected > local_value
        fi
        case "$flags" in
            probe_after_get) : > probe_failed ;;
            recover_probe) rm -f probe_failed ;;
            inject_finishes_get) : > "$INJECT_LOCK.completed" ;;
        esac
        case "$flags:$url" in
            repeat_after_switch:*'?since=B&wait=2&accept=image,files') printf 304 ;;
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
sync_expect_methods() { sync_clipboard; expect "$(methods)" "$1"; }
sync_expect_work() { sync_clipboard; expect "$(paste -sd ',' clip_work)" "$1"; }
sync_expect_hashes() { sync_clipboard; expect "$last_local_hash/$last_server_hash/$last_server_seq" "$1"; }

prepare_host_file() {
    flags=typed_files get_kind=files
    get_hash=bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb
    get_receipt=ABCDEFGHIJKLMNOPQRSTUVWXYZ
    get_value='{"drop_id":"clip-0123456789abcdef","items":["fallback.txt"]}'
    mkdir -p "$DROP_MOUNT/clip-0123456789abcdef"
    printf mounted > "$DROP_MOUNT/clip-0123456789abcdef/fallback.txt"
    printf '%s\n' '{"changeCount":1,"items":[{"public.utf8-plain-text":"A"}]}' > test-pasteboard.json
}

prepare_fallback_tar() {
    printf '0 1048576\n' > clip_file_config
    printf downloaded > fallback.txt
    tar -cf guest-fallback.tar fallback.txt
}

expect_downloaded_file() {
    expect "$(cat "$CLIP_CACHE/clip-0123456789abcdef/fallback.txt")" downloaded
    expect "$(read_local_clipboard readback)" files
    grep -q '/clip_cache/clip-0123456789abcdef/fallback.txt$' readback
}

wait_for_file() {
    waits=0
    while [ ! -f "$1" ] && [ "$waits" -lt 250 ]; do
        command sleep 0.02
        waits=$((waits + 1))
    done
}

methods() {
    separator=
    while read -r method rest; do
        printf '%s%s' "$separator" "$method"
        separator=,
    done < calls
}

case "$1" in
    host_files_*|host_ignores_conditional_file_retry|guest_files_*|foreign_drop_mount|probe_failure_after_files|failed_file_probe)
        if [ ! -f "$APP_DIR/drop-resolve.js" ]; then : > "$APP_DIR/drop-resolve.js"; fi
        ;;
esac

`
