package installer

import (
	"archive/zip"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/Nwflower/reims-go/internal/netproxy"
)

const (
	// AppleIPSWCatalogURL is Apple's official macOS IPSW catalog XML used by
	// Virtualization.framework (VirtualMac2,1).
	AppleIPSWCatalogURL = "https://mesu.apple.com/assets/macos/com_apple_macOSIPSW/com_apple_macOSIPSW.xml"
	ipswUserAgent       = "InetURL/1.0"
	ipswVirtualMacModel = "VirtualMac2,1"
)

var ipswNamePattern = regexp.MustCompile(`^UniversalMac_([0-9]{1,3}\.[0-9]{1,3}(?:\.[0-9]{1,3})?)_([0-9]{1,4}[A-Z][0-9]{1,8}[a-z]?)_Restore\.ipsw$`)

// CuratedARM64RestoreReleases lists verified VirtualMac2,1 IPSWs supported by
// the ReimsGraphics ARM64 display driver, newest first.
var CuratedARM64RestoreReleases = []Release{
	{
		Title:   "macOS 27.3.1",
		Version: "27.3.1",
		Build:   "26C91",
		Size:    25_731_481_818,
		URL:     "https://updates.cdn-apple.com/2026FallFCS/b4fd2908-58c9-4027-b19b-0a631089ba22/UniversalMac_27.3.1_26C91_Restore.ipsw",
		Digest:  "5069a448777fa91c545c0175efa9fae459804ea1",
	},
	{
		Title:   "macOS 27.2.1",
		Version: "27.2.1",
		Build:   "26B131",
		Size:    25_595_954_706,
		URL:     "https://updates.cdn-apple.com/2026FallFCS/c202a724-db7e-4d56-917b-110aa0226507/UniversalMac_27.2.1_26B131_Restore.ipsw",
		Digest:  "834e8fd6d68520b2cabf0dc66cea28c2fc1462df",
	},
	{
		Title:   "macOS 26.6.2",
		Version: "26.6.2",
		Build:   "25G83",
		Size:    19_772_231_540,
		URL:     "https://updates.cdn-apple.com/2026SummerFCS/fullrestores/140-75212/A2A24B94-1FC1-45A3-93F7-C51B02AF1F4D/UniversalMac_26.6.2_25G83_Restore.ipsw",
		Digest:  "4833c12d9d8d330d47216edbcaaf8cb4b926c99a",
	},
	{
		Title:   "macOS 15.6.1",
		Version: "15.6.1",
		Build:   "24G90",
		Size:    16_814_137_790,
		URL:     "https://updates.cdn-apple.com/2025SummerFCS/fullrestores/093-10809/CFD6DD38-DAF0-40DA-854F-31AAD1294C6F/UniversalMac_15.6.1_24G90_Restore.ipsw",
		Digest:  "a19ba56bb931769580060647a466c5b2d09da761",
	},
	{
		Title:   "macOS 14.6.1",
		Version: "14.6.1",
		Build:   "23G93",
		Size:    14_790_601_661,
		URL:     "https://updates.cdn-apple.com/2024SummerFCS/fullrestores/062-52859/932E0A8F-6644-4759-82DA-F8FA8DEA806A/UniversalMac_14.6.1_23G93_Restore.ipsw",
		Digest:  "eb53bb5843675c4ab86765353322841941926c90",
	},
}

// IPSWManifestInfo captures verified metadata extracted from an IPSW's
// BuildManifest.plist.
type IPSWManifestInfo struct {
	Version    string
	Build      string
	HasVMA2    bool
	ProductIDs []string
}

func ipswImageName(version, build string) string {
	return "UniversalMac_" + version + "_" + build + "_Restore.ipsw"
}

func isAllowedAppleIPSWURL(u *url.URL) bool {
	if u == nil || (u.Scheme != "https" && u.Scheme != "http") || u.User != nil || u.Fragment != "" {
		return false
	}
	if u.Scheme == "https" && u.Port() != "" && u.Port() != "443" {
		return false
	}
	host := strings.ToLower(u.Hostname())
	return host == "updates.cdn-apple.com" || host == "updates.apple.com" || host == "mesu.apple.com"
}

func isHTTPSAppleCDNURL(u *url.URL) bool {
	if u == nil || u.Scheme != "https" || u.User != nil || u.Fragment != "" || (u.Port() != "" && u.Port() != "443") {
		return false
	}
	host := strings.ToLower(u.Hostname())
	return host == "updates.cdn-apple.com" || host == "updates.apple.com"
}

func ipswCatalogClient() *http.Client {
	transport := netproxy.NewTransport()
	transport.ResponseHeaderTimeout = 30 * time.Second
	return &http.Client{
		Transport: transport,
		Timeout:   45 * time.Second,
	}
}

// ParseAppleIPSWCatalog parses Apple's com_apple_macOSIPSW.xml plist and returns
// VirtualMac2,1 restore entries, borrowing SHA-1 digests from physical Mac entries
// sharing the same FirmwareURL when VirtualMac2,1 omits FirmwareSHA1.
func ParseAppleIPSWCatalog(raw []byte) ([]Release, error) {
	root, err := readCatalogDict(raw)
	if err != nil {
		return nil, fmt.Errorf("parse Apple IPSW catalog: %w", err)
	}
	digests := map[string]string{}
	collectIPSWDigests(root, digests)

	byVersion, ok := root["MobileDeviceSoftwareVersionsByVersion"].(plistDict)
	if !ok {
		return nil, errors.New("Apple IPSW catalog missing MobileDeviceSoftwareVersionsByVersion")
	}
	var out []Release
	seen := map[string]bool{}
	for _, v := range byVersion {
		verDict, ok := v.(plistDict)
		if !ok {
			continue
		}
		models, ok := verDict["MobileDeviceSoftwareVersions"].(plistDict)
		if !ok {
			continue
		}
		builds, ok := models[ipswVirtualMacModel].(plistDict)
		if !ok {
			continue
		}
		for _, b := range builds {
			buildDict, ok := b.(plistDict)
			if !ok {
				continue
			}
			restore, ok := buildDict["Restore"].(plistDict)
			if !ok {
				continue
			}
			ver := restore.text("ProductVersion")
			build := restore.text("BuildVersion")
			rawURL := restore.text("FirmwareURL")
			if ver == "" || build == "" || rawURL == "" {
				continue
			}
			u, err := url.Parse(rawURL)
			if err != nil || !isAllowedAppleIPSWURL(u) {
				continue
			}
			u.Scheme = "https"
			canonicalURL := u.String()
			if seen[build] {
				continue
			}
			seen[build] = true
			sha1Hex := strings.ToLower(strings.TrimSpace(restore.text("FirmwareSHA1")))
			if sha1Hex == "" {
				sha1Hex = digests[rawURL]
			}
			if sha1Hex == "" {
				sha1Hex = digests[canonicalURL]
			}
			out = append(out, Release{
				Title:   "macOS " + ver,
				Version: ver,
				Build:   build,
				URL:     canonicalURL,
				Digest:  sha1Hex,
			})
		}
	}
	sortARM64Releases(out)
	return out, nil
}

func collectIPSWDigests(node any, digests map[string]string) {
	switch v := node.(type) {
	case plistDict:
		rawURL := v.text("FirmwareURL")
		sha1Hex := strings.ToLower(strings.TrimSpace(v.text("FirmwareSHA1")))
		if rawURL != "" && len(sha1Hex) == 40 {
			digests[rawURL] = sha1Hex
			if u, err := url.Parse(rawURL); err == nil {
				u.Scheme = "https"
				digests[u.String()] = sha1Hex
			}
		}
		for _, child := range v {
			collectIPSWDigests(child, digests)
		}
	case []any:
		for _, child := range v {
			collectIPSWDigests(child, digests)
		}
	}
}

func compareVersionStrings(a, b string) int {
	pa := strings.Split(a, ".")
	pb := strings.Split(b, ".")
	n := max(len(pa), len(pb))
	for i := range n {
		var na, nb int
		if i < len(pa) {
			na, _ = strconv.Atoi(pa[i])
		}
		if i < len(pb) {
			nb, _ = strconv.Atoi(pb[i])
		}
		if na != nb {
			if na > nb {
				return 1
			}
			return -1
		}
	}
	return 0
}

func sortARM64Releases(list []Release) {
	sort.Slice(list, func(i, j int) bool {
		if cmp := compareVersionStrings(list[i].Version, list[j].Version); cmp != 0 {
			return cmp > 0
		}
		return list[i].Build > list[j].Build
	})
}

// MergeARM64RestoreReleases merges live Apple catalog entries with the curated
// Reims-vGPU supported table, deduplicating by build and keeping newest first.
func MergeARM64RestoreReleases(listed, curated []Release) []Release {
	out := make([]Release, 0, len(listed)+len(curated))
	out = append(out, listed...)
	for _, c := range curated {
		matched := false
		for i := range out {
			if strings.EqualFold(out[i].Build, c.Build) {
				if out[i].Size == 0 {
					out[i].Size = c.Size
				}
				if out[i].Digest == "" {
					out[i].Digest = c.Digest
				}
				matched = true
				break
			}
		}
		if !matched {
			out = append(out, c)
		}
	}
	sortARM64Releases(out)
	return out
}

// ListARM64RestoreReleases fetches Apple's live VirtualMac2,1 IPSW catalog and
// merges it with the curated supported table. If the live catalog is unreachable,
// the curated table is returned so downloads can still proceed by version/build.
func ListARM64RestoreReleases(ctx context.Context) ([]Release, error) {
	return listARM64RestoreReleasesFrom(ctx, ipswCatalogClient(), AppleIPSWCatalogURL)
}

func listARM64RestoreReleasesFrom(ctx context.Context, client *http.Client, catalogURL string) ([]Release, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, catalogURL, nil)
	if err != nil {
		return MergeARM64RestoreReleases(nil, CuratedARM64RestoreReleases), err
	}
	req.Header.Set("User-Agent", ipswUserAgent)
	resp, err := client.Do(req)
	if err != nil {
		return MergeARM64RestoreReleases(nil, CuratedARM64RestoreReleases), nil
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return MergeARM64RestoreReleases(nil, CuratedARM64RestoreReleases), nil
	}
	const maxCatalogBytes = 16 << 20
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxCatalogBytes+1))
	if err != nil || len(raw) > maxCatalogBytes {
		return MergeARM64RestoreReleases(nil, CuratedARM64RestoreReleases), nil
	}
	listed, err := ParseAppleIPSWCatalog(raw)
	if err != nil {
		return MergeARM64RestoreReleases(nil, CuratedARM64RestoreReleases), nil
	}
	return MergeARM64RestoreReleases(listed, CuratedARM64RestoreReleases), nil
}

// PickARM64RestoreRelease selects a release by "latest", exact version (e.g. "27.2.1"),
// major version (e.g. "27"), or build (e.g. "26B131").
func PickARM64RestoreRelease(releases []Release, want string) (Release, error) {
	if len(releases) == 0 {
		return Release{}, errors.New("no ARM64 macOS IPSW releases available")
	}
	q := strings.TrimSpace(want)
	if q == "" || strings.EqualFold(q, "latest") {
		return releases[0], nil
	}
	for _, r := range releases {
		if strings.EqualFold(r.Build, q) || strings.EqualFold(r.Version, q) {
			return r, nil
		}
	}
	for _, r := range releases {
		if strings.HasPrefix(r.Version, q+".") {
			return r, nil
		}
	}
	return Release{}, fmt.Errorf("unknown ARM64 macOS IPSW release %q", want)
}

// InspectIPSWManifest opens an IPSW ZIP archive and parses BuildManifest.plist
// to verify ProductVersion, ProductBuildVersion, and VirtualMac2,1 support.
func InspectIPSWManifest(ipswPath string) (IPSWManifestInfo, error) {
	zr, err := zip.OpenReader(ipswPath)
	if err != nil {
		return IPSWManifestInfo{}, fmt.Errorf("open IPSW archive: %w", err)
	}
	defer zr.Close()
	for _, f := range zr.File {
		if f.Name != "BuildManifest.plist" {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			return IPSWManifestInfo{}, fmt.Errorf("open BuildManifest.plist: %w", err)
		}
		const maxManifestBytes = 32 << 20
		raw, readErr := io.ReadAll(io.LimitReader(rc, maxManifestBytes+1))
		_ = rc.Close()
		if readErr != nil {
			return IPSWManifestInfo{}, readErr
		}
		if len(raw) > maxManifestBytes {
			return IPSWManifestInfo{}, errors.New("BuildManifest.plist exceeds 32 MiB")
		}
		dict, err := readCatalogDict(raw)
		if err != nil {
			return IPSWManifestInfo{}, fmt.Errorf("parse BuildManifest.plist: %w", err)
		}
		info := IPSWManifestInfo{
			Version: dict.text("ProductVersion"),
			Build:   dict.text("ProductBuildVersion"),
		}
		if products, ok := dict["SupportedProductTypes"].([]any); ok {
			for _, item := range products {
				if s, ok := item.(string); ok {
					info.ProductIDs = append(info.ProductIDs, s)
					if s == ipswVirtualMacModel {
						info.HasVMA2 = true
					}
				}
			}
		}
		if info.Version == "" || info.Build == "" {
			return IPSWManifestInfo{}, errors.New("BuildManifest.plist missing ProductVersion or ProductBuildVersion")
		}
		return info, nil
	}
	return IPSWManifestInfo{}, errors.New("IPSW archive does not contain BuildManifest.plist")
}

func validateIPSWReleaseURL(r Release, allowAnyHost bool) (string, error) {
	u, err := url.Parse(r.URL)
	name := ipswImageName(r.Version, r.Build)
	if err != nil || !ipswNamePattern.MatchString(name) || path.Base(u.Path) != name {
		return "", errors.New("Apple restore catalog returned an invalid IPSW image")
	}
	if !allowAnyHost && !isHTTPSAppleCDNURL(u) {
		return "", errors.New("Apple restore catalog URL is not on Apple's HTTPS CDN")
	}
	return name, nil
}
