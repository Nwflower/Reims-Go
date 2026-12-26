case "$1" in
    host_files_sync_no_echo|host_files_reordered_readback|host_files_failed_write|host_files_partial_write)
        flags=typed_files get_kind=files
        get_value='{"drop_id":"clip-0123456789abcdef","items":["z file.txt","a#note.txt"]}'
        mkdir -p "$DROP_MOUNT/clip-0123456789abcdef"
        touch "$DROP_MOUNT/clip-0123456789abcdef/z file.txt" "$DROP_MOUNT/clip-0123456789abcdef/a#note.txt"
        case "$1" in
            host_files_reordered_readback) : > test-reverse-file-readback ;;
            host_files_failed_write) : > test-fail-file-write ;;
            host_files_partial_write) : > test-partial-file-write ;;
        esac
        if [ "$1" = host_files_sync_no_echo ]; then
            offer_ack=1 get_hash="$ack_hash"
        else
            printf '%s\n' '{"changeCount":17,"items":[{"public.utf8-plain-text":"A"}]}' > test-pasteboard.json
        fi
        sync_clipboard
        if [ "$1" != host_files_sync_no_echo ]; then
            expect "$last_server_hash/$last_server_seq/$file_retry_polls" /8/3
            expect "$(node -p 'require("./test-pasteboard.json").items[0]["public.utf8-plain-text"]')" A
            [ ! -d "$CLIP_LOCK" ]
            exit 0
        fi
        expect "$last_server_hash" "$get_hash"
        expect "$synced_local_cc/$synced_local_kind" 2/files
        expect "$(read_local_clipboard readback)" files
        expect "$(awk 'END {print NR}' readback)" 2
        expect "$(sed 's|^file://.*/drop_mount/clip-0123456789abcdef/||' readback)" 'z%20file.txt
a%23note.txt'
        expect "$last_local_hash" "files:$(cat readback)"
        get_code=304
        sync_expect_methods GET,ACK,GET
        expect_call -Fx "GET http://stub/v1/clipboard?since=$get_hash&wait=2&accept=image,files&since_seq=8" ;;
    host_files_receipt|host_files_both_receipts|host_files_unreadable_fallback|host_files_unreadable_fallback_conflict|host_files_unreadable_without_fallback|host_files_no_ack_failed_write)
        prepare_host_file
        case "$1" in
            host_files_unreadable_*) printf '%s\n' '["./drop_mount/clip-0123456789abcdef/fallback.txt"]' > test-hosted-probe-denied.json ;;
            host_files_no_ack_failed_write) : > test-fail-file-write ;;
            host_files_both_receipts) offer_ack=1 ;;
        esac
        case "$1" in
            host_files_unreadable_fallback*) prepare_fallback_tar ;;
        esac
        if [ "$1" = host_files_unreadable_fallback_conflict ]; then : > change_during_archive; fi
        sync_clipboard
        [ ! -e mounts ] && [ ! -d "$CLIP_LOCK" ]
        case "$1" in
            host_files_receipt|host_files_both_receipts)
                expected_calls=GET,FILE-ACK
                if [ "$1" = host_files_both_receipts ]; then expected_calls=GET,ACK,FILE-ACK; fi
                expect "$(methods)" "$expected_calls"
                expect "$last_server_hash" "$get_hash"
                sync_expect_methods "$expected_calls,GET" ;;
            host_files_unreadable_fallback)
                expect "$(methods)" GET,DOWNLOAD,FILE-ACK
                expect_downloaded_file ;;
            host_files_unreadable_fallback_conflict)
                expect "$(methods)" GET,DOWNLOAD
                expect "$(node -p 'require("./test-pasteboard.json").items[0]["public.utf8-plain-text"]')" 'new guest copy' ;;
            *)
                expect "$(methods)" GET
                expect "$(node -p 'require("./test-pasteboard.json").items[0]["public.utf8-plain-text"]')" A ;;
        esac ;;
    host_files_permission_*)
        prepare_host_file
        printf '%s\n' '{"./drop_mount/clip-0123456789abcdef/fallback.txt":"EPERM"}' > test-hosted-probe-errors.json
        prepare_fallback_tar

        case "$1" in
            host_files_permission_allow) permission_choice=allow ;;
            host_files_permission_changed_during_probe) permission_choice=allow_changed ;;
            host_files_permission_deny) permission_choice=deny ;;
            host_files_permission_cached_deny)
                permission_choice=deny
                : > "$TMP_DIR/drop_mount_denied" ;;
        esac
        sync_clipboard
        [ ! -e mounts ] && [ ! -d "$CLIP_LOCK" ] || exit 1
        if [ "$1" = host_files_permission_cached_deny ]; then
            [ ! -e permission_prompts ]
            expect "$(cat permission_checks)" check
        else
            expect "$(cat permission_prompts)" "$permission_choice"
            [ ! -e permission_checks ]
        fi
        case "$permission_choice" in
            allow)
                [ ! -e "$TMP_DIR/drop_mount_denied" ] && [ ! -e "$CLIP_CACHE" ] || exit 1
                expect "$(cat permission_writes)" "$(printf '%s 1\n%s 1\n' "$DROP_MOUNT" "$DROP_MOUNT")"
                expect "$(methods)" GET,FILE-ACK
                expect "$(read_local_clipboard readback)" files
                grep -q '/drop_mount/clip-0123456789abcdef/fallback.txt$' readback ;;
            allow_changed)
                [ ! -e "$TMP_DIR/drop_mount_denied" ] && [ ! -e "$CLIP_CACHE" ] || exit 1
                expect "$(cat permission_writes)" "$(printf '%s 1\n%s 1\n' "$DROP_MOUNT" "$DROP_MOUNT")"
                expect "$(methods)" GET
                expect "$last_server_hash/$file_retry_polls" /3
                expect "$(node -p 'require("./test-pasteboard.json").items[0]["public.utf8-plain-text"]')" 'new guest copy' ;;
            deny)
                [ -f "$TMP_DIR/drop_mount_denied" ]
                expect "$(cat permission_writes)" "$(printf '%s 1\n%s 1\n' "$DROP_MOUNT" "$CLIP_CACHE")"
                expect "$(methods)" GET,DOWNLOAD,FILE-ACK
                expect_downloaded_file ;;
        esac ;;
    host_files_tar_fallback|host_files_tar_fallback_changed)
        flags=typed_files get_kind=files offer_ack=1 get_hash="$ack_hash"
        get_value='{"drop_id":"clip-0123456789abcdef","items":["fallback.txt"]}'
        printf foreign > mount_owner
        printf '0 1048576\n' > clip_file_config
        printf '%s\n' '{"changeCount":1,"items":[{"public.utf8-plain-text":"A"}]}' > test-pasteboard.json
        printf fallback > fallback.txt
        tar -cf guest-fallback.tar fallback.txt
        if [ "$1" = host_files_tar_fallback_changed ]; then : > change_during_archive; fi
        sync_clipboard
        [ ! -d "$CLIP_LOCK" ]
        if [ "$1" = host_files_tar_fallback_changed ]; then
            expect "$(methods)" GET,DOWNLOAD
            expect "$last_server_hash/$file_retry_polls" /3
            expect "$(node -p 'require("./test-pasteboard.json").items[0]["public.utf8-plain-text"]')" 'new guest copy'
        else
            expect "$(methods)" GET,DOWNLOAD,ACK
            expect "$last_server_hash" "$get_hash"
            expect "$(cat "$CLIP_CACHE/clip-0123456789abcdef/fallback.txt")" fallback
            expect "$(read_local_clipboard readback)" files
            grep -q '/clip_cache/clip-0123456789abcdef/fallback.txt$' readback
        fi ;;
    guest_files_tar_upload|guest_files_legacy_no_upload|guest_files_tar_hosted_no_upload|guest_files_tar_upload_changed|guest_files_tar_upload_retry)
        local_info="«class furl», Unicode text" get_code=204
        : > explicit_disabled_seq
        last_local_hash=empty
        printf '%s\n' 'file:///local/guest-files' > local_value
        printf '1\n' > change_count
        mkdir -p 'guest files' 'guest tree/nested'
        printf a > 'guest files/a.txt'
        printf b > 'guest tree/nested/b.txt'
        if [ "$1" != guest_files_legacy_no_upload ]; then printf '1 1048576\n' > clip_file_config; fi
        if [ "$1" = guest_files_tar_hosted_no_upload ]; then flags=hosted_upload; fi
        if [ "$1" = guest_files_tar_upload_changed ]; then flags=changed_upload; fi
        if [ "$1" = guest_files_tar_upload_retry ]; then flags=retry_archive_upload; fi
        sync_clipboard
        expect "$last_server_seq" 8
        sync_clipboard
        if [ -n "$file_upload_pid" ]; then wait "$file_upload_pid" || true; fi
        if [ "$1" = guest_files_tar_upload ] || [ "$1" = guest_files_tar_upload_retry ]; then
            if [ "$1" = guest_files_tar_upload_retry ]; then
                expect "$(grep -xcF 'UPLOAD X-Clip-Base-Seq: 8' calls)" 2
            fi
            expect_call -Fx 'UPLOAD X-Clip-Base-Seq: 8'
            grep -qxF './a.txt' upload-contents
            grep -qxF './guest tree/nested/b.txt' upload-contents
        else
            expect "$(methods)" GET,GET
        fi ;;
    guest_files_do_not_overwrite_host)
        local_info="«class furl», Unicode text" last_local_hash=old get_code=304
        printf 11 > change_count
        expect "$(read_local_clipboard ./clip_in)" files
        sync_expect_methods GET
        expect "$last_local_hash" files:A
        expect "$synced_local_cc/$synced_local_kind" 11/files ;;
    host_files_remount_and_fail_no_spin)
        get_kind=files flags=heal
        sync_clipboard
        expect "$(paste -sd , writes)" write,write
        expect "$(paste -sd , mounts)" unmount,ensure
        expect "$last_local_hash" files:file:///shared/item
        flags=stale get_hash=C get_seq=9
        sync_clipboard
        expect "$(paste -sd , mounts)" unmount,ensure,unmount,ensure
        expect "$last_server_hash/$last_server_seq/$(cat local_value)" B/9/file:///shared/item
        for i in 1 2 3; do sync_clipboard; done
        expect "$(grep -Fc 'since=C&' calls)" 3
        expect "$(wc -l < writes | tr -d ' ')" 4
        expect "$(paste -sd , mounts)" unmount,ensure,unmount,ensure
        flags=""
        sync_clipboard
        expect "$(paste -sd , writes)" write,write,write,write,write
        expect "$last_server_hash/$last_server_seq/$last_local_hash" C/9/files:file:///shared/item
        expect "$(tail -n 1 calls)" 'GET http://stub/v1/clipboard?since=B&wait=2&accept=image,files&since_seq=9'
        expect "$(methods)" GET,GET,GET,GET,GET,GET ;;
    host_files_new_event_during_retry)
        get_kind=files flags=stale
        sync_clipboard
        expect "$last_server_hash" ""
        flags="" get_hash=C
        sync_clipboard
        expect "$last_server_hash/$last_local_hash" C/files:file:///shared/item
        expect "$(methods)" GET,GET ;;
    host_files_retry_preserves_new_copy)
        get_kind=files flags=stale
        sync_clipboard
        expect "$last_local_hash/$last_server_hash" A/
        flags=""
        printf new > local_value
        sync_expect_methods GET,POST
        expect "$(read_file host_value)/$file_retry_polls" new/0 ;;
    host_ignores_conditional_file_retry)
        get_kind=files flags=stale
        sync_clipboard
        flags=ignore_since
        sleep() { expect "$1" 2; echo pause >> pauses; }
        for i in 1 2 3; do sync_clipboard; done
        expect "$(wc -l < pauses | tr -d ' ')" 3
        expect "$(paste -sd , writes)" write,write
        sync_clipboard
        expect "$last_server_hash/$last_local_hash" B/files:file:///shared/item ;;
    foreign_drop_mount)
        printf foreign > mount_owner
        get_kind=files
        sync_clipboard
        expect "$(cat mount_owner)/$(cat mounts)" foreign/ensure
        [ ! -e writes ]
        expect "$last_server_hash/$(cat local_value)" /A ;;
    probe_failure_after_files)
        get_kind=files
        printf 1 > change_count
        sync_clipboard
        expect "$last_local_hash" files:file:///shared/item
        bump_clipboard_count
        : > probe_failed
        get_code=304
        sync_expect_methods GET,GET
        expect "$last_local_hash/$last_server_hash" files:file:///shared/item/B
        expect "$synced_local_cc/$synced_local_kind" 2/files ;;
    probe_failure_during_get|probe_failure_after_write|probe_recovers_during_get)
        last_local_hash=A last_server_hash=old
        case "$1" in
            probe_failure_during_get) flags=probe_after_get; want=A/A/old ;;
            probe_failure_after_write) flags=probe_after_write; want=B/A/B ;;
            probe_recovers_during_get) flags=recover_probe; : > probe_failed; want=B/B/B ;;
        esac
        sync_clipboard
        expect "$(cat local_value)/$last_local_hash/$last_server_hash" "$want"
        expect "$(methods)" GET ;;
    failed_png_readback|new_guest_png_after_failed_readback)
        last_local_hash=A
        printf 1 > change_count
        get_kind=png get_hash=png:B flags=probe_after_write
        sync_clipboard
        expect "$last_local_hash/$last_server_hash" A/png:B
        rm -f probe_failed
        flags=""
        if [ "$1" = new_guest_png_after_failed_readback ]; then
            bump_clipboard_count
            printf C > local_value
            sync_expect_methods GET,POST
            expect "$(cat host_value)" C
        else
            sync_expect_methods GET,GET
            expect "$last_local_hash" png:B-reencoded
        fi ;;
    failed_pbpaste_formats)
        flags=failed_pbpaste last_local_hash=A get_code=304
        for local_info in 'Unicode text' unknown; do
            expect "$(read_local_clipboard ./clip_in)" error
            sync_clipboard
            expect "$last_local_hash" A
        done
        expect "$(methods)" GET,GET ;;
    failed_file_probe)
        local_info="«class furl», Unicode text" flags=failed_file_probe last_local_hash=previous get_code=304
        expect "$(read_local_clipboard ./clip_in)" error
        sync_expect_methods GET
        expect "$last_local_hash" previous
        rm "$APP_DIR/drop-resolve.js"
        expect "$(read_local_clipboard ./clip_in)" empty ;;
    legacy_host_png)
        flags=legacy_host get_kind=png get_hash=png:B
        sync_clipboard
        expect "$last_local_hash/$last_server_hash" png:B-reencoded/png:B
        grep -Fx 'GET http://stub/v1/clipboard?since=&wait=2&accept=image,files' calls ;;
    injection_finishes_during_read)
        last_local_hash=A flags=inject_finish
        sync_expect_methods ""
        flags="" get_code=304
        sync_expect_methods GET
        expect "$last_local_hash" A ;;
    injection_during_read|injection_during_get|injection_finishes_during_get)
        if [ "$1" = injection_during_read ]; then
            last_local_hash=old flags=inject_read
            sync_expect_methods ""
            expect "$last_local_hash/$(cat local_value)" old/A
        else
            flags=inject_get
            if [ "$1" = injection_finishes_during_get ]; then flags=inject_finishes_get; fi
            sync_expect_methods GET
            expect "$last_server_hash/$(cat local_value)" /A
        fi ;;
    read_failure_*)
        failure_kind="${1#read_failure_}" get_code=304
        printf '11\n' > change_count
        : > read_failure
        sync_clipboard
        expect "$synced_local_cc/$last_local_hash" /
        expect "$(methods)" GET
        rm read_failure
        case "$failure_kind" in
            png) : > reencoded; post_hash=png:A; expected_value=A ;;
            tiff_*) local_info=TIFF; post_hash=png:tiff-converted; expected_value=tiff-converted ;;
            text) post_hash=A; expected_value=A ;;
        esac
        sync_clipboard
        expect "$(methods)/$(read_file host_value)/$synced_local_cc/$last_local_hash" "GET,POST/$expected_value/11/$post_hash" ;;
    recheck_failure_*)
        failure_kind="${1#recheck_failure_}" fail_during_get=1
        : > local_value
        printf '11\n' > change_count
        sync_clipboard
        expect "$synced_local_cc/$last_local_hash/$last_server_hash/$last_server_seq" /empty//8
        expect "$(methods)/$(read_file local_value)/$(read_file change_count)" GET/C/12
        [ ! -s copies ]
        [ ! -d "$CLIP_LOCK" ] ;;
    static_tiff|static_png|host_image_while_static|new_local_png|change_during_read|change_during_get|change_after_write|injection_restores_png|retry_*|settled_*|count_*|info_failed_with_count)
        get_code=304
        : > reencoded
        printf '11\n' > change_count
        case "$1" in
            static_tiff|host_image_while_static)
                rm reencoded
                local_info=TIFF ;;
            count_unavailable|count_invalid|count_failed)
                rm change_count
                flags="$1" ;;
            info_failed_with_count) flags=unreadable_clipboard ;;
            change_during_read) flags="$1" ;;
        esac
        sync_clipboard
        case "$1" in
            static_tiff|host_image_while_static)
                expect "$(paste -sd ',' clip_work)" info,sips,sha
                expect "$synced_local_cc/$synced_local_kind/$last_local_hash" 11/png/png:tiff-converted ;;
            count_*)
                expect "$(paste -sd ',' clip_work)" info,sha
                expect "$synced_local_cc" "" ;;
            info_failed_with_count)
                expect "$(paste -sd ',' clip_work)" info
                expect "$synced_local_cc/$last_local_hash" / ;;
            change_during_read)
                expect "$(paste -sd ',' clip_work)" info,sha
                expect "$synced_local_cc/$last_local_hash/$(read_file change_count)" /png:A/12 ;;
            *)
                expect "$(paste -sd ',' clip_work)" info,sha
                expect "$synced_local_cc/$synced_local_kind/$last_local_hash" 11/png/png:A ;;
        esac
        : > clip_work
        case "$1" in
            static_tiff|static_png)
                sync_clipboard; sync_clipboard
                [ ! -s clip_work ]
                expect "$(methods)" GET,GET,GET ;;
            host_image_while_static|change_after_write)
                get_code=200 get_kind=png get_hash=png:B
                if [ "$1" = change_after_write ]; then flags="$1"; fi
                sync_expect_work info,sha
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
                    sync_expect_work info,sha
                    expect "$(methods)/$(read_file host_value)/$synced_local_cc" GET,GET,POST/C/13
                fi ;;
            change_during_get)
                get_code=200 flags=guest_change
                sync_expect_work info,sha
                expect "$synced_local_cc/$last_local_hash/$(read_file local_value)" /png:A/C
                flags=""
                sync_clipboard
                expect "$(methods)/$(read_file host_value)/$synced_local_cc" GET,GET,POST/C/12 ;;
            new_local_png|change_during_read|info_failed_with_count)
                flags=""
                if [ "$1" = new_local_png ]; then
                    printf C > local_value
                    bump_clipboard_count
                fi
                post_hash=png:C
                sync_expect_work info,sha
                expect "$(methods)/$(read_file host_value)/$synced_local_cc" "GET,POST/$(read_file local_value)/$(read_file change_count)" ;;
            injection_restores_png)
                flags=input_restores_png
                load_conf() { if [ -f input_polled ]; then exit; fi; }
                (text_input_loop)
                expect "$(read_file local_value)/$(read_file change_count)" A/13
                : > clip_work
                sync_expect_work info,sha
                expect "$(methods)/$synced_local_cc" GET,ack,GET/13
                : > clip_work
                sync_clipboard
                [ ! -s clip_work ] ;;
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
                sync_expect_work info,sha
                : > clip_work
                post_code=200 post_hash=png:C
                case "$1" in
                    retry_*)
                        expect "$synced_local_cc/$last_local_hash" /png:A
                        sync_expect_work info,sha
                        expect "$(methods)/$(read_file host_value)" GET,POST,GET,POST/C ;;
                    settled_*)
                        expect "$synced_local_cc/$last_local_hash" 12/png:C
                        sync_clipboard
                        [ ! -s clip_work ]
                        expect "$(methods)" GET,POST,GET,GET ;;
                esac
                expect "$synced_local_cc/$last_local_hash" 12/png:C ;;
            count_*)
                sync_clipboard
                sync_expect_work info,sha,info,sha
                expect "$(methods)/$synced_local_cc" GET,GET,GET/ ;;
        esac ;;
    failed_png|failed_text|missing_hash)
        [ "$1" != failed_png ] || get_kind=png
        last_local_hash=A last_server_hash=A last_server_seq=7
        if [ "$1" = missing_hash ]; then
            get_hash=""
        else
            flags=fail
        fi
        sleep() { expect "$1" 2; [ ! -d "$CLIP_LOCK" ]; printf 'backoff\n' >> sleeps; }
        sync_clipboard
        sync_expect_methods GET,GET
        expect "$(paste -sd ',' sleeps)" backoff,backoff
        expect "$last_local_hash/$last_server_hash/$last_server_seq/$(read_file local_value)" A/A/7/A ;;
    reencoded_png)
        get_kind=png get_hash=png:B
        sync_expect_hashes png:B-reencoded/png:B/8
        get_code=304
        sync_expect_methods GET,GET
        expect_call -F 'since=png:B&' ;;
    paste_ack_*)
        offer_ack=1 get_hash="$ack_hash"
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
                if [ "$1" = paste_ack_preapplied ]; then [ ! -s copies ]; fi ;;
            paste_ack_png) expect "$(methods)/$synced_local_kind" GET,ACK/png ;;
            paste_ack_local_change) expect "$(methods)/$(read_file local_value)" GET/C ;;
            *) expect "$(methods)" GET ;;
        esac ;;
    paste_recheck_*)
        offer_ack=1 offer_recheck=1 get_hash="$ack_hash"
        get_value="$get_hash"
        last_server_hash="$get_hash" last_server_seq="$get_seq" last_local_hash=guest-own
        printf '%s' "$last_local_hash" > local_value
        printf '10\n' > change_count
        case "$1" in
            paste_recheck_local_change) flags=guest_change ;;
            paste_recheck_inject) flags=inject_during_get ;;
            paste_recheck_drop) flags=drop_during_get ;;
            paste_recheck_file_receipt)
                get_kind=files get_value='{"drop_id":"clip-0123456789abcdef","items":["a.txt"]}'
                get_receipt=ABCDEFGHIJKLMNOPQRSTUVWXYZ ;;
        esac
        sync_clipboard
        [ ! -s copies ]
        case "$1" in
            paste_recheck_guest_owned|paste_recheck_file_receipt) expect "$(methods)/$(read_file local_value)" GET,ACK/guest-own ;;
            paste_recheck_local_change) expect "$(methods)/$(read_file local_value)" GET/C ;;
            *) expect "$(methods)" GET ;;
        esac ;;
    guest_changes_during_get|cold_guest_changes_during_get)
        if [ "$1" = guest_changes_during_get ]; then
            last_local_hash=A last_server_hash=A last_server_seq=7
        fi
        previous_server_hash="$last_server_hash" flags=guest_change check_post_base=1
        sync_clipboard
        expect "$last_local_hash/$last_server_hash/$last_server_seq/$(read_file local_value)" "A/$previous_server_hash/8/C"
        flags=""
        sync_expect_methods GET,POST
        expect_call -Fx 'POST X-Clip-Base-Seq: 8'
        expect "$last_local_hash/$last_server_hash/$last_server_seq/$(read_file local_value)/$(read_file host_value)" C/C/9/C/C ;;
    conflict|conflict_skipped_host|oversized|disabled_upload|post_error)
        last_local_hash=old last_server_hash=old-remote last_server_seq=7
        case "$1" in
            conflict) post_code=409 ;;
            conflict_skipped_host)
                get_code=304 get_hash="" check_post_base=1
                printf host-image > host_value ;;
            oversized) post_code=413 ;;
            disabled_upload) post_code=204; get_code=304; get_hash=old-remote; get_seq=7 ;;
            post_error) post_code=500 ;;
        esac
        sync_expect_methods POST,GET
        expect_call -Fx 'POST X-Clip-Base-Seq: 7'
        expect_call -F 'since=old-remote&'
        case "$1" in
            conflict_skipped_host)
                expect "$last_local_hash/$last_server_hash/$last_server_seq/$(read_file local_value)" A/old-remote/8/A
                sync_expect_methods POST,GET,GET
                expect "$(read_file host_value)" host-image
                printf C > local_value
                sync_expect_methods POST,GET,GET,POST
                expect_call -Fx 'POST X-Clip-Base-Seq: 8'
                expect "$last_local_hash/$last_server_hash/$last_server_seq/$(read_file host_value)" C/C/9/C ;;
            disabled_upload) expect "$last_local_hash/$last_server_hash/$last_server_seq/$(read_file local_value)" A/old-remote/7/A ;;
            *) expect "$last_local_hash/$last_server_hash/$last_server_seq/$(read_file local_value)" B/B/8/B ;;
        esac
        if [ "$1" = oversized ]; then
            get_code=304
            sync_expect_methods POST,GET,GET
        fi ;;
    guest_only_after_switch)
        sync_expect_hashes B/B/8
        check_post_base=1 get_code=204 get_seq=9 post_seq=10
        printf 'new host' > host_value
        printf C > local_value
        sync_expect_methods GET,POST
        expect_call -Fx 'POST X-Clip-Base-Seq: 8'
        expect "$(read_file host_value)" C
        sync_expect_methods GET,POST,GET
        expect "$last_local_hash/$last_server_hash/$last_server_seq" C/C/ ;;
    repeat_after_direction_switch)
        sync_clipboard
        get_code=204
        sync_expect_hashes B/B/
        printf C > local_value
        post_code=204 get_code=200 get_seq=9 flags=repeat_after_switch
        sync_expect_methods GET,GET,POST,GET
        expect "$(tail -n 1 calls)" 'GET http://stub/v1/clipboard?since=&wait=2&accept=image,files'
        expect "$last_local_hash/$last_server_hash/$last_server_seq/$(read_file local_value)" B/B/9/B ;;
    cold_guest_only|cold_304)
        get_code=204 expected_base="POST "
        if [ "$1" = cold_304 ]; then
            get_code=304 get_hash="" expected_base="POST X-Clip-Base-Seq: 8"
        fi
        sync_clipboard
        expect "$last_local_hash/$last_server_hash" A/
        printf C > local_value
        sync_expect_methods GET,POST
        expect_call -Fx "$expected_base"
        expect "$last_local_hash/$last_server_hash/$last_server_seq" C/C/9
        if [ "$1" = cold_guest_only ]; then
            check_post_base=1 get_seq=10 post_seq=11 post_hash=D
            printf 'new host' > host_value
            printf D > local_value
            sync_expect_methods GET,POST,POST
            expect_call -Fx 'POST X-Clip-Base-Seq: 9'
            expect "$last_local_hash/$last_server_hash/$last_server_seq/$(read_file host_value)" D/D/11/D
        fi ;;
    empty_text_and_png_fallback)
        local_info="Unicode text, PNGf, TIFF"
        : > local_value
        expect "$(read_local_clipboard ./clip_in)" png
        expect "$(read_file ./clip_in)" tiff-converted ;;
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
        sync_expect_methods GET,GET,POST,GET
        expect_call -Fx 'GET http://stub/v1/clipboard?since=B&wait=2&accept=image,files&since_seq=9'
        expect "$last_local_hash/$last_server_hash/$last_server_seq/$(read_file local_value)" B/B/10/B ;;
    stale_lock)
        printf '1\n' > "$INJECT_LOCK"
        sync_clipboard
        [ ! -f "$INJECT_LOCK" ]
        expect "$(read_file local_value)" B
        printf A > local_value
        : > "$INJECT_LOCK"
        sleep() { expect "$1" 1; }
        sync_expect_methods GET
        [ -f "$INJECT_LOCK" ]
        touch -t 200001010000 "$INJECT_LOCK"
        post_code=409
        sync_clipboard
        [ ! -f "$INJECT_LOCK" ]
        expect "$(read_file local_value)" B ;;
    cold_lock_during_get)
        flags=inject_during_get
        sync_expect_hashes A//
        rm -f "$INJECT_LOCK"
        flags=""
        printf C > local_value
        sync_expect_methods GET,POST
        expect "$last_local_hash/$last_server_hash/$last_server_seq/$(read_file host_value)" C/C/9/C ;;
    lock_during_get|drop_during_get)
        last_server_hash=A last_server_seq=7 last_local_hash=A flags=inject_during_get
        if [ "$1" = drop_during_get ]; then flags=drop_during_get; fi
        sync_clipboard
        expect "$last_local_hash/$last_server_hash/$last_server_seq/$(read_file local_value)" A/A/7/injected
        expect "$(methods)" GET
        [ ! -s copies ] ;;
    live_lock)
        (
            cur_pid=$(sh -c 'echo $PPID')
            acquire_clip_lock
            printf '1\n' > "$CLIP_LOCK/at"
            printf '%s:1\n' "$cur_pid" > "$INJECT_LOCK"
            : > ready
            wait_for_file checked
            release_clip_lock
        ) &
        holder=$!
        trap 'kill "$holder" 2>/dev/null || true; wait "$holder" 2>/dev/null || true' EXIT
        wait_for_file ready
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
        [ ! -f "$INJECT_LOCK" ] ;;
    dead_lock)
        (cur_pid=$(sh -c 'echo $PPID'); acquire_clip_lock)
        [ -d "$CLIP_LOCK" ]
        dead_pid=$(read_file "$CLIP_LOCK/pid")
        if kill -0 "$dead_pid" 2>/dev/null; then exit 1; fi
        mkdir "$CLIP_LOCK.reaping.$dead_pid"
        sync_clipboard
        expect "$(read_file local_value)" B
        [ ! -d "$CLIP_LOCK" ]
        [ ! -d "$CLIP_LOCK.reaping.$dead_pid" ] ;;
    unreadable_clipboard|non_text_clipboard|empty_text_clipboard|failed_pbpaste)
        flags="$1"
        case "$1" in
            non_text_clipboard) local_info="picture" ;;
            empty_text_clipboard)
                : > local_value
                printf '11\n' > change_count ;;
        esac
        last_local_hash=previous get_code=304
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
        fi ;;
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
        } ;;
    clipboard_disabled)
        printf '0\n' > clip_enabled
        load_conf() { printf 'conf\n' >> calls; }
        sleep() { expect "$1" 3; printf '1\n' > clip_enabled; }
        sync_clipboard() { expect "$(methods)" conf,conf; exit; }
        clipboard_loop ;;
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
        clipboard_loop ;;
    input_*)
        flags="$1" local_info=input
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
                [ ! -s calls ] ;;
            input_failed)
                expect "$status" 0
                expect "$(read_file local_value)" A
                [ ! -s calls ] && [ ! -s copies ] ;;
            *)
                expect "$status" 0
                expect "$(read_file calls)" ack
                case "$1" in
                    input_restores_text) expect "$(read_file local_value)" A ;;
                    input_restores_png)
                        [ -f reencoded ]
                        expect "$(read_file local_value)" A ;;
                    input_restores_empty) [ ! -s local_value ] ;;
                    input_restores_tiff)
                        [ -f restored_tiff ]
                        [ ! -f sips_called ]
                        expect "$(read_file local_value)" tiff ;;
                    input_preserves_new_copy) expect "$(read_file local_value)" new ;;
                esac ;;
        esac ;;
esac
