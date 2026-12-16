package guesttools

const clipboardShellFixtureSyncCases = `    failed_png|failed_text|missing_hash)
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
    paste_ack_*)
        offer_ack=1
        get_hash="$ack_hash"
        get_value="$get_hash"
        printf '10\n' > change_count
        case "$1" in
            paste_ack_preapplied) printf '%s' "$get_value" > local_value ;;
            paste_ack_local_change) flags=guest_change ;;
            paste_ack_unmarked) offer_ack=0 ;;
            paste_ack_png) get_kind=png ;;
            paste_ack_unstable_png) get_kind=png; flags=change_after_write ;;
            paste_ack_without_request) ack_nonce="" ;;
        esac
        sync_clipboard
        case "$1" in
            paste_ack_text|paste_ack_preapplied)
                expect "$(methods)/$(read_file local_value)" "GET,ACK/$get_value"
                if [ "$1" = paste_ack_preapplied ]; then [ ! -s copies ]; fi
                ;;
            paste_ack_png) expect "$(methods)/$synced_local_kind" GET,ACK/png ;;
            paste_ack_local_change) expect "$(methods)/$(read_file local_value)" GET/C ;;
            *) expect "$(methods)" GET ;;
        esac
        ;;
    paste_recheck_*)
        offer_ack=1
        offer_recheck=1
        get_hash="$ack_hash"
        get_value="$get_hash"
        last_server_hash="$get_hash"
        last_server_seq="$get_seq"
        last_local_hash=guest-own
        printf '%s' "$last_local_hash" > local_value
        printf '10\n' > change_count
        case "$1" in
            paste_recheck_local_change) flags=guest_change ;;
            paste_recheck_inject) flags=inject_during_get ;;
            paste_recheck_drop) flags=drop_during_get ;;
            paste_recheck_file_receipt)
                get_kind=files
                get_value='{"drop_id":"clip-0123456789abcdef","items":["a.txt"]}'
                get_receipt=ABCDEFGHIJKLMNOPQRSTUVWXYZ
                ;;
        esac
        sync_clipboard
        [ ! -s copies ]
        case "$1" in
            paste_recheck_guest_owned|paste_recheck_file_receipt)
                expect "$(methods)/$(read_file local_value)" GET,ACK/guest-own ;;
            paste_recheck_local_change) expect "$(methods)/$(read_file local_value)" GET/C ;;
            *) expect "$(methods)" GET ;;
        esac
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
        expect "$(tail -n 1 calls)" 'GET http://stub/v1/clipboard?since=&wait=2&accept=image,files'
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
        expect_call -Fx 'GET http://stub/v1/clipboard?since=B&wait=2&accept=image,files&since_seq=8'
        get_seq=10
        printf C > local_value
        post_code=409
        sync_clipboard
        expect "$(methods)" GET,GET,POST,GET
        expect_call -Fx 'GET http://stub/v1/clipboard?since=B&wait=2&accept=image,files&since_seq=9'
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
        case "$1" in
            unreadable_clipboard|failed_pbpaste) expect "$(read_local_clipboard ./clip_in)" error ;;
            *) expect "$(read_local_clipboard ./clip_in)" empty ;;
        esac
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
