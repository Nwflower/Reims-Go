scenario=$1
get_code=304
printf '11\n' > change_count
: > launches
osa_counter() {
    [ -z "$REIMS_TOKEN$REIMS_HOST_URL$REIMS_VM$REIMS_HOST_PORT" ] || return 1
    seq=0
    printf 'worker\n' >> launches
    if [ "$scenario" = helper_missing ]; then printf 'unavailable\n'; return; fi
    while IFS= read -r -n 1 mark; do
        [ "$mark" = '?' ] || return 1
        seq=$((seq + 1))
        printf 'query\n' >> launches
        case "$scenario" in
            helper_bad) printf 'x\n0\n'; return ;;
            helper_stuck) IFS= read -r rest; return ;;
            helper_gone) return ;;
            helper_colon) printf '1:11:\n'; return ;;
            helper_partial) printf '1:11'; IFS= read -r rest; return ;;
            helper_ignores_term) trap '' TERM; IFS= read -r rest || :; return ;;
            stale)
                if [ "$seq" = 3 ]; then printf '2:11\n'; continue; fi ;;
            interrupted)
                if [ "$seq" = 3 ]; then printf '3:11'; IFS= read -r rest; return; fi ;;
            delayed)
                if [ "$seq" = 3 ]; then
                    trap 'printf "3:11\n"; exit 0' TERM
                    IFS= read -r rest
                    return
                fi ;;
            lost_count)
                if [ "$seq" = 3 ]; then printf '3:?\n'; continue; fi ;;
        esac
        IFS= read -r num < change_count
        printf '%s:%s\n' "$seq" "$num"
    done
}
osascript() {
    case "$2" in
        JavaScript)
            case "$4" in
                *getchar*) osa_counter; return ;;
                *)
                    [ -z "$REIMS_TOKEN$REIMS_HOST_URL$REIMS_VM${REIMS_HOST_PORT:-}" ] || return 1
                    printf 'once\n' >> launches
                    if [ "$scenario" = lost_count ] && [ ! -e failed_once ]; then
                        : > failed_once
                        return 1
                    fi
                    read_file change_count ;;
            esac ;;
        'clipboard info') printf 'info\n' >> launches; printf '%s\n' "$local_info" ;;
        *) return 1 ;;
    esac
}
pbpaste() { printf 'paste\n' >> launches; read_file local_value; }
sleep() { :; }
case "$scenario" in
    offline|reconnect) get_code=000 ;;
    empty) last_local_hash=old; : > local_value; local_info=unknown ;;
    disabled) printf '0\n' > clip_enabled ;;
    fallback) mkfifo() { return 1; } ;;
esac
case "$scenario" in
    missing_config|missing_auth|pause|pause_leftover|auth_gap|auth_leftover)
        last_local_hash=A
        synced_local_cc=11
        synced_local_kind=text
        ;;
esac
turn=0
load_conf() {
    turn=$((turn+1))
    case "$scenario:$turn" in
        missing_config:1) REIMS_HOST_URL=""; REIMS_TOKEN="" ;;
        missing_auth:1) REIMS_TOKEN="" ;;
        missing_config:3|missing_auth:3)
            [ ! -s launches ] && [ ! -s calls ] && [ -z "${counter_pid:-}" ] || exit 1
            exit ;;
        pause:2|pause_leftover:2|auth_gap:2|auth_leftover:2)
            expect "$(methods)" GET
            old_pipe="$counter_dir"
            case "$scenario" in
                *_leftover) if [ "$counter_ready" = 1 ]; then printf '1:11\n' >&9; fi ;;
            esac
            case "$scenario" in
                pause*) printf '0\n' > clip_enabled ;;
                auth*) REIMS_TOKEN="" ;;
            esac ;;
        pause:3|pause_leftover:3|auth_gap:3|auth_leftover:3)
            [ -z "${counter_pid:-}" ] || exit 1
            printf '1\n' > clip_enabled
            REIMS_TOKEN=fixture
            printf C > local_value
            bump_clipboard_count ;;
        pause:4|pause_leftover:4|auth_gap:4|auth_leftover:4)
            expect "$(methods)/$synced_local_cc/$last_local_hash" GET,POST/12/C
            if [ -n "${BASH_VERSION:-}" ] && [ "$counter_ready" = 1 ]; then
                [ "$counter_dir" != "$old_pipe" ] && [ ! -d "$old_pipe" ] || exit 1
                [ "$(read_file host_value)" = C ] || exit 1
            fi
            exit ;;
        offline:6)
            expect "$synced_local_cc/$last_local_hash/$last_server_seq" //
            expect "$(methods)" GET,GET,GET,GET,GET
            exit ;;
        empty:6)
            expect "$last_local_hash" old
            expect "$(methods)" GET,GET,GET,GET,GET
            exit ;;
        stable:6|fallback:6|helper_*:6)
            expect "$synced_local_cc/$last_local_hash/$last_server_seq" 11/A/8
            expect "$(methods)" GET,GET,GET,GET,GET
            exit ;;
        reconnect:3)
            expect "$last_local_hash/$synced_local_cc" /
            get_code=304 ;;
        reconnect:4)
            expect "$last_local_hash/$synced_local_cc" A/11
            printf C > local_value
            bump_clipboard_count ;;
        reconnect:5)
            expect "$synced_local_cc/$last_local_hash/$(read_file host_value)" 12/C/C
            expect "$(methods)" GET,GET,GET,POST
            exit ;;
        host:2) get_code=200 ;;
        host:3) get_code=304 ;;
        host:4)
            expect "$(read_file local_value)/$synced_local_cc/$last_local_hash" B/12/B
            expect "$(methods)" GET,GET,GET
            exit ;;
        changed:2) get_code=200; flags=guest_change ;;
        changed:3)
            expect "$synced_local_cc/$last_local_hash/$(read_file local_value)" /A/C
            flags="" ;;
        changed:4)
            expect "$(methods)/$last_local_hash/$(read_file host_value)" GET,GET,POST/C/C
            exit ;;
        stale:2|interrupted:2|delayed:2|lost_count:2)
            printf C > local_value
            bump_clipboard_count ;;
        stale:3|interrupted:3|delayed:3|lost_count:3)
            expect "$(methods)/$last_local_hash/$(read_file host_value)" GET,POST/C/C
            printf D > local_value
            post_hash=D
            bump_clipboard_count ;;
        stale:4|interrupted:4|delayed:4|lost_count:4)
            expect "$(methods)/$synced_local_cc/$last_local_hash/$(read_file host_value)" GET,POST,POST/13/D/D
            exit ;;
        retry:2)
            printf C > local_value
            bump_clipboard_count
            post_code=000 ;;
        retry:3)
            expect "$synced_local_cc/$last_local_hash" /A
            post_code=200 ;;
        retry:4)
            expect "$(methods)/$last_local_hash/$(read_file host_value)" GET,POST,GET,POST/C/C
            exit ;;
        disabled:2)
            [ ! -s launches ] || exit 1
            printf '1\n' > clip_enabled ;;
        disabled:3) printf '0\n' > clip_enabled ;;
        disabled:4)
            [ -z "${counter_pid:-}" ] || exit 1
            expect "$(methods)" GET
            exit ;;
        inject:2)
            get_code=200
            flags=inject_finishes_get ;;
        inject:3)
            get_code=304
            flags=""
            bump_clipboard_count ;;
        inject:4)
            expect "$(methods)/$synced_local_cc/$last_local_hash" GET,GET,GET/12/A
            [ ! -s copies ] || exit 1
            exit ;;
        foreground:2)
            ( read_clipboard_change_count standalone; expect "$clip_cc" 11 ) 8>&- 9>&- &
            other=$!
            read_clipboard_change_count
            expect "$clip_cc" 11
            wait "$other" ;;
        foreground:3)
            expect "$(methods)" GET,GET
            exit ;;
    esac
    [ "$turn" -le 6 ] || exit 1
}
(clipboard_loop)
# Process counts. The one-shot fallback is mandatory without Bash timed reads.
for dir in count.*; do [ ! -d "$dir" ] || exit 1; done
launches_of() { grep -cxF "$1" launches || :; }
case "$scenario" in
    missing_config|missing_auth) [ ! -s launches ] || exit 1; exit ;;
    pause*|auth_gap|auth_leftover)
        if [ -n "${BASH_VERSION:-}" ]; then
            expect "$(launches_of worker)/$(launches_of once)" 2/0
        else
            expect "$(launches_of worker)" 0
        fi
        exit ;;
    stable|empty|offline) expect "$(launches_of info)/$(launches_of paste)" 1/1 ;;
    reconnect) expect "$(launches_of info)/$(launches_of paste)" 2/2 ;;
    retry) expect "$(launches_of info)/$(launches_of paste)" 3/3 ;;
    fallback) expect "$(launches_of once)/$(launches_of worker)" 6/0; exit ;;
esac
[ -n "${BASH_VERSION:-}" ] || { expect "$(launches_of worker)" 0; exit; }
expect "$(launches_of worker)" 1
case "$scenario" in
    stable|empty|offline) expect "$(launches_of query)/$(launches_of once)" 6/0 ;;
    stale|interrupted|delayed) expect "$(launches_of query)/$(launches_of once)" 3/4 ;;
    lost_count) expect "$(launches_of query)/$(launches_of once)" 3/3 ;;
    helper_missing) expect "$(launches_of query)/$(launches_of once)" 0/6 ;;
    helper_*) expect "$(launches_of query)/$(launches_of once)" 1/6 ;;
    foreground) expect "$(launches_of query)/$(launches_of once)" 4/1 ;;
    disabled) expect "$(launches_of query)" 2 ;;
esac
