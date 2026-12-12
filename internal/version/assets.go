package version

import (
	"regexp"
	"runtime"
	"strings"
)

const officialReleases = DefaultWebBase + "/" + DefaultReleasesRepo + "/releases"

var safeTag = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9.-]*$`)

func (s Source) platformTarget() string {
	if s.target != "" {
		return s.target
	}
	return runtime.GOOS + "-" + runtime.GOARCH
}

// Release discovery is shared. Manual updates only expose canonical links,
// never arbitrary URLs supplied by a release feed.
func (s Source) selectAsset(info *UpdateInfo, best releaseCandidate) {
	target := s.platformTarget()
	if strings.HasPrefix(target, "darwin-") {
		info.PageURL = officialReleases
		if s.Repo != DefaultReleasesRepo || !safeTag.MatchString(best.rel.TagName) {
			return
		}
		info.PageURL += "/tag/" + best.rel.TagName
	}
	if !safeTag.MatchString(best.ver) {
		return
	}
	base := "reims-go-" + strings.ToLower(best.ver) + "-"
	for _, a := range best.rel.Assets {
		name := strings.ToLower(a.Name)
		digest := parseSHA256Digest(a.Digest)
		switch target {
		case "windows-amd64":
			if name != base+"windows-amd64.exe" && (name != base+"windows-amd64.zip" || digest == "") {
				continue
			}
			if info.DownloadURL != "" && digest == "" {
				continue
			}
		case "darwin-arm64":
			if name != base+"darwin-arm64.zip" && name != base+"macos-arm64.zip" && name != base+"darwin-arm64.dmg" && name != base+"macos-arm64.dmg" {
				continue
			}
			if a.URL != officialReleases+"/download/"+best.rel.TagName+"/"+a.Name {
				continue
			}
		default:
			return
		}
		if a.URL == "" {
			continue
		}
		info.AssetName, info.AssetSize, info.AssetSHA256, info.DownloadURL = a.Name, a.Size, digest, a.URL
		if strings.HasSuffix(name, ".zip") || target == "darwin-arm64" {
			return
		}
	}
}
