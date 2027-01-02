package installer

import (
	"bytes"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/Nwflower/reims-go/internal/downloader"
	"github.com/Nwflower/reims-go/internal/netproxy"
)

// Apple indexes Big Sur under 10.16 in merged catalog names.
const catalogURL = "https://swscan.apple.com/content/catalogs/others/index-26-15-14-13-12-10.16-10.15-10.14-10.13-10.12-10.11-10.10-10.9-mountainlion-lion-snowleopard-leopard.merged-1.sucatalog"

func (c *Client) metadataClient() *http.Client {
	if c.httpClient != nil {
		return c.httpClient
	}
	client := netproxy.NewClient()
	client.Timeout = 45 * time.Second
	client.CheckRedirect = downloader.CheckSameOriginRedirect
	return client
}

func appleMetadata(ctx context.Context, client *http.Client, raw string, limit int64) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, raw, nil)
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("Apple metadata HTTP %d", resp.StatusCode)
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if int64(len(b)) > limit {
		return nil, errors.New("Apple metadata too large")
	}
	return b, err
}

func catalogAsset(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.User != nil || u.Port() != "" || (u.Scheme != "http" && u.Scheme != "https") {
		return ""
	}
	host := strings.ToLower(u.Hostname())
	if !strings.HasSuffix(host, ".apple.com") && !strings.HasSuffix(host, ".cdn-apple.com") {
		return ""
	}
	u.Scheme = "https"
	return u.String()
}

// The catalog is an XML plist. Distribution files embed the same dict in
// installer-gui-script/auxinfo. Only simple plist values are needed here.
type plistDict map[string]any

func (p plistDict) text(key string) string { v, _ := p[key].(string); return v }

func plistValue(d *xml.Decoder, start xml.StartElement, depth int) (any, error) {
	if depth > 32 {
		return nil, errors.New("catalog nesting limit")
	}
	if start.Name.Local != "dict" && start.Name.Local != "array" {
		var text string
		err := d.DecodeElement(&text, &start)
		return strings.TrimSpace(text), err
	}
	obj := plistDict{}
	var list []any
	var key string
	for {
		tok, err := d.Token()
		if err != nil {
			return nil, err
		}
		switch t := tok.(type) {
		case xml.EndElement:
			if start.Name.Local == "array" {
				return list, nil
			}
			if key != "" {
				return nil, errors.New("missing plist value")
			}
			return obj, nil
		case xml.StartElement:
			if start.Name.Local == "dict" && key == "" {
				if t.Name.Local != "key" {
					return nil, errors.New("missing plist key")
				}
				if err := d.DecodeElement(&key, &t); err != nil {
					return nil, err
				}
				continue
			}
			v, err := plistValue(d, t, depth+1)
			if err != nil {
				return nil, err
			}
			if start.Name.Local == "array" {
				list = append(list, v)
			} else {
				obj[key] = v
				key = ""
			}
		}
	}
}

func readCatalogDict(raw []byte) (plistDict, error) {
	d := xml.NewDecoder(bytes.NewReader(raw))
	for {
		token, err := d.Token()
		if err != nil {
			return nil, err
		}
		start, ok := token.(xml.StartElement)
		if !ok || start.Name.Local != "dict" {
			continue
		}
		v, err := plistValue(d, start, 0)
		if err != nil {
			return nil, err
		}
		return v.(plistDict), nil
	}
}

var productVersion = regexp.MustCompile("^[0-9]{1,2}(\\.[0-9]{1,3}){0,3}$")
var productBuild = regexp.MustCompile("^[a-zA-Z0-9]{1,32}$")

func (c *Client) ListOffline(ctx context.Context, update func(Update)) ([]Release, error) {
	if update != nil {
		update(Update{Kind: KindStep, Message: "reading Apple's software update catalog", Percent: -1})
	}
	client := c.metadataClient()
	defer client.CloseIdleConnections()
	data, err := appleMetadata(ctx, client, catalogURL, 64<<20)
	if err != nil {
		return nil, err
	}
	catalog, err := readCatalogDict(data)
	if err != nil {
		return nil, err
	}
	products, _ := catalog["Products"].(plistDict)
	var releases []Release
	var lastErr error
	for id, item := range products {
		product, _ := item.(plistDict)
		packages, _ := product["Packages"].([]any)
		for _, v := range packages {
			pkg, _ := v.(plistDict)
			asset := catalogAsset(pkg.text("URL"))
			if !strings.HasSuffix(asset, "/InstallAssistant.pkg") {
				continue
			}
			size, err := strconv.ParseInt(pkg.text("Size"), 10, 64)
			integrity := catalogAsset(pkg.text("IntegrityDataURL"))
			if err != nil || size <= 0 || size > 64<<30 || integrity == "" {
				continue
			}
			dist, _ := product["Distributions"].(plistDict)
			link := catalogAsset(dist.text("English"))
			if link == "" {
				link = catalogAsset(dist.text("en"))
			}
			if link == "" {
				continue
			}
			b, err := appleMetadata(ctx, client, link, 4<<20)
			if err != nil {
				lastErr = err
				continue
			}
			props, err := readCatalogDict(b)
			if err != nil {
				lastErr = err
				continue
			}
			version, build := props.text("macOSProductVersion"), props.text("macOSProductBuildVersion")
			if version == "" {
				version = props.text("VERSION")
			}
			if build == "" {
				build = props.text("BUILD")
			}
			if !productVersion.MatchString(version) || !productBuild.MatchString(build) {
				continue
			}
			major, _, _ := strings.Cut(version, ".")
			board, ok := resolveOnlineRelease(builtinOnlineReleases, major)
			if !ok || !strings.HasSuffix(board.Name, " "+major) {
				continue
			}
			posted, _, _ := strings.Cut(product.text("PostDate"), "T")
			releases = append(releases, Release{Product: id, Title: strings.TrimSuffix(board.Name, " "+major), Version: version, Build: build, Posted: posted, Size: size, URL: asset, IntegrityURL: integrity, Digest: pkg.text("Digest")})
		}
	}
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if len(releases) == 0 {
		if lastErr != nil {
			return nil, lastErr
		}
		return nil, errors.New("no supported InstallAssistant packages in Apple catalog")
	}
	sort.Slice(releases, func(i, j int) bool {
		a, b := releases[i], releases[j]
		if a.Posted != b.Posted {
			return a.Posted > b.Posted
		}
		left, right := strings.Split(a.Version, "."), strings.Split(b.Version, ".")
		for k := 0; k < min(len(left), len(right)); k++ {
			x, _ := strconv.Atoi(left[k])
			y, _ := strconv.Atoi(right[k])
			if x != y {
				return x > y
			}
		}
		if len(left) != len(right) {
			return len(left) > len(right)
		}
		return a.Product > b.Product
	})
	return releases, nil
}
