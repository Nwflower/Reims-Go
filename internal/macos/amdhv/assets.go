// Package amdhv 获取上游最新发布的 AMDHV 及最新 AMD Vanilla 补丁。
package amdhv

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/Nwflower/reims-go/internal/netproxy"
)

const (
	Repository         = "nofendian17/amdhv"
	OriginalRepository = "OverlordDev/ryzen-hypervisor.framework"
	PatchRepository    = "AMD-OSX/AMD_Vanilla"
)

var assetMu sync.Mutex
var revisionPattern = regexp.MustCompile(`^[0-9a-f]{40}$`)
var digestPattern = regexp.MustCompile(`^[0-9a-f]{64}$`)

// Provenance 记录实际下载版本，不限制下一次查询的版本。
type Provenance struct {
	Repository         string `json:"repository"`
	OriginalRepository string `json:"original_repository"`
	Tag                string `json:"tag"`
	Commit             string `json:"commit"`
	ArchiveSHA256      string `json:"archive_sha256"`
	PatchRepository    string `json:"patch_repository"`
	PatchCommit        string `json:"patch_commit"`
	PatchSHA256        string `json:"patch_sha256"`
	LicenseSHA256      string `json:"license_sha256"`
}

type Assets struct {
	Provenance Provenance
	Files      map[string][]byte
	Patches    []byte
}

type Source struct {
	APIBase string
	RawBase string
	Client  *http.Client
}

func DefaultSource() Source {
	return Source{APIBase: "https://api.github.com", RawBase: "https://raw.githubusercontent.com", Client: netproxy.NewClient()}
}

func sum(data []byte) string {
	h := sha256.Sum256(data)
	return hex.EncodeToString(h[:])
}

func (s Source) get(ctx context.Context, endpoint string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", "reims-go")
	if req.URL.Host == "api.github.com" {
		token := strings.TrimSpace(os.Getenv("GH_TOKEN"))
		if token == "" {
			token = strings.TrimSpace(os.Getenv("GITHUB_TOKEN"))
		}
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
	}
	resp, err := s.Client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("AMDHV source HTTP %d: %s", resp.StatusCode, endpoint)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, (16<<20)+1))
	if len(data) > 16<<20 {
		return nil, fmt.Errorf("AMDHV source exceeds size limit")
	}
	return data, err
}

// Latest 在用户启用功能时查询最新正式发布；缓存只复用已经校验的下载内容。
// 查询失败时返回缓存的校验结果和告警，由调用方明确记录离线回退。
func (s Source) Latest(ctx context.Context, cache string) (Assets, string, error) {
	assetMu.Lock()
	defer assetMu.Unlock()
	if s.Client == nil {
		s.Client = netproxy.NewClient()
	}
	if err := os.MkdirAll(cache, 0o755); err != nil {
		return Assets{}, "", err
	}
	ctx, cancel := context.WithTimeout(ctx, 90*time.Second)
	defer cancel()
	a, err := s.latest(ctx, cache)
	if err == nil {
		return a, "", nil
	}
	if ctx.Err() != nil && ctx.Err() == context.Canceled {
		return Assets{}, "", err
	}
	cached, cacheErr := readCache(cache)
	if cacheErr != nil {
		return Assets{}, "", fmt.Errorf("get latest AMDHV: %w; cached assets: %v", err, cacheErr)
	}
	return cached, fmt.Sprintf("AMDHV: latest lookup failed (%v); using verified cached %s, AMD Vanilla %s", err, cached.Provenance.Tag, cached.Provenance.PatchCommit), nil
}

func (s Source) latest(ctx context.Context, cache string) (Assets, error) {
	data, err := s.get(ctx, s.APIBase+"/repos/"+Repository+"/releases/latest")
	if err != nil {
		return Assets{}, err
	}
	var release struct {
		Tag        string `json:"tag_name"`
		Draft      bool   `json:"draft"`
		Prerelease bool   `json:"prerelease"`
		Assets     []struct {
			Name   string `json:"name"`
			URL    string `json:"browser_download_url"`
			Digest string `json:"digest"`
			Size   int64  `json:"size"`
		} `json:"assets"`
	}
	if err := json.Unmarshal(data, &release); err != nil {
		return Assets{}, err
	}
	if release.Tag == "" || release.Draft || release.Prerelease {
		return Assets{}, fmt.Errorf("AMDHV has no current stable release")
	}
	data, err = s.get(ctx, s.APIBase+"/repos/"+Repository+"/commits/"+url.PathEscape(release.Tag))
	if err != nil {
		return Assets{}, err
	}
	var commit struct {
		SHA string `json:"sha"`
	}
	if err := json.Unmarshal(data, &commit); err != nil || !revisionPattern.MatchString(commit.SHA) {
		return Assets{}, fmt.Errorf("AMDHV release has no source commit")
	}
	p := Provenance{Repository: Repository, OriginalRepository: OriginalRepository, Tag: release.Tag, Commit: commit.SHA, PatchRepository: PatchRepository}
	found := false
	for _, asset := range release.Assets {
		if !strings.HasPrefix(asset.Name, "AMDHV-") || !strings.HasSuffix(asset.Name, "-macos-x86_64.zip") {
			continue
		}
		p.ArchiveSHA256 = strings.TrimPrefix(asset.Digest, "sha256:")
		if !digestPattern.MatchString(p.ArchiveSHA256) || asset.Size <= 0 || asset.Size > 16<<20 {
			return Assets{}, fmt.Errorf("AMDHV release asset has no valid SHA-256 or size")
		}
		if s.APIBase == "https://api.github.com" && !strings.HasPrefix(asset.URL, "https://github.com/"+Repository+"/releases/download/") {
			return Assets{}, fmt.Errorf("unexpected AMDHV asset origin")
		}
		archivePath := filepath.Join(cache, p.ArchiveSHA256+".zip")
		cached, cacheErr := os.ReadFile(archivePath)
		if cacheErr != nil || sum(cached) != p.ArchiveSHA256 {
			payload, err := s.get(ctx, asset.URL)
			if err != nil {
				return Assets{}, err
			}
			if int64(len(payload)) != asset.Size || sum(payload) != p.ArchiveSHA256 {
				return Assets{}, fmt.Errorf("AMDHV release checksum or size mismatch")
			}
			if err := os.WriteFile(archivePath, payload, 0o644); err != nil {
				return Assets{}, err
			}
		}
		found = true
		break
	}
	if !found {
		return Assets{}, fmt.Errorf("latest AMDHV release lacks a macOS x86_64 kext archive")
	}
	data, err = s.get(ctx, s.APIBase+"/repos/"+PatchRepository+"/commits?per_page=1")
	if err != nil {
		return Assets{}, err
	}
	var commits []struct {
		SHA string `json:"sha"`
	}
	if err := json.Unmarshal(data, &commits); err != nil || len(commits) == 0 || !revisionPattern.MatchString(commits[0].SHA) {
		return Assets{}, fmt.Errorf("AMD Vanilla has no latest source commit")
	}
	p.PatchCommit = commits[0].SHA
	patches, err := s.get(ctx, s.RawBase+"/"+PatchRepository+"/"+p.PatchCommit+"/patches.plist")
	if err != nil {
		return Assets{}, err
	}
	p.PatchSHA256 = sum(patches)
	license, err := s.get(ctx, s.RawBase+"/"+Repository+"/"+p.Commit+"/LICENSE")
	if err != nil {
		return Assets{}, err
	}
	p.LicenseSHA256 = sum(license)
	for digest, payload := range map[string][]byte{p.PatchSHA256: patches, p.LicenseSHA256: license} {
		if err := os.WriteFile(filepath.Join(cache, digest), payload, 0o644); err != nil {
			return Assets{}, err
		}
	}
	a, err := assetsFrom(cache, p)
	if err != nil {
		return Assets{}, err
	}
	meta, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		return Assets{}, err
	}
	if err := os.WriteFile(filepath.Join(cache, "latest.json"), meta, 0o644); err != nil {
		return Assets{}, err
	}
	return a, nil
}

func readCache(cache string) (Assets, error) {
	data, err := os.ReadFile(filepath.Join(cache, "latest.json"))
	if err != nil {
		return Assets{}, err
	}
	var p Provenance
	if err := json.Unmarshal(data, &p); err != nil {
		return Assets{}, err
	}
	return assetsFrom(cache, p)
}

// Load 仅校验并读取已选版本，不联网；虚拟机日常启动使用此入口。
func Load(cache string, p Provenance) (Assets, error) {
	return assetsFrom(cache, p)
}

// FileSHA256 校验实际 EFI 镜像，变动后必须重新应用引导设置。
func FileSHA256(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

func assetsFrom(cache string, p Provenance) (Assets, error) {
	read := func(digest, suffix string) ([]byte, error) {
		if !digestPattern.MatchString(digest) {
			return nil, fmt.Errorf("invalid AMDHV cache digest")
		}
		data, err := os.ReadFile(filepath.Join(cache, digest+suffix))
		if err != nil {
			return nil, err
		}
		if sum(data) != digest {
			return nil, fmt.Errorf("AMDHV cache checksum mismatch")
		}
		return data, nil
	}
	archive, err := read(p.ArchiveSHA256, ".zip")
	if err != nil {
		return Assets{}, err
	}
	patches, err := read(p.PatchSHA256, "")
	if err != nil {
		return Assets{}, err
	}
	license, err := read(p.LicenseSHA256, "")
	if err != nil {
		return Assets{}, err
	}
	z, err := zip.NewReader(bytes.NewReader(archive), int64(len(archive)))
	if err != nil {
		return Assets{}, err
	}
	files := map[string][]byte{}
	total := 0
	for _, entry := range z.File {
		if entry.FileInfo().IsDir() {
			continue
		}
		if !strings.HasPrefix(entry.Name, "AMDHV.kext/") || strings.Contains(entry.Name, "..") || strings.Contains(entry.Name, "\\") || entry.Mode()&os.ModeSymlink != 0 || entry.UncompressedSize64 > 16<<20 {
			return Assets{}, fmt.Errorf("invalid AMDHV archive entry %q", entry.Name)
		}
		r, err := entry.Open()
		if err != nil {
			return Assets{}, err
		}
		data, readErr := io.ReadAll(io.LimitReader(r, (16<<20)+1))
		closeErr := r.Close()
		if readErr != nil || closeErr != nil {
			return Assets{}, fmt.Errorf("read AMDHV archive: %v %v", readErr, closeErr)
		}
		total += len(data)
		if total > 16<<20 {
			return Assets{}, fmt.Errorf("AMDHV archive exceeds expanded size limit")
		}
		files["EFI/OC/Kexts/"+entry.Name] = data
	}
	for _, name := range []string{"Contents/MacOS/AMDHV", "Contents/Info.plist"} {
		if len(files["EFI/OC/Kexts/AMDHV.kext/"+name]) == 0 {
			return Assets{}, fmt.Errorf("AMDHV archive missing %s", name)
		}
	}
	files["EFI/OC/AMDHV-LICENSE.txt"] = license
	return Assets{Provenance: p, Patches: patches, Files: files}, nil
}
