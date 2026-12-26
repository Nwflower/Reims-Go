package plugin_test

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Nwflower/reims-go/internal/fetch"
	"github.com/Nwflower/reims-go/internal/plugin"
	"github.com/Nwflower/reims-go/internal/plugin/market"
)

// marketFixture serves one plugin package and an index that lists it with the
// given trust level and permissions.
func marketFixture(t *testing.T, id string, trust plugin.TrustLevel, perms []string) (*httptest.Server, func() market.MarketIndex) {
	t.Helper()
	manifest, _ := json.Marshal(plugin.Manifest{
		Schema:      1,
		ID:          id,
		Version:     "1.0.0",
		Name:        plugin.LocalizedText{EnUS: id},
		Publisher:   "Reims-Go",
		License:     "MIT",
		Engines:     plugin.Engines{PluginAPI: "^1.0.0"},
		Permissions: perms,
		Contributes: plugin.Contributes{Themes: []plugin.ThemeContribution{{
			ID: id, Name: plugin.LocalizedText{EnUS: "T"}, Stylesheet: "theme.css",
		}}},
	})
	zipPath := makePluginZip(t, map[string][]byte{
		"plugin.json": manifest,
		"theme.css":   []byte(`.rg-p-sidebar { background: var(--surface-sidebar); }`),
	}, nil, false)
	zipBytes, _ := os.ReadFile(zipPath)
	sum, _ := fetch.FileSHA256(zipPath)

	var srv *httptest.Server
	index := func() market.MarketIndex {
		return market.MarketIndex{Schema: 1, Plugins: []market.MarketEntry{{
			ID: id, Version: "1.0.0", Channel: "stable", Trust: trust, Kind: "theme",
			Name: plugin.LocalizedText{EnUS: id}, Permissions: perms,
			DownloadURL: srv.URL + "/pkg.zip", SHA256: sum, SizeBytes: int64(len(zipBytes)),
		}}}
	}
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/pkg.zip":
			_, _ = w.Write(zipBytes)
		case "/index.json":
			_ = json.NewEncoder(w).Encode(index())
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, index
}

func newTrustTestManager(t *testing.T) *plugin.Manager {
	t.Helper()
	mgr, err := plugin.NewManager(plugin.ManagerOptions{DataRoot: t.TempDir(), HostVersion: "0.2.10"})
	if err != nil {
		t.Fatal(err)
	}
	if err := mgr.LoadExternal(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(mgr.Close)
	return mgr
}

func TestFirstPartyIndexVouchesForInstalls(t *testing.T) {
	const id = "official.theme.calm"
	srv, _ := marketFixture(t, id, plugin.TrustOfficial, nil)

	install := func(firstParty bool) plugin.TrustLevel {
		mgr := newTrustTestManager(t)
		mc := market.NewMarketClient(market.MarketClientOptions{
			Layout: mgr.Layout(), HostVersion: "0.2.10",
			URLs: []string{srv.URL + "/index.json"}, CacheTTL: time.Minute,
			AllowInsecureLocalhost: true, FirstParty: firstParty,
		})
		browse := mc.Browse(context.Background(), nil, market.MarketBrowseOptions{})
		if len(browse.Items) != 1 {
			t.Fatalf("browse items = %d", len(browse.Items))
		}
		info, err := mc.InstallFromMarket(context.Background(), mgr, id, market.MarketInstallOptions{})
		if err != nil {
			t.Fatalf("install: %v", err)
		}
		// The card must promise what the install delivers.
		if shown := browse.Items[0].Entry.Trust; shown != info.Trust {
			t.Fatalf("market shows %q but install got %q", shown, info.Trust)
		}
		return info.Trust
	}

	if got := install(true); got != plugin.TrustOfficial {
		t.Fatalf("first-party index install trust = %q, want official", got)
	}
	if got := install(false); got != plugin.TrustCommunity {
		t.Fatalf("third-party index install trust = %q, want community", got)
	}
}

func TestStaleIndexDoesNotVouch(t *testing.T) {
	const id = "official.theme.stale"
	srv, _ := marketFixture(t, id, plugin.TrustOfficial, nil)
	mgr := newTrustTestManager(t)
	opts := market.MarketClientOptions{
		Layout: mgr.Layout(), HostVersion: "0.2.10",
		URLs: []string{srv.URL + "/index.json"}, CacheTTL: time.Minute,
		AllowInsecureLocalhost: true, FirstParty: true,
	}
	// Seed the disk cache, then test cold disk-cache Peek and post-failure
	// stale consistency: neither cold disk cache nor a failed refresh may ever
	// claim official trust or silently rebound to fresh within the cache TTL.
	market.NewMarketClient(opts).Browse(context.Background(), nil, market.MarketBrowseOptions{})
	opts.URLs = []string{srv.URL + "/missing-index.json"}
	staleClient := market.NewMarketClient(opts)

	// Cold disk cache Peek (before network fetch in this session) must not vouch.
	if coldPeek := staleClient.Peek(nil, market.MarketBrowseOptions{}); len(coldPeek.Items) != 1 || coldPeek.Items[0].Entry.Trust != plugin.TrustCommunity {
		t.Fatalf("cold disk-cache Peek must show community trust, got items=%+v", coldPeek.Items)
	}

	browse := staleClient.Browse(context.Background(), nil, market.MarketBrowseOptions{})
	if !browse.Stale || browse.FetchError == "" || len(browse.Items) != 1 || browse.Items[0].Entry.Trust != plugin.TrustCommunity {
		t.Fatalf("stale browse must show community trust, got stale=%v err=%q items=%+v", browse.Stale, browse.FetchError, browse.Items)
	}
	// Follow-up non-forced Browse within TTL (e.g. search/category filter) must stay stale + community.
	followUp := staleClient.Browse(context.Background(), nil, market.MarketBrowseOptions{Query: id})
	if !followUp.Stale || followUp.FetchError == "" || len(followUp.Items) != 1 || followUp.Items[0].Entry.Trust != plugin.TrustCommunity {
		t.Fatalf("follow-up Browse after failure must stay stale/community, got stale=%v err=%q items=%+v", followUp.Stale, followUp.FetchError, followUp.Items)
	}
	if peek := staleClient.Peek(nil, market.MarketBrowseOptions{}); !peek.Stale || len(peek.Items) != 1 || peek.Items[0].Entry.Trust != plugin.TrustCommunity {
		t.Fatalf("peek after stale browse must keep community trust, got stale=%v items=%+v", peek.Stale, peek.Items)
	}
	info, err := staleClient.InstallFromMarket(context.Background(), mgr, id, market.MarketInstallOptions{})
	if err != nil {
		t.Fatalf("install: %v", err)
	}
	if info.Trust != plugin.TrustCommunity {
		t.Fatalf("install from stale cache trust = %q, want community", info.Trust)
	}

	// Online success followed by a failed force-refresh must also stay stale/community on subsequent Browse.
	var failRemote bool
	var switchSrv *httptest.Server
	_, indexFn := marketFixture(t, id, plugin.TrustOfficial, nil)
	switchSrv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if failRemote {
			http.Error(w, "down", http.StatusServiceUnavailable)
			return
		}
		_ = json.NewEncoder(w).Encode(indexFn())
	}))
	t.Cleanup(switchSrv.Close)
	liveClient := market.NewMarketClient(market.MarketClientOptions{
		Layout: mgr.Layout(), HostVersion: "0.2.10",
		URLs: []string{switchSrv.URL + "/index.json"}, CacheTTL: time.Minute,
		AllowInsecureLocalhost: true, FirstParty: true,
	})
	if okRes := liveClient.Browse(context.Background(), nil, market.MarketBrowseOptions{}); okRes.Stale || okRes.Items[0].Entry.Trust != plugin.TrustOfficial {
		t.Fatalf("initial live browse want official/fresh, got stale=%v trust=%q", okRes.Stale, okRes.Items[0].Entry.Trust)
	}
	failRemote = true
	if failRes := liveClient.Browse(context.Background(), nil, market.MarketBrowseOptions{ForceRefresh: true}); !failRes.Stale || failRes.Items[0].Entry.Trust != plugin.TrustCommunity {
		t.Fatalf("failed force-refresh want stale/community, got stale=%v trust=%q", failRes.Stale, failRes.Items[0].Entry.Trust)
	}
	if afterFail := liveClient.Browse(context.Background(), nil, market.MarketBrowseOptions{}); !afterFail.Stale || afterFail.Items[0].Entry.Trust != plugin.TrustCommunity {
		t.Fatalf("non-forced Browse after failed refresh rebounded: stale=%v trust=%q", afterFail.Stale, afterFail.Items[0].Entry.Trust)
	}
	// Once remote recovers, the next non-forced Browse must retry and restore official trust immediately.
	failRemote = false
	if recovered := liveClient.Browse(context.Background(), nil, market.MarketBrowseOptions{}); recovered.Stale || recovered.Source != "remote" || recovered.Items[0].Entry.Trust != plugin.TrustOfficial {
		t.Fatalf("non-forced Browse after recovery stayed stale: source=%q stale=%v trust=%q", recovered.Source, recovered.Stale, recovered.Items[0].Entry.Trust)
	}
}

func TestIndexTrustAloneRequiresHighRiskApproval(t *testing.T) {
	const id = "official.theme.clip"
	srv, _ := marketFixture(t, id, plugin.TrustOfficial, []string{"host:clipboard"})
	mgr := newTrustTestManager(t)
	mc := market.NewMarketClient(market.MarketClientOptions{
		Layout: mgr.Layout(), HostVersion: "0.2.10",
		URLs: []string{srv.URL + "/index.json"}, CacheTTL: time.Minute,
		AllowInsecureLocalhost: true, FirstParty: true,
	})
	info, err := mc.InstallFromMarket(context.Background(), mgr, id, market.MarketInstallOptions{})
	if err != nil {
		t.Fatalf("install: %v", err)
	}
	if info.Trust != plugin.TrustOfficial || !info.NeedsApproval || info.Enabled || len(info.ApprovedPermissions) != 0 ||
		mgr.Enable(t.Context(), id, false) == nil {
		t.Fatalf("index trust approved clipboard access: %+v", info)
	}
	if err := mgr.Enable(t.Context(), id, true); err != nil {
		t.Fatal(err)
	}
	updated, err := mc.InstallFromMarket(t.Context(), mgr, id, market.MarketInstallOptions{})
	if err != nil || !updated.Enabled || updated.NeedsApproval || !slices.Equal(updated.ApprovedPermissions, []string{"host:clipboard"}) {
		t.Fatalf("lost explicit approval on same-index reinstall: %+v, %v", updated, err)
	}
	if err := mgr.Disable(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	if err := mgr.Enable(context.Background(), id, false); err != nil {
		t.Fatalf("re-enable official market plugin: %v", err)
	}
}

func TestOfficialMarketSidecarPinSurvivesRestart(t *testing.T) {
	const id = "official.test.sidecar"
	ctx := context.Background()
	root := t.TempDir()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	keys := []plugin.SigningKey{{Trust: plugin.TrustOfficial, PublicKey: pub}}
	open := func() *plugin.Manager {
		mgr, err := plugin.NewManager(plugin.ManagerOptions{DataRoot: root, Keyring: keys})
		if err != nil {
			t.Fatal(err)
		}
		if err := mgr.LoadExternal(); err != nil {
			t.Fatal(err)
		}
		mgr.MarkBootComplete()
		return mgr
	}
	manifest, err := json.Marshal(plugin.Manifest{
		Schema: 1, ID: id, Version: "1.0.0", Publisher: "Reims-Go", License: "MIT",
		Name: plugin.LocalizedText{EnUS: id}, Engines: plugin.Engines{PluginAPI: "^1.0.0"},
		Entry: plugin.Entry{Sidecar: "bin/test.exe"}, Permissions: []string{"host:clipboard", "vm:read"},
	})
	if err != nil {
		t.Fatal(err)
	}
	code := []byte("MZ-sidecar-fixture")
	files := map[string][]byte{"plugin.json": manifest, "bin/test.exe": code}
	unsigned := makePluginZip(t, files, nil, false)
	untrusted := newTrustTestManager(t)
	blocked, err := untrusted.InstallArchiveWithSource(ctx, unsigned, plugin.SourceMarket, plugin.PackageInstallOptions{IndexTrust: plugin.TrustOfficial})
	if err != nil || !blocked.NeedsApproval || blocked.Enabled || len(blocked.ApprovedPermissions) != 0 {
		t.Fatalf("index-only sidecar = %+v, %v", blocked, err)
	}
	archive := makePluginZip(t, files, priv, false)
	mgr := open()
	info, err := mgr.InstallArchiveWithSource(ctx, archive, plugin.SourceMarket, plugin.PackageInstallOptions{IndexTrust: plugin.TrustOfficial})
	if err != nil {
		t.Fatal(err)
	}
	if !info.Enabled || info.NeedsApproval || info.EntryHash != sha256HexBytes(code) {
		t.Fatalf("expected approved sidecar: %+v", info)
	}
	mgr.Close()
	restarted := open()
	defer restarted.Close()
	saved, ok := restarted.Registry().Info(id)
	if !ok || !saved.Enabled || saved.NeedsApproval || !slices.Equal(saved.ApprovedPermissions, []string{"host:clipboard", "vm:read"}) {
		t.Fatalf("approval lost on restart: %+v", saved)
	}
	if err := os.WriteFile(saved.EntryPath, []byte("MZ-modified"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := restarted.LoadExternal(); err != nil {
		t.Fatal(err)
	}
	if changed, ok := restarted.Registry().Info(id); !ok || changed.Enabled || !changed.NeedsApproval || restarted.Enable(ctx, id, false) == nil {
		t.Fatalf("modified official sidecar bypassed review: %+v", changed)
	}
}

func TestMarketTrustAndEntryChanges(t *testing.T) {
	const id = "official.theme.interactive"
	ctx := context.Background()
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	keys := []plugin.SigningKey{{Trust: plugin.TrustOfficial, PublicKey: pub}}
	build := func(t *testing.T, version, script string) string {
		t.Helper()
		raw, err := json.Marshal(plugin.Manifest{
			Schema: 1, ID: id, Version: version, Publisher: "Reims-Go", License: "MIT",
			Name: plugin.LocalizedText{EnUS: id}, Engines: plugin.Engines{PluginAPI: "^1.0.0", UIAPI: "^2.0.0"},
			Permissions: []string{"ui:script", "host:clipboard"},
			Settings: &plugin.SettingsSchema{Scope: "vm", Properties: map[string]plugin.SettingProperty{
				"allow_ai_access": {Type: "boolean", Default: false},
			}},
			Contributes: plugin.Contributes{Themes: []plugin.ThemeContribution{{
				ID: id, Name: plugin.LocalizedText{EnUS: id}, Stylesheet: "theme.css", UIScript: "theme.js",
			}}},
		})
		if err != nil {
			t.Fatal(err)
		}
		return makePluginZip(t, map[string][]byte{
			"plugin.json": raw, "theme.css": []byte(".rg-p-sidebar { color: var(--text-primary); }"), "theme.js": []byte(script),
		}, priv, false)
	}
	first := build(t, "1.0.0", "// first")
	install := func(t *testing.T, mgr *plugin.Manager, archive string, source plugin.SourceKind, trust plugin.TrustLevel) *plugin.PluginInfo {
		t.Helper()
		info, err := mgr.InstallArchiveWithSource(ctx, archive, source, plugin.PackageInstallOptions{
			Keyring: []plugin.SigningKey{{PublicKey: pub, Trust: trust}},
		})
		if err != nil {
			t.Fatal(err)
		}
		return info
	}
	requireReview := func(t *testing.T, mgr *plugin.Manager, info *plugin.PluginInfo) {
		t.Helper()
		if !info.NeedsApproval || info.Enabled || mgr.Enable(ctx, id, false) == nil {
			t.Fatalf("expected review before enabling: %+v", info)
		}
	}
	for _, tc := range []struct {
		source plugin.SourceKind
		trust  plugin.TrustLevel
	}{
		{plugin.SourceLocal, plugin.TrustOfficial},
		{plugin.SourceMarket, plugin.TrustCommunity},
		{plugin.SourceMarket, plugin.TrustVerified},
		{plugin.SourceMarket, "unknown"},
	} {
		t.Run(string(tc.source)+"-"+string(tc.trust), func(t *testing.T) {
			mgr := newTrustTestManager(t)
			requireReview(t, mgr, install(t, mgr, first, tc.source, tc.trust))
			if err := mgr.Enable(ctx, id, true); err != nil {
				t.Fatal(err)
			}
			if mgr.DefaultAIAccessEligible(id) {
				t.Fatal("manual package approval also granted AI access")
			}
		})
	}
	t.Run("fresh official default survives restart", func(t *testing.T) {
		root := t.TempDir()
		open := func() *plugin.Manager {
			mgr, err := plugin.NewManager(plugin.ManagerOptions{DataRoot: root, Keyring: keys})
			if err != nil {
				t.Fatal(err)
			}
			return mgr
		}
		mgr := open()
		install(t, mgr, first, plugin.SourceMarket, plugin.TrustOfficial)
		if err := mgr.SetDeclaredSettings(id, "driver:vm", map[string]any{"allow_ai_access": false}); err != nil {
			t.Fatal(err)
		}
		mgr.Close()
		reloaded := open()
		defer reloaded.Close()
		if err := reloaded.LoadExternal(); err != nil {
			t.Fatal(err)
		}
		reloaded.Registry().Reconcile(ctx)
		if value, saved := reloaded.SavedBoolSettingState(id, "driver:vm", "allow_ai_access"); !saved || value || !reloaded.DefaultAIAccessEligible(id) {
			t.Fatal("restart lost either the install default or the per-VM denial")
		}
	})
	t.Run("signature downgrade with official index", func(t *testing.T) {
		mgr := newTrustTestManager(t)
		install(t, mgr, first, plugin.SourceMarket, plugin.TrustOfficial)
		for _, key := range []string{"$host.default_ai_access", "$host.signed_approval"} {
			if _, visible := mgr.GetSettings(id, "", false)[key]; visible || mgr.SetSettings(id, "", map[string]any{key: true}) == nil {
				t.Fatalf("host marker %q exposed as a plugin setting", key)
			}
		}
		info, err := mgr.InstallArchiveWithSource(ctx, first, plugin.SourceMarket, plugin.PackageInstallOptions{
			IndexTrust: plugin.TrustOfficial,
			Keyring:    []plugin.SigningKey{{PublicKey: pub, Trust: plugin.TrustVerified}},
		})
		if err != nil {
			t.Fatal(err)
		}
		requireReview(t, mgr, info)
		if err := mgr.Enable(ctx, id, true); err != nil || mgr.DefaultAIAccessEligible(id) {
			t.Fatalf("index label retained signed AI default: %v", err)
		}
	})
	t.Run("upgrade and tampering", func(t *testing.T) {
		mgr := newTrustTestManager(t)
		info := install(t, mgr, first, plugin.SourceMarket, plugin.TrustOfficial)
		if !info.Enabled || info.NeedsApproval || info.EntryHash != sha256HexBytes([]byte("// first")) {
			t.Fatalf("initial install: %+v", info)
		}
		if !mgr.DefaultAIAccessEligible(id) {
			t.Fatal("fresh signed official install missing managed VM default")
		}
		if err := mgr.Disable(ctx, id); err != nil {
			t.Fatal(err)
		}
		same := install(t, mgr, build(t, "1.0.1", "// first"), plugin.SourceMarket, plugin.TrustOfficial)
		if same.Enabled || same.NeedsApproval {
			t.Fatal("same-entry update changed the disabled preference or dropped approval")
		}
		if err := os.WriteFile(same.EntryPath, []byte("// changed on disk"), 0o644); err != nil {
			t.Fatal(err)
		}
		if mgr.Enable(ctx, id, false) == nil {
			t.Fatal("accepted a modified entry while disabled")
		}
		changed, _ := mgr.Registry().Info(id)
		requireReview(t, mgr, &changed)
		second := build(t, "1.0.2", "// second")
		requireReview(t, mgr, install(t, mgr, second, plugin.SourceMarket, plugin.TrustOfficial))
		if err := mgr.Enable(ctx, id, true); err != nil {
			t.Fatal(err)
		}
		requireReview(t, mgr, install(t, mgr, second, plugin.SourceLocal, plugin.TrustOfficial))
	})
	t.Run("previously installed signed package", func(t *testing.T) {
		root := t.TempDir()
		layout := plugin.NewPluginsLayout(root)
		pkg, err := plugin.InstallArchive(layout, first, plugin.PackageInstallOptions{Keyring: keys})
		if err != nil {
			t.Fatal(err)
		}
		store := plugin.NewStateStore(layout.Root)
		if err := store.Save(&plugin.StateFile{Plugins: map[string]*plugin.PluginRecord{
			id: {ID: id, Version: pkg.Manifest.Version, Source: plugin.SourceMarket, Trust: plugin.TrustOfficial},
		}}); err != nil {
			t.Fatal(err)
		}
		t.Setenv(plugin.EnvPluginExtraKeys, "")
		var logs []string
		noKeys, err := plugin.NewManager(plugin.ManagerOptions{DataRoot: root, Logger: func(_, msg string) { logs = append(logs, msg) }})
		if err != nil {
			t.Fatal(err)
		}
		if err := noKeys.LoadExternal(); err != nil {
			t.Fatal(err)
		}
		if info, ok := noKeys.Registry().Info(id); !ok || !info.NeedsApproval || noKeys.Enable(ctx, id, false) == nil ||
			!strings.Contains(strings.Join(logs, " "), "no trusted signing keys") {
			t.Fatalf("missing keyring must require review: %+v, logs %v", info, logs)
		}
		noKeys.Close()
		mgr, err := plugin.NewManager(plugin.ManagerOptions{DataRoot: root, Keyring: keys})
		if err != nil {
			t.Fatal(err)
		}
		defer mgr.Close()
		if err := mgr.LoadExternal(); err != nil {
			t.Fatal(err)
		}
		if info, ok := mgr.Registry().Info(id); !ok || info.Enabled || info.NeedsApproval {
			t.Fatalf("legacy install should await one click: %+v", info)
		}
		if err := mgr.Enable(ctx, id, false); err != nil {
			t.Fatal(err)
		}
		if mgr.DefaultAIAccessEligible(id) {
			t.Fatal("legacy one-click enable silently granted AI access")
		}
		state, err := store.Load()
		if err != nil {
			t.Fatal(err)
		}
		rec := state.Plugins[id]
		if !rec.Enabled || rec.ApprovedEntryHash != pkg.EntryHash || !slices.Equal(rec.ApprovedPermissions, pkg.Manifest.Permissions) {
			t.Fatalf("approval not persisted: %+v", rec)
		}
	})
}
