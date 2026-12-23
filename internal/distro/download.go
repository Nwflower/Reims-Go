package distro

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha512"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/Nwflower/reims-go/internal/fetch"
	"github.com/Nwflower/reims-go/internal/netproxy"
)

const (
	defaultMaxAssetBytes = int64(8) << 30 // 8 GiB
	maxChecksumBytes     = 2 << 20        // 2 MiB
	maxRedirects         = 10
)

var (
	reSafeSegment = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
	reBSDChecksum = regexp.MustCompile(`^(SHA256|SHA512)\s*\(([^)]+)\)\s*=\s*([0-9A-Fa-f]{64,128})$`)
)

// Downloader fetches official upstream Linux distribution assets over HTTPS,
// validates redirect targets, verifies SHA-256 or SHA-512 integrity, and
// commits files atomically into <DataRoot>/images/<distro-id>/<filename>.
type Downloader struct {
	DataRoot string
	Client   *http.Client
	MaxBytes int64
}

// TargetPath computes and validates the destination path inside
// <DataRoot>/images/<distro-id>/<filename>.
func (d *Downloader) TargetPath(distroID string, asset OfficialAsset) (string, error) {
	root := strings.TrimSpace(d.DataRoot)
	if root == "" {
		return "", errors.New("data root is required")
	}
	id := strings.TrimSpace(distroID)
	if !reSafeSegment.MatchString(id) {
		return "", fmt.Errorf("invalid distribution id %q", distroID)
	}
	name := strings.TrimSpace(asset.Filename)
	if name == "" || !reSafeSegment.MatchString(name) || filepath.Base(name) != name {
		return "", fmt.Errorf("invalid asset filename %q", asset.Filename)
	}
	return filepath.Join(root, "images", id, name), nil
}

// ResolveChecksum returns the checksum algorithm ("sha256" or "sha512") and
// expected lowercase hex digest for asset.
func (d *Downloader) ResolveChecksum(ctx context.Context, asset OfficialAsset) (algo, digest string, err error) {
	return d.resolveChecksumWithCache(ctx, asset, nil)
}

// ResolveAlpineLatest fetches Alpine's rolling latest-releases.yaml over HTTPS
// and resolves the latest filename, URL, and SHA-256 for flavor (e.g. "alpine-minirootfs").
func (d *Downloader) ResolveAlpineLatest(ctx context.Context, indexURL, flavor string) (OfficialAsset, error) {
	parsed, err := validateOfficialHTTPSURL(indexURL)
	if err != nil {
		return OfficialAsset{}, fmt.Errorf("alpine index URL: %w", err)
	}
	raw, err := d.fetchTextDoc(ctx, parsed, nil)
	if err != nil {
		return OfficialAsset{}, fmt.Errorf("fetch alpine index: %w", err)
	}
	file, sha, ver, err := parseAlpineLatestYAML(bytes.NewReader(raw), flavor)
	if err != nil {
		return OfficialAsset{}, err
	}
	baseURL := strings.TrimSuffix(indexURL, "latest-releases.yaml")
	return OfficialAsset{
		ID:            fmt.Sprintf("%s-%s", flavor, ver),
		Filename:      file,
		Role:          "rootfs",
		URL:           baseURL + file,
		IndexURL:      indexURL,
		ChecksumURL:   baseURL + file + ".sha256",
		ChecksumAlgo:  ChecksumAlgoSHA256,
		ChecksumEntry: file,
		SHA256:        sha,
		AllowedHosts:  []string{parsed.Hostname()},
		Arch:          "amd64",
		BootMode:      BootModeWSLRootFS,
	}, nil
}

// DownloadAsset downloads a single official asset over HTTPS, verifies its
// checksum, and commits it atomically into <DataRoot>/images/<distro-id>/<filename>.
func (d *Downloader) DownloadAsset(ctx context.Context, distroID string, asset OfficialAsset, onProgress fetch.Progress) (string, error) {
	return d.downloadAssetWithCache(ctx, distroID, asset, onProgress, nil)
}

// DownloadAssets downloads a multi-file official asset set (such as Debian or
// Ubuntu kernel + initrd) while fetching each ChecksumURL once per session so
// every file in the set is verified against the same official checksum snapshot.
func (d *Downloader) DownloadAssets(ctx context.Context, distroID string, assets []OfficialAsset, onProgress func(assetID string, done, total int64)) ([]string, error) {
	if len(assets) == 0 {
		return nil, errors.New("at least one asset is required")
	}
	cache := make(map[string][]byte)
	paths := make([]string, 0, len(assets))
	for _, asset := range assets {
		var prog fetch.Progress
		if onProgress != nil {
			id := asset.ID
			prog = func(done, total int64) { onProgress(id, done, total) }
		}
		p, err := d.downloadAssetWithCache(ctx, distroID, asset, prog, cache)
		if err != nil {
			return nil, err
		}
		paths = append(paths, p)
	}
	return paths, nil
}

func (d *Downloader) downloadAssetWithCache(ctx context.Context, distroID string, asset OfficialAsset, onProgress fetch.Progress, sumCache map[string][]byte) (string, error) {
	assetURL := strings.TrimSpace(asset.URL)
	parsed, err := validateOfficialHTTPSURL(assetURL)
	if err != nil {
		return "", fmt.Errorf("asset URL: %w", err)
	}
	finalPath, err := d.TargetPath(distroID, asset)
	if err != nil {
		return "", err
	}
	algo, expectedDigest, err := d.resolveChecksumWithCache(ctx, asset, sumCache)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(filepath.Dir(finalPath), 0o755); err != nil {
		return "", err
	}
	maxBytes := d.MaxBytes
	if maxBytes <= 0 {
		maxBytes = defaultMaxAssetBytes
	}
	dlClient := d.clientFor(parsed, asset.AllowedHosts, 0)
	if algo == ChecksumAlgoSHA512 {
		partPath := finalPath + ".part"
		err := fetch.ResumeValidated(ctx, dlClient, assetURL, finalPath, partPath, maxBytes, onProgress, func(vctx context.Context, candidate string) error {
			got, herr := fileSHA512Ctx(vctx, candidate)
			if herr != nil {
				return herr
			}
			if !strings.EqualFold(got, expectedDigest) {
				return &fetch.InvalidDownloadError{
					Err: fmt.Errorf("SHA-512 mismatch for %s: got %s, want %s", asset.Filename, got, expectedDigest),
				}
			}
			return nil
		})
		if err != nil {
			return "", err
		}
		return finalPath, nil
	}
	return fetch.ResumeDirect(ctx, dlClient, assetURL, finalPath, asset.SizeBytes, expectedDigest, onProgress, fetch.ResumeOptions{
		MaxBytes:     maxBytes,
		StallTimeout: 45 * time.Second,
	})
}

func (d *Downloader) resolveChecksumWithCache(ctx context.Context, asset OfficialAsset, sumCache map[string][]byte) (string, string, error) {
	algo := strings.ToLower(strings.TrimSpace(asset.ChecksumAlgo))
	if algo == "" {
		if strings.TrimSpace(asset.SHA512) != "" {
			algo = ChecksumAlgoSHA512
		} else {
			algo = ChecksumAlgoSHA256
		}
	}
	if algo != ChecksumAlgoSHA256 && algo != ChecksumAlgoSHA512 {
		return "", "", fmt.Errorf("unsupported checksum algorithm %q", algo)
	}

	if algo == ChecksumAlgoSHA256 {
		if pinned := strings.TrimSpace(asset.SHA256); pinned != "" {
			if !isHexLen(pinned, 64) {
				return "", "", fmt.Errorf("invalid pinned SHA-256 digest %q", pinned)
			}
			return algo, strings.ToLower(pinned), nil
		}
	} else if pinned := strings.TrimSpace(asset.SHA512); pinned != "" {
		if !isHexLen(pinned, 128) {
			return "", "", fmt.Errorf("invalid pinned SHA-512 digest %q", pinned)
		}
		return algo, strings.ToLower(pinned), nil
	}

	sumsURL := strings.TrimSpace(asset.ChecksumURL)
	if sumsURL == "" {
		return "", "", errors.New("asset has neither a pinned checksum nor an official checksum URL")
	}
	parsed, err := validateOfficialHTTPSURL(sumsURL)
	if err != nil {
		return "", "", fmt.Errorf("checksum URL: %w", err)
	}

	var doc []byte
	if sumCache != nil {
		if cached, ok := sumCache[sumsURL]; ok {
			doc = cached
		}
	}
	if doc == nil {
		doc, err = d.fetchTextDoc(ctx, parsed, asset.AllowedHosts)
		if err != nil {
			return "", "", fmt.Errorf("fetch official checksums: %w", err)
		}
		if sumCache != nil {
			sumCache[sumsURL] = doc
		}
	}

	entry := strings.TrimSpace(asset.ChecksumEntry)
	if entry == "" {
		entry = strings.TrimSpace(asset.Filename)
	}
	digest, err := parseOfficialChecksumDoc(bytes.NewReader(doc), algo, entry, asset.Filename)
	if err != nil {
		return "", "", err
	}
	return algo, digest, nil
}

func (d *Downloader) fetchTextDoc(ctx context.Context, parsed *url.URL, allowedHosts []string) ([]byte, error) {
	client := d.clientFor(parsed, allowedHosts, 30*time.Second)
	req, err := fetch.NewRequest(ctx, parsed.String())
	if err != nil {
		return nil, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	return io.ReadAll(io.LimitReader(resp.Body, maxChecksumBytes))
}

func (d *Downloader) clientFor(initial *url.URL, allowedHosts []string, timeout time.Duration) *http.Client {
	base := d.Client
	if base == nil {
		base = netproxy.NewClient()
	}
	allowed := make(map[string]bool, len(allowedHosts)+1)
	if h := strings.ToLower(initial.Hostname()); h != "" {
		allowed[h] = true
	}
	for _, h := range allowedHosts {
		if trimmed := strings.ToLower(strings.TrimSpace(h)); trimmed != "" {
			allowed[trimmed] = true
		}
	}
	clone := *base
	clone.Timeout = timeout
	clone.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		if len(via) >= maxRedirects {
			return errors.New("download exceeded maximum redirect hops")
		}
		if req.URL == nil || !strings.EqualFold(req.URL.Scheme, "https") {
			return fmt.Errorf("redirect rejected: non-HTTPS scheme %q", req.URL.Scheme)
		}
		host := strings.ToLower(req.URL.Hostname())
		if host == "" || !allowed[host] {
			return fmt.Errorf("redirect rejected: host %q is not an approved official upstream host", host)
		}
		return nil
	}
	return &clone
}

func validateOfficialHTTPSURL(raw string) (*url.URL, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return nil, err
	}
	if !strings.EqualFold(u.Scheme, "https") {
		return nil, fmt.Errorf("only HTTPS official URLs are permitted (got %q)", u.Scheme)
	}
	if strings.TrimSpace(u.Hostname()) == "" {
		return nil, errors.New("URL host is empty")
	}
	return u, nil
}

func isHexLen(s string, wantLen int) bool {
	if len(s) != wantLen {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')) {
			return false
		}
	}
	return true
}

func parseOfficialChecksumDoc(r io.Reader, algo, entry, filename string) (string, error) {
	hexLen := 64
	bsdTag := "SHA256"
	if algo == ChecksumAlgoSHA512 {
		hexLen = 128
		bsdTag = "SHA512"
	}
	targets := candidateNames(entry, filename)
	var bareCandidates []string

	sc := bufio.NewScanner(io.LimitReader(r, maxChecksumBytes))
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if m := reBSDChecksum.FindStringSubmatch(line); len(m) == 4 {
			if m[1] == bsdTag && isHexLen(m[3], hexLen) && matchesCandidate(m[2], targets) {
				return strings.ToLower(m[3]), nil
			}
			continue
		}
		fields := strings.Fields(line)
		if len(fields) == 0 || !isHexLen(fields[0], hexLen) {
			continue
		}
		if len(fields) == 1 {
			bareCandidates = append(bareCandidates, strings.ToLower(fields[0]))
			continue
		}
		name := strings.TrimPrefix(fields[1], "*")
		if matchesCandidate(name, targets) {
			return strings.ToLower(fields[0]), nil
		}
	}
	if err := sc.Err(); err != nil {
		return "", err
	}
	if len(bareCandidates) == 1 {
		return bareCandidates[0], nil
	}
	return "", fmt.Errorf("official checksum document has no %s entry for %q", strings.ToUpper(algo), entry)
}

func parseAlpineLatestYAML(r io.Reader, wantFlavor string) (file, sha256Hex, version string, err error) {
	sc := bufio.NewScanner(io.LimitReader(r, maxChecksumBytes))
	cur := map[string]string{}
	flush := func() bool {
		if strings.EqualFold(cur["flavor"], wantFlavor) && cur["file"] != "" && isHexLen(cur["sha256"], 64) {
			file, sha256Hex, version = cur["file"], strings.ToLower(cur["sha256"]), cur["version"]
			return true
		}
		return false
	}
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if line == "-" {
			if flush() {
				return file, sha256Hex, version, nil
			}
			cur = map[string]string{}
			continue
		}
		k, v, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		cur[strings.ToLower(strings.TrimSpace(k))] = strings.Trim(strings.TrimSpace(v), `"'`)
	}
	if err := sc.Err(); err != nil {
		return "", "", "", err
	}
	if flush() {
		return file, sha256Hex, version, nil
	}
	return "", "", "", fmt.Errorf("alpine latest-releases.yaml has no entry for flavor %q", wantFlavor)
}

func fileSHA512Ctx(ctx context.Context, path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha512.New()
	buf := make([]byte, 1<<20)
	for {
		if ctx != nil {
			if err := ctx.Err(); err != nil {
				return "", err
			}
		}
		n, rerr := f.Read(buf)
		if n > 0 {
			_, _ = h.Write(buf[:n])
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			return "", rerr
		}
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func candidateNames(entry, filename string) []string {
	var out []string
	add := func(s string) {
		s = strings.TrimSpace(s)
		if s == "" {
			return
		}
		for _, existing := range out {
			if existing == s {
				return
			}
		}
		out = append(out, s)
	}
	add(entry)
	add(strings.TrimPrefix(entry, "./"))
	add(filename)
	return out
}

func matchesCandidate(name string, targets []string) bool {
	trimmed := strings.TrimSpace(name)
	noDot := strings.TrimPrefix(trimmed, "./")
	for _, t := range targets {
		if trimmed == t || noDot == t {
			return true
		}
	}
	return false
}
