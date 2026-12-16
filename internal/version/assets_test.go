package version

import (
	"strings"
	"testing"
)

func TestReleaseAssetIsolation(t *testing.T) {
	const tag = "v1.0.0"
	const mac = "reims-go-v1.0.0-macos-arm64.dmg"
	const win = "reims-go-v1.0.0-windows-amd64.exe"
	const zip = "reims-go-v1.0.0-windows-amd64.zip"
	const url = officialReleases + "/download/" + tag + "/"
	rel := &ghRelease{TagName: tag, Assets: []ghAsset{
		{Name: win, URL: url + win},
		{Name: mac, URL: "https://other.example/" + mac},
		{Name: zip, URL: url + zip, Digest: "sha256:" + strings.Repeat("a", 64)},
	}}
	for _, tc := range []struct{ target, want string }{{"windows-amd64", zip}, {"darwin-arm64", ""}, {"linux-amd64", ""}, {"darwin-amd64", ""}} {
		info := UpdateInfo{PageURL: "https://other.example"}
		Source{target: tc.target, Repo: DefaultReleasesRepo}.selectAsset(&info, releaseCandidate{rel: rel, ver: tag})
		if info.AssetName != tc.want || (tc.want == "" && info.DownloadURL != "") {
			t.Fatal(info)
		}
		if strings.HasPrefix(tc.target, "darwin-") && info.PageURL != officialReleases+"/tag/"+tag {
			t.Fatal(info)
		}
	}
	rel.Assets = append(rel.Assets, ghAsset{Name: mac, URL: url + mac})
	info := UpdateInfo{}
	src := Source{target: "darwin-arm64", Repo: DefaultReleasesRepo}
	src.selectAsset(&info, releaseCandidate{rel: rel, ver: tag})
	if info.DownloadURL != url+mac {
		t.Fatal(info)
	}
	rel.TagName = "../escape"
	info = UpdateInfo{}
	src.selectAsset(&info, releaseCandidate{rel: rel, ver: tag})
	if info.DownloadURL != "" || info.PageURL != officialReleases {
		t.Fatal(info)
	}
}

func TestMixedRollingRelease(t *testing.T) {
	rel := &ghRelease{TagName: "dev", Assets: []ghAsset{{Name: "reims-go-v1.0.0-dev-aaaa-macos-arm64.zip"}, {Name: "reims-go-v1.0.0-dev-bbbb-windows-amd64.exe"}}}
	for target, want := range map[string]string{"windows-amd64": "v1.0.0-dev-bbbb", "darwin-arm64": "v1.0.0-dev-aaaa"} {
		best, ok := (Source{target: target}).classifyRelease(rel)
		if !ok || best.ver != want {
			t.Fatal(target, best)
		}
	}
}
