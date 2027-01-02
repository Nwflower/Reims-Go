package guesttools

import "testing"

func TestGuestAgentFallbackSync(t *testing.T) {
	lockShellFixture(t)
	t.Run("reconcile", testFallbackSyncReconcile)
	t.Run("finishes_changed_upload", testFallbackSyncFinishesChangedUpload)
	t.Run("conditional_listing", testFallbackSyncConditionalListing)
	t.Run("timezone", testFallbackSyncTimezone)
	t.Run("batch", testFallbackSyncBatch)
}

func testFallbackSyncReconcile(t *testing.T) {
	parallelShellFixture(t)
	if CurrentAgentVersion <= 23 {
		t.Fatal("v23 guests need an upgrade prompt for conditional file sync")
	}
	out := runShareShellLocked(t, folderShellFixture+normalizeLF(rawGuestCurlHelpers)+fileSyncFixture+guestFileSync+`
printf old >"$SHARE_SYNC/older"
printf old >"$SHARE_SYNC/same-second"
printf new >"$SHARE_SYNC/guest-change"
printf new >"$SHARE_SYNC/guest-older"
printf big >"$SHARE_SYNC/guest-oversize"
printf old >"$SHARE_SYNC/unchanged-drift"
printf old >"$SHARE_SYNC/unreadable"
printf old >"$SHARE_SYNC/size-download"
printf new >"$SHARE_SYNC/size-upload"
printf new >"$SHARE_SYNC/size-tie"
printf old >"$SHARE_SYNC/verify"
printf 'old\t"old"\tdigest\t%s\n' older same-second guest-change guest-older guest-oversize unchanged-drift unreadable >"$APP_DIR/file-sync-abcd-root.tsv"
printf '%s\n' \
    '50 3 "new" older' \
    '100 3 "new" same-second' \
    '100 3 "old" guest-change' \
    '100 3 "old" guest-older' \
    '100 3 "old" guest-oversize' \
    '50 3 "old" unchanged-drift' \
    '100 3 "old" unreadable' \
    '101 4 "new" size-download' \
    '100 4 "new" size-tie' \
    '99 4 "old" size-upload' \
    '100 3 "old" verify' \
    '100 3 "new" new-file' | tr ' ' '\t' >listing
sync_files
expect "$(cat stat-batches)" 11
for path in older same-second new-file; do
    expect "$(cat "$SHARE_SYNC/$path")" new
done
expect "$(cat "$SHARE_SYNC/size-download")" long
expect "$(cat "$SHARE_SYNC/size-tie")" new
expect "$(cat "$SHARE_SYNC/guest-oversize")" big
expect "$(cat "$SHARE_SYNC/unchanged-drift")" old
expect "$(cat "$SHARE_SYNC/unreadable")" old
expect "$(cat "$SHARE_SYNC/verify")" old
expect "$(awk -F '\t' '$6 == "unreadable" { print $1 }' "$sync_plan")" ""
expect "$(awk -F '\t' '$6 == "guest-oversize" { print $1 }' "$sync_plan")" ""
expect "$(awk -F '\t' '$6 == "unchanged-drift" { print $1 }' "$sync_plan")" ""
expect "$(sort calls)" "$(printf '%s\n' \
    'GET new-file' 'GET older' 'GET same-second' 'GET size-download' \
    'HEAD verify' 'PUT guest-change' 'PUT guest-older' 'PUT size-upload')"
expect "$(awk -F '\t' '$4 == "unreadable" { print $1, $2, $3 }' "$APP_DIR/file-sync-abcd-root.tsv")" 'old "old" digest'
`, map[string]string{"stat": fileSyncStat})
	if out != "" {
		t.Fatalf("unexpected sync output: %s", out)
	}
}

// A file still being written when its upload starts leaves a truncated host copy
// with the same timestamp. The next round must upload the finished file.
func testFallbackSyncFinishesChangedUpload(t *testing.T) {
	parallelShellFixture(t)
	out := runShareShellLocked(t, folderShellFixture+normalizeLF(rawGuestCurlHelpers)+fileSyncFixture+guestFileSync+`
printf part >"$SHARE_SYNC/growing"
printf 'old\t"old"\tdigest\tgrowing\n' >"$APP_DIR/file-sync-abcd-root.tsv"
printf '100\t3\t"old"\tgrowing\n' >listing
sync_files
expect "$(cat "$SHARE_SYNC/growing")" complete
version=second
printf '100\t4\t"new"\tgrowing\n' >listing
sync_files
expect "$(cat "$SHARE_SYNC/growing")" complete
expect "$(cat calls)" "$(printf 'PUT growing\nPUT growing')"
`, map[string]string{"stat": fileSyncStat})
	if out != "" {
		t.Fatalf("unexpected sync output: %s", out)
	}
}

func testFallbackSyncConditionalListing(t *testing.T) {
	parallelShellFixture(t)
	runShareShellLocked(t, folderShellFixture+normalizeLF(rawGuestCurlHelpers)+fileSyncFixture+guestFileSync+`
printf old >"$SHARE_SYNC/guest-change"
printf 'old\t"old"\tdigest\tguest-change\n' >"$APP_DIR/file-sync-abcd-root.tsv"
printf '100\t3\t"old"\tguest-change\n' >listing
sync_files
expect "$(cat calls)" ""
rm listing
printf new >"$SHARE_SYNC/guest-change"
sync_files
expect "$(cat calls)" "PUT guest-change"
`, map[string]string{"stat": fileSyncStat})
}

// Use the platform's real stat and touch. A host update with an older mtime
// must still win when the only local change is the timezone.
func testFallbackSyncTimezone(t *testing.T) {
	parallelShellFixture(t)
	runShareShellLocked(t, folderShellFixture+normalizeLF(rawGuestCurlHelpers)+fileSyncFixture+guestFileSync+syncTimezoneExercise, nil)
}

const syncTimezoneExercise = `
if ! stat -c '%Y' "$SHARE_SYNC" >/dev/null 2>&1; then exit 0; fi
export TZ=UTC
version=first
host_time=1700000000
printf '%s\t5\t"first"\tzone\n' "$host_time" >listing
sync_files
expect "$(cat "$SHARE_SYNC/zone")" first
expect "$(stat -c %Y "$SHARE_SYNC/zone")" "$host_time"
before=$(sync_guest_revision "$SHARE_SYNC/zone")
export TZ=Asia/Shanghai
expect "$(sync_guest_revision "$SHARE_SYNC/zone")" "$before"
sync_files
expect "$(cat calls)" "GET zone"
version=second
host_time=1600000000
printf '%s\t6\t"second"\tzone\n' "$host_time" >listing
sync_files
expect "$(cat "$SHARE_SYNC/zone")" second
expect "$(stat -c %Y "$SHARE_SYNC/zone")" "$host_time"
export TZ=UTC
version=deleted
: >listing
sync_files
[ ! -e "$SHARE_SYNC/zone" ]
expect "$(cat calls)" "$(printf 'GET zone\nGET zone\nHEAD zone')"
`

func testFallbackSyncBatch(t *testing.T) {
	parallelShellFixture(t)
	runShareShellLocked(t, folderShellFixture+normalizeLF(rawGuestCurlHelpers)+fileSyncFixture+guestFileSync+`
: > listing
mkdir "$SHARE_SYNC/with spaces"
i=0
while [ "$i" -lt 2000 ]; do
    : > "$SHARE_SYNC/with spaces/file $i"
    i=$((i+1))
done
: > "$SHARE_SYNC/bad${TAB}name"
: > "$SHARE_SYNC/bad
name"
sync_apply_file() { :; }
sync_files
expect "$(awk 'END {print NR}' "$sync_plan")" 2000
expect "$(awk -F '\t' '$6 == "with spaces/file 42" {print $1}' "$sync_plan")" upload
[ "$(wc -l <stat-batches)" -lt 100 ]
`, map[string]string{"stat": `#!/bin/sh
set -eu
if [ "$2" != '%d-%i-%B' ] && [ "$2" != '%d-%i-%W' ]; then
    printf '%s\n' "$#" >>stat-batches
fi
exec /usr/bin/stat "$@"
`})
}

const fileSyncStat = `#!/bin/sh
set -eu
[ "$1" = -f ]
case "$2" in
    '%d-%i-%B') printf 'root\n' ;;
    '%Fm:%Fc:%i:%z') cat "$3"; printf '\n' ;;
    *)
        shift 2
        printf '%s\n' "$#" >> stat-batches
        result=0
        for file do
            case "${file##*/}" in
                unreadable) result=1; continue ;;
                guest-older) printf '50\t3\t' ;;
                guest-oversize) printf '90\t268435457\t' ;;
                *) printf '100\t3\t' ;;
            esac
            printf '%s\t%s\n' "$(cat "$file")" "$file"
        done
        exit "$result"
        ;;
esac
`

const fileSyncFixture = `
SHARE_SYNC="$HOME/ReimsShare"
mkdir -p "$SHARE_SYNC" "$APP_DIR"
TAB=$(printf '\t')
urlencode() { printf '%s' "$1"; }
hash_file() { printf 'digest\n'; }

curl() {
    method=GET
    limits=
    headers=
    scope=
    condition=
    validator=
    auth=
    while [ "$#" -gt 1 ]; do
        case "$1" in
            -K)
                [ "$2" = - ] || exit 1
                while IFS= read -r cfg_line; do
                    case "$cfg_line" in
                        'header = "Authorization: Bearer '*)
                            auth=${cfg_line#header = \"Authorization: Bearer }
                            auth=${auth%\"}
                            ;;
                        *) exit 1 ;;
                    esac
                done
                shift
                ;;
            -w) shift ;;
            -X) method=$2; shift ;;
            -I) method=HEAD ;;
            -D) headers=$2; shift ;;
            -o) output=$2; shift ;;
            -m|--connect-timeout|--speed-time|--speed-limit) limits="$limits $1 $2"; shift ;;
            -H)
                case "$2" in
                    'Authorization: Bearer '*) exit 1 ;;
                    'X-Reims-Sync-Scope: '*) scope=${2#X-Reims-Sync-Scope: } ;;
                    'If-None-Match: '*) validator=${2#If-None-Match: } ;;
                    'If-Match: '*) condition=${2#If-Match: } ;;
                    *) exit 1 ;;
                esac
                shift
                ;;
            --data-binary) data=${2#@}; shift ;;
            -fsS|-sS) ;;
            *) exit 1 ;;
        esac
        shift
    done
    [ "$auth" = "$REIMS_TOKEN" ] || exit 1
    if [ "$1" = "$REIMS_HOST_URL/v1/files?sync=1" ]; then
        printf 'X-Reims-Sync-Scope: abcd\nETag: "%s"\n' "${version:-listing}" >"$headers"
        if [ "$validator" = "\"${version:-listing}\"" ]; then
            printf 304
            return
        fi
        cp listing "$output"
        printf 200
        return
    fi
    path=${1#"$REIMS_HOST_URL/v1/file?path="}
    path=${path%%&*}
    [ "$scope" = abcd ] || exit 1
    case "$method" in
        GET|PUT) [ "$limits" = ' --connect-timeout 10 --speed-time 30 --speed-limit 1024' ] || exit 1 ;;
        HEAD) [ "$limits" = ' -m 15' ] || [ "$limits" = ' -m 10' ] || exit 1 ;;
        *) exit 1 ;;
    esac
    case "$method:$path:$condition" in
        PUT:zone:*)
            printf 'PUT zone\n' >>calls
            return 1
            ;;
        GET:zone:\"first\"|GET:zone:\"second\")
            printf '%s' "$version" >"$output"
            printf 'ETag: "%s"\nX-File-Mtime: %s\n' "$version" "$host_time" >"$headers"
            printf 'GET zone\n' >>calls
            return
            ;;
        HEAD:zone:)
            printf 'HEAD zone\n' >>calls
            printf 404
            return
            ;;
        GET:older:\"new\"|GET:same-second:\"new\"|GET:new-file:\"new\")
            printf new >"$output"
            ;;
        GET:size-download:\"new\")
            printf long >"$output"
            ;;
        PUT:guest-change:\"old\"|PUT:guest-older:\"old\"|PUT:size-upload:\"old\")
            [ "$(cat "$data")" = new ] || exit 1
            ;;
        PUT:growing:\"old\")
            [ "$(cat "$data")" = part ] || exit 1
            printf complete >"$data"
            ;;
        PUT:growing:\"new\")
            [ "$(cat "$data")" = complete ] || exit 1
            ;;
        HEAD:verify:\"old\") ;;
        *) exit 1 ;;
    esac
    printf '%s %s\n' "$method" "$path" >>calls
    printf 'ETag: "new"\nX-Reims-File-SHA256: digest\n' >"$headers"
}
`
