package app

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"testing"
	"time"

	"github.com/Nwflower/reims-go/internal/distro"
)

func TestSelectDistroAssets(t *testing.T) {
	cat := distro.BuiltinCatalog()

	_, _, wslAssets, key, err := selectDistroAssets(cat, DistroDownloadRequest{
		DistroID:  "ubuntu",
		BootModes: []string{"rootfs", "catalog"},
	})
	if err != nil {
		t.Fatalf("select ubuntu wsl: %v", err)
	}
	if key != distro.BootModeWSLRootFS || len(wslAssets) != 1 || wslAssets[0].Role != "rootfs" {
		t.Fatalf("unexpected ubuntu wsl assets: key=%q assets=%+v", key, wslAssets)
	}

	_, _, vmmAssets, key, err := selectDistroAssets(cat, DistroDownloadRequest{
		DistroID:  "ubuntu",
		BootModes: []string{"linux-direct", "cloud-image"},
	})
	if err != nil {
		t.Fatalf("select ubuntu vmm: %v", err)
	}
	if key != "vmm" || len(vmmAssets) != 3 {
		t.Fatalf("unexpected ubuntu vmm assets: key=%q count=%d", key, len(vmmAssets))
	}

	if _, _, _, _, err := selectDistroAssets(cat, DistroDownloadRequest{DistroID: "unknown-os"}); err == nil {
		t.Fatal("expected error for unknown distribution")
	}
}

func TestStartDistroDownloadTaskCompletesWithResultJSON(t *testing.T) {
	payload := []byte("fake-rootfs-tar-content")
	sum := sha256.Sum256(payload)
	hexSum := hex.EncodeToString(sum[:])

	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/rootfs.tar.gz":
			_, _ = w.Write(payload)
		case "/SHA256SUMS":
			_, _ = w.Write([]byte(hexSum + "  rootfs.tar.gz\n"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	a := &App{}
	dataRoot := t.TempDir()
	dist := distro.Distribution{ID: "ubuntu", Name: "Ubuntu"}
	ch := distro.ReleaseChannel{ID: "lts", Name: "Ubuntu 24.04 LTS"}
	assets := []distro.OfficialAsset{{
		ID:            "ubuntu-rootfs",
		Filename:      "rootfs.tar.gz",
		Role:          "rootfs",
		URL:           srv.URL + "/rootfs.tar.gz",
		ChecksumURL:   srv.URL + "/SHA256SUMS",
		ChecksumAlgo:  distro.ChecksumAlgoSHA256,
		ChecksumEntry: "rootfs.tar.gz",
		BootMode:      distro.BootModeWSLRootFS,
	}}
	dl := &distro.Downloader{DataRoot: dataRoot, Client: srv.Client()}

	taskID, err := a.startDistroDownloadTask(dataRoot, dist, ch, assets, distro.BootModeWSLRootFS, dl)
	if err != nil {
		t.Fatalf("startDistroDownloadTask: %v", err)
	}
	if taskID == "" {
		t.Fatal("expected non-empty task ID")
	}

	deadline := time.Now().Add(5 * time.Second)
	var final Task
	for time.Now().Before(deadline) {
		for _, task := range a.tasks.mgr.list() {
			if task.ID == taskID {
				final = task
			}
		}
		if final.Status != "" && final.Status != TaskRunning {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if final.Status != TaskDone {
		t.Fatalf("task status = %q (err=%q), want done", final.Status, final.Error)
	}
	var parsed DistroDownloadResult
	if err := json.Unmarshal([]byte(final.Result), &parsed); err != nil {
		t.Fatalf("unmarshal task result %q: %v", final.Result, err)
	}
	if parsed.DistroID != "ubuntu" || parsed.RootFSPath == "" {
		t.Fatalf("unexpected result: %+v", parsed)
	}
	if _, err := os.Stat(parsed.RootFSPath); err != nil {
		t.Fatalf("downloaded file missing at %q: %v", parsed.RootFSPath, err)
	}
}
