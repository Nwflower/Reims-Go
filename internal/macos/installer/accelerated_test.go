package installer

import (
	"os"
	"testing"
)

func TestResolveOfflineReleaseAndFilename(t *testing.T) {
	releases := []Release{
		{Product: "142-54128", Title: "macOS Tahoe", Version: "26.7.3", Build: "25G342", Size: 18388869343, URL: "https://swcdn.apple.com/a"},
		{Product: "142-54123", Title: "macOS Sequoia", Version: "15.8.3", Build: "24H241", Size: 15667278673, URL: "https://swcdn.apple.com/b"},
	}

	cases := []struct {
		query string
		want  string
	}{
		{"latest", "26.7.3"},
		{"26.7.3", "26.7.3"},
		{"26", "26.7.3"},
		{"tahoe", "26.7.3"},
		{"24H241", "15.8.3"},
		{"142-54123", "15.8.3"},
		{"sequoia", "15.8.3"},
	}
	for _, tc := range cases {
		r, ok := resolveOfflineRelease(releases, tc.query)
		if !ok || r.Version != tc.want {
			t.Fatalf("resolveOfflineRelease(%q) = (%v, %v), want version %q", tc.query, r.Version, ok, tc.want)
		}
	}

	gotName := offlineImageFilename(releases[0])
	wantName := "macOS-Tahoe-26.7.3-25G342-offline-installer.img"
	if gotName != wantName {
		t.Fatalf("offlineImageFilename = %q, want %q", gotName, wantName)
	}
}

func TestVerifyRecoveryPartitionRealImage(t *testing.T) {
	p := os.Getenv("REIMS_GO_TEST_OFFLINE_IMG")
	if p == "" {
		t.Skip("set REIMS_GO_TEST_OFFLINE_IMG to verify a real offline installer image")
	}
	if !verifyRecoveryPartition(t.Context(), p) {
		t.Fatalf("verifyRecoveryPartition(%s) = false, want true", p)
	}
}
