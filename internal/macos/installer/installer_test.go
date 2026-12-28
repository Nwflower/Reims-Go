package installer

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/downloader"
	"github.com/Nwflower/reims-go/internal/macos/diskfs"
)

type fixtureTransport func(*http.Request) (*http.Response, error)

func (f fixtureTransport) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

type fixtureProvider map[string][]byte

func (f fixtureProvider) ID() string { return "fixture" }
func (f fixtureProvider) Download(ctx context.Context, req downloader.Request, progress func(downloader.Progress)) error {
	data, ok := f[req.URL]
	if !ok {
		return fmt.Errorf("unexpected URL %s", req.URL)
	}
	out, err := os.OpenFile(req.DestPath, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return err
	}
	defer out.Close()
	_, err = out.WriteAt(data, req.DestOffset)
	progress(downloader.Progress{Done: int64(len(data)), Total: req.ExpectedSize})
	return err
}

func fixtureClient(t *testing.T) *Client {
	t.Helper()
	t.Setenv("REIMS_CTL_CONFIG_DIR", "")
	t.Setenv("REIMS_CTL_DATA_DIR", "")
	c := NewClient(&config.Config{DataRoot: t.TempDir()})
	c.LockPoll = 10 * time.Millisecond
	return c
}

func TestNativeInstallerRoundTrip(t *testing.T) {
	c := fixtureClient(t)
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	old := appleRecoveryKey
	appleRecoveryKey = key.PublicKey
	t.Cleanup(func() { appleRecoveryKey = old })
	dmg := bytes.Repeat([]byte("test"), 300001)
	pkg := bytes.Repeat([]byte("payload"), 10000)
	chunks := buildCNKLBytes(dmg, 65536)
	chunks[10] = 1
	hash := sha256.Sum256(chunks)
	sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, hash[:])
	if err != nil {
		t.Fatal(err)
	}
	slices.Reverse(sig)
	chunks = append(chunks, sig...)
	const cdn = "https://swcdn.apple.com"
	const recovery = "https://oscdn.apple.com"
	catalog := fmt.Sprintf(`<plist><dict><key>Products</key><dict><key>123</key><dict>
 <key>PostDate</key><date>2026-10-10T12:00:00Z</date>
 <key>Distributions</key><dict><key>English</key><string>https://swcdn.apple.com/en.dist</string></dict>
 <key>Packages</key><array><dict><key>URL</key><string>http://swcdn.apple.com/InstallAssistant.pkg</string>
 <key>Size</key><integer>%d</integer><key>IntegrityDataURL</key><string>https://swcdn.apple.com/integrity</string>
 </dict></array></dict></dict></dict></plist>`, len(pkg))
	responses := map[string][]byte{
		catalogURL:              []byte(catalog),
		cdn + "/en.dist":        []byte(`<installer-gui-script><auxinfo><dict><key>VERSION</key><string>26.1</string><key>BUILD</key><string>25B1</string></dict></auxinfo></installer-gui-script>`),
		cdn + "/integrity":      buildCNKLBytes(pkg, 32768),
		osRecoveryBaseURL + "/": nil,
		osRecoveryBaseURL + "/InstallationPayload/RecoveryImage": []byte("AU: " + recovery + "/image\nCU: " + recovery + "/chunks\n"),
		recovery + "/chunks": chunks,
	}
	c.httpClient = &http.Client{Transport: fixtureTransport(func(r *http.Request) (*http.Response, error) {
		data, ok := responses[r.URL.String()]
		if !ok {
			return nil, fmt.Errorf("unexpected URL %s", r.URL)
		}
		return &http.Response{StatusCode: 200, Header: http.Header{"Set-Cookie": {"session=test"}}, Body: io.NopCloser(bytes.NewReader(data))}, nil
	})}
	provider := fixtureProvider{cdn + "/InstallAssistant.pkg": pkg, recovery + "/image": dmg}
	c.Downloader = func() downloader.Provider { return provider }
	var progress int
	res, err := c.DownloadOffline(t.Context(), "tahoe", func(u Update) {
		if u.Percent == 100 {
			progress++
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	if progress != 2 || res.Version != "26.1" || res.Build != "25B1" || !verifyRecoveryPartition(t.Context(), res.Image) {
		t.Fatal(res, progress)
	}
	f, err := os.Open(res.Image)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	reader := diskfs.NewFileReader(f)
	parts, err := diskfs.ReadGPTPartitions(reader)
	if err != nil || len(parts) < 2 {
		t.Fatal(len(parts), err)
	}
	fs, err := diskfs.OpenFAT32(reader, parts[1].ByteOffset())
	if err != nil {
		t.Fatal(err)
	}
	boot, err := fs.FindInDir(fs.RootCluster, "com.apple.recovery.boot")
	if err != nil || boot == nil {
		t.Fatal(boot, err)
	}
	for _, file := range []string{"BaseSystem.dmg", "BaseSystem.chunklist"} {
		if ent, err := fs.FindInDir(boot.FirstCluster, file); err != nil || ent == nil {
			t.Fatal(file, err)
		}
	}
	if path, err := c.Prepare(t.Context(), "latest", true, io.Discard); err != nil || path != res.Image {
		t.Fatal(path, err)
	}
	if err := f.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(res.Image, res.Image+".part"); err != nil {
		t.Fatal(err)
	}
	provider[cdn+"/InstallAssistant.pkg"] = bytes.Repeat([]byte("x"), len(pkg))
	if _, err := c.DownloadOffline(t.Context(), "latest", nil); err == nil {
		t.Fatal("published corrupted package")
	}
	if _, err := os.Stat(res.Image); !os.IsNotExist(err) {
		t.Fatal("published partial image", err)
	}
	provider[cdn+"/InstallAssistant.pkg"] = pkg
	if _, err := c.DownloadOffline(t.Context(), "latest", nil); err != nil {
		t.Fatal(err)
	}
	provider[recovery+"/image"] = bytes.Repeat([]byte{1}, len(dmg))
	if _, err := c.DownloadOnline(t.Context(), "26", nil); err == nil {
		t.Fatal("published damaged recovery")
	}
	provider[recovery+"/image"] = dmg
	if _, err := c.DownloadOnline(t.Context(), "26", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := c.DownloadOffline(t.Context(), "list", nil); err == nil {
		t.Fatal("accepted list")
	}
}

func TestCachedJSONKeys(t *testing.T) {
	item := Cached{
		Name: "test.img", Path: "/images/test.img", Bytes: 18388869343,
		Kind: "offline", Partial: false, Title: "macOS Tahoe", Version: "26.1", Build: "25B1",
	}
	raw, err := json.Marshal(item)
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{
		"name": item.Name, "path": item.Path, "bytes": float64(item.Bytes),
		"kind": item.Kind, "partial": item.Partial, "title": item.Title,
		"version": item.Version, "build": item.Build,
	}
	if !maps.Equal(got, want) {
		t.Fatalf("cached installer JSON = %s, want keys and values %v", raw, want)
	}
}

func TestNativeDownloadCancelAndDeleteGuard(t *testing.T) {
	c := fixtureClient(t)
	if err := os.MkdirAll(c.InstallersDir, 0755); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(c.InstallersDir, "test.img")
	if err := os.WriteFile(path, []byte("a"), 0600); err != nil {
		t.Fatal(err)
	}
	held, err := c.lock(t.Context(), func(Update) {})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	_, err = c.DownloadOffline(ctx, "latest", func(u Update) {
		if u.Message == waitingNote {
			cancel()
		}
	})
	if !errors.Is(err, context.Canceled) || !c.Busy() {
		t.Fatal(err)
	}
	if err := c.DeleteCached(t.Context(), "test.img", nil); err == nil {
		t.Fatal("deleted busy file")
	}
	held()
	if c.Busy() {
		t.Fatal("lock leaked")
	}
	for _, name := range []string{".lock", "../test.img", "test.img:stream", "test.img."} {
		if err := c.DeleteCached(t.Context(), name, nil); err == nil {
			t.Fatal(name)
		}
	}
	if err := os.MkdirAll(c.registryDir, 0755); err != nil {
		t.Fatal(err)
	}
	vm := t.TempDir()
	if err := os.WriteFile(filepath.Join(c.registryDir, "vms.toml"), fmt.Appendf(nil, "[[vm]]\nname='test'\ndir=%q\n", vm), 0600); err != nil {
		t.Fatal(err)
	}
	meta := filepath.Join(vm, "vm.toml")
	relative, err := filepath.Rel(vm, path)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ field, body string }{
		{"disk", fmt.Sprintf("disk=%q", path)},
		{"installer", fmt.Sprintf("[q35]\ninstaller=%q", relative)},
		{"opencore", fmt.Sprintf("[q35]\nopencore=%q", path)},
		{"firmware_code", fmt.Sprintf("[q35]\nfirmware_code=%q", path)},
		{"firmware_vars", fmt.Sprintf("[q35]\nfirmware_vars=%q", path)},
		{"aux", fmt.Sprintf("[vmapple]\naux=%q", path)},
		{"extra_args", fmt.Sprintf("extra_args=['-drive',%q]", "file="+filepath.ToSlash(path)+",format=raw")},
	} {
		t.Run(tc.field, func(t *testing.T) {
			if err := os.WriteFile(meta, []byte(tc.body), 0600); err != nil {
				t.Fatal(err)
			}
			if err := c.DeleteCached(t.Context(), "test.img", nil); err == nil || !strings.Contains(err.Error(), "in use by test") {
				t.Fatalf("expected in-use rejection, got %v", err)
			}
			if got, err := os.ReadFile(path); err != nil || string(got) != "a" {
				t.Fatalf("referenced image changed: %q, %v", got, err)
			}
		})
	}
	for _, body := range []string{"[", ""} {
		if err := os.WriteFile(meta, []byte(body), 0600); err != nil {
			t.Fatal(err)
		}
		if err := c.DeleteCached(t.Context(), "test.img", nil); (err == nil) != (body == "") {
			t.Fatalf("%q %v", body, err)
		}
	}
}

func TestDescribeNamesLikeReimsCtl(t *testing.T) {
	cases := map[string]Cached{
		"macOS-Tahoe-26.6.2-25G83-offline-installer.img":      {Kind: "offline", Title: "macOS Tahoe", Version: "26.6.2", Build: "25G83"},
		"macOS-Big-Sur-11.7.10-20G1427-offline-installer.img": {Kind: "offline", Title: "macOS Big Sur", Version: "11.7.10", Build: "20G1427"},
		"macOS-Tahoe-online-installer.dmg":                    {Kind: "online", Title: "macOS Tahoe"},
		"UniversalMac_27.2.1_26B131_Restore.ipsw.part":        {Kind: "ipsw", Title: "macOS", Version: "27.2.1", Build: "26B131", Partial: true},
		"notes.txt": {Kind: "other"},
	}
	for name, want := range cases {
		got := Describe(name)
		want.Name = name
		if got != want {
			t.Errorf("Describe(%q) = %+v, want %+v", name, got, want)
		}
	}
}

func TestListCachedSkipsHiddenFiles(t *testing.T) {
	c := fixtureClient(t)
	os.MkdirAll(c.InstallersDir, 0o755)
	os.WriteFile(filepath.Join(c.InstallersDir, ".lock"), nil, 0o644)
	os.WriteFile(filepath.Join(c.InstallersDir, "macOS-Tahoe-online-installer.dmg"), []byte("abc"), 0o644)
	os.Mkdir(filepath.Join(c.InstallersDir, "sub"), 0o755)
	list, err := c.ListCached()
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 1 || list[0].Bytes != 3 || list[0].Kind != "online" {
		t.Fatalf("list = %+v", list)
	}
	empty := &Client{InstallersDir: filepath.Join(t.TempDir(), "none")}
	if l, err := empty.ListCached(); err != nil || l != nil {
		t.Fatalf("missing dir: %v %v", l, err)
	}
}

// TestLockExcludesReimsCtl checks the lock against the real reims-ctl: while we
// hold installers/.lock, `reims-ctl downloads delete` must refuse a file as
// "being downloaded" (downloads.rs:139-159). Runs only with REIMS_GO_TEST_CTL
// set to a reims-ctl binary.
func TestLockExcludesReimsCtl(t *testing.T) {
	ctl := os.Getenv("REIMS_GO_TEST_CTL")
	if ctl == "" {
		t.Skip("set REIMS_GO_TEST_CTL to a reims-ctl binary")
	}
	root := t.TempDir()
	dataDir := filepath.Join(root, "data", "reims-ctl")
	inst := filepath.Join(dataDir, "installers")
	os.MkdirAll(inst, 0o755)
	name := "macOS-Tahoe-online-installer.dmg"
	os.WriteFile(filepath.Join(inst, name), []byte("x"), 0o644)
	env := append(os.Environ(),
		"REIMS_CTL_DATA_DIR="+dataDir,
		"REIMS_CTL_CONFIG_DIR="+filepath.Join(root, "config"),
		"XDG_CACHE_HOME="+filepath.Join(root, "cache"),
	)
	c := &Client{InstallersDir: inst}
	remove := func() error {
		cmd := exec.CommandContext(t.Context(), ctl, "downloads", "delete", name, "--yes")
		cmd.Env = env
		out, err := cmd.CombinedOutput()
		if err != nil {
			return fmt.Errorf("%w: %s", err, out)
		}
		return nil
	}
	release, err := c.lock(context.Background(), func(Update) {})
	if err != nil {
		t.Fatal(err)
	}
	err = remove()
	if err == nil || !strings.Contains(err.Error(), "being downloaded") {
		release()
		t.Fatalf("reims-ctl ignored our lock: %v", err)
	}
	release()
	if err := remove(); err != nil {
		t.Fatalf("delete after unlock: %v", err)
	}
	if _, err := os.Stat(filepath.Join(inst, name)); !os.IsNotExist(err) {
		t.Fatal("file still there")
	}
}
