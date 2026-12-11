package app

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/Nwflower/reims-go/internal/netproxy"
)

const (
	qqGroupID            = "1136042744"
	qqGroupShortURL      = "https://qm.qq.com/q/TBmRJlVbSo"
	qqGroupProtocolURL   = "tencent://groupwpa/"
	qqGroupAuthCacheTTL  = 10 * time.Minute
	qqGroupLookupTimeout = 5 * time.Second
)

var errQQNotInstalled = errors.New("qq not installed")

type qqGroupAuth struct {
	groupCode string
	authKey   string
}

type qqGroupWPAParam struct {
	GroupUin  string `json:"groupUin"`
	TimeStamp int64  `json:"timeStamp"`
	AuthKey   string `json:"authKey"`
	Auth      string `json:"auth"`
}

type qqGroupAuthCacheState struct {
	sync.Mutex
	at   time.Time
	auth *qqGroupAuth
}

// CanOpenQQGroup reports whether a local QQ protocol handler is installed and
// ready to be launched directly without opening a browser.
func (a *App) CanOpenQQGroup() bool {
	return hasQQProtocolHandler()
}

// OpenQQGroup launches the local QQ desktop client directly to the community
// group join dialog via the tencent://groupwpa/ protocol. It returns an error
// rather than falling back to a web browser when QQ is not installed or the
// invite token cannot be resolved.
func (a *App) OpenQQGroup() error {
	if !hasQQProtocolHandler() {
		return errQQNotInstalled
	}
	auth, err := a.resolveQQGroupAuth(a.baseCtx())
	if err != nil {
		return err
	}
	schemeURL := buildQQGroupSchemeURL(auth.groupCode, auth.authKey, time.Now())
	return launchQQProtocol(schemeURL)
}

func (a *App) resolveQQGroupAuth(ctx context.Context) (qqGroupAuth, error) {
	a.updates.qqGroup.Lock()
	if a.updates.qqGroup.auth != nil && time.Since(a.updates.qqGroup.at) < qqGroupAuthCacheTTL {
		cached := *a.updates.qqGroup.auth
		a.updates.qqGroup.Unlock()
		return cached, nil
	}
	a.updates.qqGroup.Unlock()

	if ctx == nil {
		ctx = context.Background()
	}
	reqCtx, cancel := context.WithTimeout(ctx, qqGroupLookupTimeout)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, qqGroupShortURL, nil)
	if err != nil {
		return qqGroupAuth{}, err
	}
	client := &http.Client{
		Transport: netproxy.NewTransport(),
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	resp, err := client.Do(req)
	if err != nil {
		return qqGroupAuth{}, fmt.Errorf("resolve QQ group invite: %w", err)
	}
	defer resp.Body.Close()

	location := strings.TrimSpace(resp.Header.Get("Location"))
	if location == "" {
		return qqGroupAuth{}, fmt.Errorf("QQ group invite did not redirect (HTTP %d)", resp.StatusCode)
	}
	auth, err := parseQQGroupRedirect(location)
	if err != nil {
		return qqGroupAuth{}, err
	}

	a.updates.qqGroup.Lock()
	copyAuth := auth
	a.updates.qqGroup.at = time.Now()
	a.updates.qqGroup.auth = &copyAuth
	a.updates.qqGroup.Unlock()
	return auth, nil
}

func parseQQGroupRedirect(location string) (qqGroupAuth, error) {
	u, err := url.Parse(strings.TrimSpace(location))
	if err != nil {
		return qqGroupAuth{}, fmt.Errorf("parse QQ group redirect: %w", err)
	}
	if !strings.EqualFold(u.Scheme, "https") {
		return qqGroupAuth{}, errors.New("unexpected non-HTTPS QQ group redirect")
	}
	q := u.Query()
	authKey := strings.TrimSpace(q.Get("authKey"))
	if authKey == "" {
		return qqGroupAuth{}, errors.New("QQ group redirect missing authKey")
	}

	groupCode := qqGroupID
	if busiData := strings.TrimSpace(q.Get("busi_data")); busiData != "" {
		if decoded, ok := decodeBase64Flexible(busiData); ok {
			var payload struct {
				GroupCode string `json:"groupCode"`
			}
			if json.Unmarshal(decoded, &payload) == nil && isDigits(payload.GroupCode) {
				groupCode = payload.GroupCode
			}
		}
	}
	return qqGroupAuth{
		groupCode: groupCode,
		authKey:   authKey,
	}, nil
}

func buildQQGroupSchemeURL(groupUin, authKey string, now time.Time) string {
	raw, _ := json.Marshal(qqGroupWPAParam{
		GroupUin:  groupUin,
		TimeStamp: now.UnixMilli(),
		AuthKey:   authKey,
		Auth:      "",
	})
	return qqGroupProtocolURL + "?subcmd=all&param=" + strings.ToUpper(hex.EncodeToString(raw)) + "&jump_from="
}

func validateQQGroupProtocolURL(uri string) (string, error) {
	uri = strings.TrimSpace(uri)
	if !strings.HasPrefix(uri, qqGroupProtocolURL+"?") || strings.ContainsAny(uri, "\x00\r\n") {
		return "", errors.New("refusing to open non-QQ-group protocol URL")
	}
	return uri, nil
}

func decodeBase64Flexible(s string) ([]byte, bool) {
	for _, enc := range []*base64.Encoding{
		base64.StdEncoding,
		base64.RawStdEncoding,
		base64.URLEncoding,
		base64.RawURLEncoding,
	} {
		if b, err := enc.DecodeString(s); err == nil {
			return b, true
		}
	}
	return nil, false
}

func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func extractCommandExecutable(cmd string) string {
	cmd = strings.TrimSpace(cmd)
	if cmd == "" {
		return ""
	}
	if cmd[0] == '"' {
		if end := strings.IndexByte(cmd[1:], '"'); end > 0 {
			return strings.TrimSpace(cmd[1 : 1+end])
		}
		return ""
	}
	if sp := strings.IndexAny(cmd, " \t"); sp > 0 {
		return cmd[:sp]
	}
	return cmd
}
