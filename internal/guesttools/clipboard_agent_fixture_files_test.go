package guesttools

const clipboardShellFixtureFileCases = `case "$1" in
    host_files_sync_no_echo|host_files_reordered_readback|host_files_failed_write|host_files_partial_write)
        flags=typed_files
        get_kind=files
        get_value='{"drop_id":"clip-0123456789abcdef","items":["z file.txt","a#note.txt"]}'
        mkdir -p "$DROP_MOUNT/clip-0123456789abcdef"
        touch "$DROP_MOUNT/clip-0123456789abcdef/z file.txt" "$DROP_MOUNT/clip-0123456789abcdef/a#note.txt"
        case "$1" in
            host_files_reordered_readback) : > test-reverse-file-readback ;;
            host_files_failed_write) : > test-fail-file-write ;;
            host_files_partial_write) : > test-partial-file-write ;;
        esac
        if [ "$1" = host_files_sync_no_echo ]; then
            offer_ack=1
            get_hash="$ack_hash"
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
        sync_clipboard
        expect "$(methods)" GET,ACK,GET
        expect_call -Fx "GET http://stub/v1/clipboard?since=$get_hash&wait=2&accept=image,files&since_seq=8"
        ;;
    host_files_receipt|host_files_both_receipts|host_files_unreadable_fallback|host_files_unreadable_fallback_conflict|host_files_unreadable_without_fallback|host_files_no_ack_failed_write)
        flags=typed_files
        get_kind=files
        get_hash=bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb
        get_receipt=ABCDEFGHIJKLMNOPQRSTUVWXYZ
        get_value='{"drop_id":"clip-0123456789abcdef","items":["fallback.txt"]}'
        mkdir -p "$DROP_MOUNT/clip-0123456789abcdef"
        printf mounted > "$DROP_MOUNT/clip-0123456789abcdef/fallback.txt"
        printf '%s\n' '{"changeCount":1,"items":[{"public.utf8-plain-text":"A"}]}' > test-pasteboard.json
        case "$1" in
            host_files_unreadable_*)
                printf '%s\n' '["./drop_mount/clip-0123456789abcdef/fallback.txt"]' > test-hosted-probe-denied.json
                ;;
            host_files_no_ack_failed_write) : > test-fail-file-write ;;
            host_files_both_receipts) offer_ack=1 ;;
        esac
        case "$1" in
            host_files_unreadable_fallback*)
                printf '0 1048576\n' > clip_file_config
                printf downloaded > fallback.txt
                tar -cf guest-fallback.tar fallback.txt
                ;;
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
                sync_clipboard
                expect "$(methods)" "$expected_calls,GET"
                ;;
            host_files_unreadable_fallback)
                expect "$(methods)" GET,DOWNLOAD,FILE-ACK
                expect "$(cat "$CLIP_CACHE/clip-0123456789abcdef/fallback.txt")" downloaded
                expect "$(read_local_clipboard readback)" files
                grep -q '/clip_cache/clip-0123456789abcdef/fallback.txt$' readback
                ;;
            host_files_unreadable_fallback_conflict)
                expect "$(methods)" GET,DOWNLOAD
                expect "$(node -p 'require("./test-pasteboard.json").items[0]["public.utf8-plain-text"]')" 'new guest copy'
                ;;
            *)
                expect "$(methods)" GET
                expect "$(node -p 'require("./test-pasteboard.json").items[0]["public.utf8-plain-text"]')" A
                ;;
        esac
        ;;
    host_files_permission_*)
        flags=typed_files
        get_kind=files
        get_hash=bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb
        get_receipt=ABCDEFGHIJKLMNOPQRSTUVWXYZ
        get_value='{"drop_id":"clip-0123456789abcdef","items":["fallback.txt"]}'
        mkdir -p "$DROP_MOUNT/clip-0123456789abcdef"
        printf mounted > "$DROP_MOUNT/clip-0123456789abcdef/fallback.txt"
        printf '%s\n' '{"changeCount":1,"items":[{"public.utf8-plain-text":"A"}]}' > test-pasteboard.json
        printf '%s\n' '{"./drop_mount/clip-0123456789abcdef/fallback.txt":"EPERM"}' > test-hosted-probe-errors.json
        printf '0 1048576\n' > clip_file_config
        printf downloaded > fallback.txt
        tar -cf guest-fallback.tar fallback.txt

        case "$1" in
            host_files_permission_allow) permission_choice=allow ;;
            host_files_permission_changed_during_probe) permission_choice=allow_changed ;;
            host_files_permission_deny) permission_choice=deny ;;
            host_files_permission_cached_deny)
                permission_choice=deny
                : > "$TMP_DIR/drop_mount_denied"
                ;;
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
                grep -q '/drop_mount/clip-0123456789abcdef/fallback.txt$' readback
                ;;
            allow_changed)
                [ ! -e "$TMP_DIR/drop_mount_denied" ] && [ ! -e "$CLIP_CACHE" ] || exit 1
                expect "$(cat permission_writes)" "$(printf '%s 1\n%s 1\n' "$DROP_MOUNT" "$DROP_MOUNT")"
                expect "$(methods)" GET
                expect "$last_server_hash/$file_retry_polls" /3
                expect "$(node -p 'require("./test-pasteboard.json").items[0]["public.utf8-plain-text"]')" 'new guest copy'
                ;;
            deny)
                [ -f "$TMP_DIR/drop_mount_denied" ]
                expect "$(cat permission_writes)" "$(printf '%s 1\n%s 1\n' "$DROP_MOUNT" "$CLIP_CACHE")"
                expect "$(methods)" GET,DOWNLOAD,FILE-ACK
                expect "$(cat "$CLIP_CACHE/clip-0123456789abcdef/fallback.txt")" downloaded
                expect "$(read_local_clipboard readback)" files
                grep -q '/clip_cache/clip-0123456789abcdef/fallback.txt$' readback
                ;;
        esac
        ;;
    host_files_tar_fallback|host_files_tar_fallback_changed)
        flags=typed_files
        get_kind=files
        offer_ack=1
        get_hash="$ack_hash"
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
        fi
        ;;
    guest_files_tar_upload|guest_files_legacy_no_upload|guest_files_tar_hosted_no_upload|guest_files_tar_upload_changed|guest_files_tar_upload_retry)
        local_info="«class furl», Unicode text"
        get_code=204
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
        fi
        ;;
    guest_files_do_not_overwrite_host)
        local_info="«class furl», Unicode text"
        last_local_hash=old
        get_code=304
        printf 11 > change_count
        expect "$(read_local_clipboard ./clip_in)" files
        sync_clipboard
        expect "$(methods)" GET
        expect "$last_local_hash" files:A
        expect "$synced_local_cc/$synced_local_kind" 11/files
        ;;
    host_files_remount_and_fail_no_spin)
        get_kind=files
        flags=heal
        sync_clipboard
        expect "$(paste -sd , writes)" write,write
        expect "$(paste -sd , mounts)" unmount,ensure
        expect "$last_local_hash" files:file:///shared/item
        flags=stale
        get_hash=C
        get_seq=9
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
        expect "$(methods)" GET,GET,GET,GET,GET,GET
        ;;
    host_files_new_event_during_retry)
        get_kind=files
        flags=stale
        sync_clipboard
        expect "$last_server_hash" ""
        flags=""
        get_hash=C
        sync_clipboard
        expect "$last_server_hash/$last_local_hash" C/files:file:///shared/item
        expect "$(methods)" GET,GET
        ;;
    host_files_retry_preserves_new_copy)
        get_kind=files
        flags=stale
        sync_clipboard
        expect "$last_local_hash/$last_server_hash" A/
        flags=""
        printf new > local_value
        sync_clipboard
        expect "$(methods)" GET,POST
        expect "$(read_file host_value)/$file_retry_polls" new/0
        ;;
    host_ignores_conditional_file_retry)
        get_kind=files
        flags=stale
        sync_clipboard
        flags=ignore_since
        sleep() { expect "$1" 2; echo pause >> pauses; }
        for i in 1 2 3; do sync_clipboard; done
        expect "$(wc -l < pauses | tr -d ' ')" 3
        expect "$(paste -sd , writes)" write,write
        sync_clipboard
        expect "$last_server_hash/$last_local_hash" B/files:file:///shared/item
        ;;
    foreign_drop_mount)
        printf foreign > mount_owner
        get_kind=files
        sync_clipboard
        expect "$(cat mount_owner)/$(cat mounts)" foreign/ensure
        [ ! -e writes ]
        expect "$last_server_hash/$(cat local_value)" /A
        ;;
    probe_failure_after_files)
        get_kind=files
        printf 1 > change_count
        sync_clipboard
        expect "$last_local_hash" files:file:///shared/item
        bump_clipboard_count
        : > probe_failed
        get_code=304
        sync_clipboard
        expect "$(methods)" GET,GET
        expect "$last_local_hash/$last_server_hash" files:file:///shared/item/B
        expect "$synced_local_cc/$synced_local_kind" 2/files
        ;;
    probe_failure_during_get|probe_failure_after_write|probe_recovers_during_get)
        last_local_hash=A
        last_server_hash=old
        case "$1" in
            probe_failure_during_get) flags=probe_after_get; want=A/A/old ;;
            probe_failure_after_write) flags=probe_after_write; want=B/A/B ;;
            probe_recovers_during_get) flags=recover_probe; : > probe_failed; want=B/B/B ;;
        esac
        sync_clipboard
        expect "$(cat local_value)/$last_local_hash/$last_server_hash" "$want"
        expect "$(methods)" GET
        ;;
    failed_png_readback|new_guest_png_after_failed_readback)
        last_local_hash=A
        printf 1 > change_count
        get_kind=png
        get_hash=png:B
        flags=probe_after_write
        sync_clipboard
        expect "$last_local_hash/$last_server_hash" A/png:B
        rm -f probe_failed
        flags=""
        if [ "$1" = new_guest_png_after_failed_readback ]; then
            bump_clipboard_count
            printf C > local_value
            sync_clipboard
            expect "$(methods)" GET,POST
            expect "$(cat host_value)" C
        else
            sync_clipboard
            expect "$(methods)" GET,GET
            expect "$last_local_hash" png:B-reencoded
        fi
        ;;
    failed_pbpaste_formats)
        flags=failed_pbpaste
        last_local_hash=A
        get_code=304
        for local_info in 'Unicode text' unknown; do
            expect "$(read_local_clipboard ./clip_in)" error
            sync_clipboard
            expect "$last_local_hash" A
        done
        expect "$(methods)" GET,GET
        ;;
    failed_file_probe)
        local_info="«class furl», Unicode text"
        flags=failed_file_probe
        last_local_hash=previous
        get_code=304
        expect "$(read_local_clipboard ./clip_in)" error
        sync_clipboard
        expect "$(methods)" GET
        expect "$last_local_hash" previous
        rm "$APP_DIR/drop-resolve.js"
        expect "$(read_local_clipboard ./clip_in)" empty
        ;;
    legacy_host_png)
        flags=legacy_host
        get_kind=png
        get_hash=png:B
        sync_clipboard
        expect "$last_local_hash/$last_server_hash" png:B-reencoded/png:B
        grep -Fx 'GET http://stub/v1/clipboard?since=&wait=2&accept=image,files' calls
        ;;
    injection_finishes_during_read)
        last_local_hash=A
        flags=inject_finish
        sync_clipboard
        expect "$(methods)" ""
        flags=""
        get_code=304
        sync_clipboard
        expect "$(methods)" GET
        expect "$last_local_hash" A
        ;;
    injection_during_read|injection_during_get|injection_finishes_during_get)
        if [ "$1" = injection_during_read ]; then
            last_local_hash=old
            flags=inject_read
            sync_clipboard
            expect "$(methods)" ""
            expect "$last_local_hash/$(cat local_value)" old/A
        else
            flags=inject_get
            if [ "$1" = injection_finishes_during_get ]; then flags=inject_finishes_get; fi
            sync_clipboard
            expect "$(methods)" GET
            expect "$last_server_hash/$(cat local_value)" /A
        fi
        ;;
    read_failure_*)
        failure_kind="${1#read_failure_}"
        get_code=304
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
                expect "$synced_local_cc/$last_local_hash" /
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
`
