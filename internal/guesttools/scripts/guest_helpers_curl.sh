reims_curl_auth_header() {
    _reims_tok=$1
    case "$_reims_tok" in
        ""|*"
"*|*"$(printf '\r')"*) return 1 ;;
    esac
    case "$_reims_tok" in
        *\\*)
            _reims_esc=""
            while :; do
                case "$_reims_tok" in
                    *\\*)
                        _reims_esc="${_reims_esc}${_reims_tok%%\\*}\\\\"
                        _reims_tok=${_reims_tok#*\\}
                        ;;
                    *)
                        _reims_esc="${_reims_esc}${_reims_tok}"
                        break
                        ;;
                esac
            done
            _reims_tok=$_reims_esc
            ;;
    esac
    case "$_reims_tok" in
        *\"*)
            _reims_esc=""
            while :; do
                case "$_reims_tok" in
                    *\"*)
                        _reims_esc="${_reims_esc}${_reims_tok%%\"*}\\\""
                        _reims_tok=${_reims_tok#*\"}
                        ;;
                    *)
                        _reims_esc="${_reims_esc}${_reims_tok}"
                        break
                        ;;
                esac
            done
            _reims_tok=$_reims_esc
            ;;
    esac
    printf 'header = "Authorization: Bearer %s"\n' "$_reims_tok"
}

# Feeds Authorization via stdin (-K -) so the Bearer token never appears in argv.
# Callers must not pass stdin body options (@- / -T -).
reims_curl() {
    _reims_auth_cfg=$(reims_curl_auth_header "${REIMS_TOKEN:-}") || return 1
    curl -K - ${1+"$@"} <<EOF
$_reims_auth_cfg
EOF
}
