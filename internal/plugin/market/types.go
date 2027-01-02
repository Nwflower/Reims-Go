package market

import (
	_ "embed"
	"encoding/json"
	"net/http"
	"sync"
	"time"

	"github.com/Nwflower/reims-go/internal/fetch"
	"github.com/Nwflower/reims-go/internal/plugin"
)

// MarketEntryRisks estimates risk categories for a market listing from its
// declared kind, tier and permissions before anything is downloaded.
func MarketEntryRisks(e MarketEntry) []string {
	return plugin.EstimateMarketRisks(e.Tier, e.Kind, e.Permissions)
}

//go:embed market_fallback.json
var embeddedMarketFallbackJSON []byte

const (
	// EnvPluginMarketURL overrides the remote plugin market index URL(s).
	// Accepts a single HTTPS URL, a comma-separated list of mirror URLs, or
	// "off"/"offline" to use the embedded fallback only.
	EnvPluginMarketURL = "REIMS_GO_PLUGIN_MARKET_URL"

	// DefaultMarketIndexURL is the primary static plugin market index published
	// from the reims-go/plugins dist branch (never fetched on app startup).
	DefaultMarketIndexURL = "https://raw.githubusercontent.com/reims-go/plugins/dist/index.json"

	// DefaultMarketMirrorURL is the CDN mirror automatically tried when the
	// primary GitHub raw endpoint is unreachable or blocked.
	DefaultMarketMirrorURL = "https://cdn.jsdelivr.net/gh/reims-go/plugins@dist/index.json"

	defaultMarketCacheTTL     = 5 * time.Minute
	defaultMarketStallTimeout = 45 * time.Second
	maxMarketIndexBytes       = 4 << 20 // 4 MiB ceiling for lightweight index.json
)

// MarketRelease describes one selectable release version of a plugin in the market index.
type MarketRelease struct {
	Version     string               `json:"version"`
	Channel     string               `json:"channel,omitempty"` // "stable" | "alpha"
	DownloadURL string               `json:"download_url"`
	SHA256      string               `json:"sha256"`
	SizeBytes   int64                `json:"size_bytes,omitempty"`
	PublishedAt string               `json:"published_at,omitempty"`
	Changelog   plugin.LocalizedText `json:"changelog,omitempty"`
}

// MarketEntry describes one plugin published in the remote/embedded market index (§9).
type MarketEntry struct {
	ID          string               `json:"id"`
	Version     string               `json:"version"`
	Name        plugin.LocalizedText `json:"name"`
	Description plugin.LocalizedText `json:"description"`
	Publisher   string               `json:"publisher"`
	License     string               `json:"license"`
	Channel     string               `json:"channel"` // "stable" | "alpha"
	Trust       plugin.TrustLevel    `json:"trust"`
	Kind        string               `json:"kind,omitempty"` // "theme" | "locale" | "driver" | "tool" | "template" | "runtime"
	Tier        plugin.Tier          `json:"tier,omitempty"`
	Icon        *plugin.PluginIcon   `json:"icon,omitempty"`
	Homepage    string               `json:"homepage,omitempty"`
	ReadmeURL   string               `json:"readme_url,omitempty"`
	Engines     plugin.Engines       `json:"engines"`
	Platforms   []string             `json:"platforms,omitempty"`
	Permissions []string             `json:"permissions,omitempty"`
	DownloadURL string               `json:"download_url"`
	SHA256      string               `json:"sha256"`
	SizeBytes   int64                `json:"size_bytes,omitempty"`
	Signer      string               `json:"signer,omitempty"`
	Changelog   plugin.LocalizedText `json:"changelog,omitempty"`
	Releases    []MarketRelease      `json:"releases,omitempty"`
	Tags        []string             `json:"tags,omitempty"`
	// Locales lists the UI languages a locale pack provides. When absent,
	// they are inferred from tags and translated names (MarketEntryLocales).
	Locales   []string `json:"locales,omitempty"`
	Stars     int      `json:"stars,omitempty"`
	Downloads int      `json:"downloads,omitempty"`
	UpdatedAt string   `json:"updated_at,omitempty"`
}

// MarketWithdrawal represents a soft-withdrawn plugin: new installs are refused,
// while already-installed users keep running with a replacement advisory.
type MarketWithdrawal struct {
	ID          string               `json:"id"`
	Reason      plugin.LocalizedText `json:"reason"`
	InsteadID   string               `json:"instead_id,omitempty"`
	InsteadName string               `json:"instead_name,omitempty"`
	WithdrawnAt string               `json:"withdrawn_at,omitempty"`
}

// MarketIndex is the static index.json structure (§9).
type MarketIndex struct {
	Schema    int                `json:"schema"`
	UpdatedAt string             `json:"updated_at"`
	Plugins   []MarketEntry      `json:"plugins"`
	Withdrawn []MarketWithdrawal `json:"withdrawn,omitempty"`
}

// Decode the bundled index only if the market needs its offline fallback.
var embeddedFallback = sync.OnceValue(func() MarketIndex {
	var index MarketIndex
	if err := json.Unmarshal(embeddedMarketFallbackJSON, &index); err != nil {
		return MarketIndex{
			Schema:    1,
			UpdatedAt: "2026-11-30T00:00:00Z",
			Plugins:   []MarketEntry{},
		}
	}
	return index
})

// MarketCatalogItem pairs a MarketEntry with local install/compatibility state.
type MarketCatalogItem struct {
	Entry               MarketEntry       `json:"entry"`
	Installed           bool              `json:"installed"`
	InstalledVersion    string            `json:"installed_version,omitempty"`
	UpdateAvailable     bool              `json:"update_available"`
	Compatible          bool              `json:"compatible"`
	IncompatibleReason  string            `json:"incompatible_reason,omitempty"`
	Withdrawn           *MarketWithdrawal `json:"withdrawn,omitempty"`
	HighRiskPermissions []string          `json:"high_risk_permissions,omitempty"`
	Risks               []string          `json:"risks,omitempty"`
}

// MarketKindFacet counts listings of one kind, so the GUI builds its category
// filter from the index instead of a fixed list.
type MarketKindFacet struct {
	Kind  string `json:"kind"`
	Count int    `json:"count"`
}

// MarketBrowseOptions filters and controls market index browsing.
type MarketBrowseOptions struct {
	Query        string `json:"query,omitempty"`
	Kind         string `json:"kind,omitempty"`
	IncludeAlpha bool   `json:"include_alpha,omitempty"`
	ForceRefresh bool   `json:"force_refresh,omitempty"`
}

// MarketBrowseResult is returned by MarketClient.Browse for GUI & CLI consumption.
type MarketBrowseResult struct {
	Source             string              `json:"source"` // "remote" | "cache" | "fallback"
	Stale              bool                `json:"stale"`
	FetchError         string              `json:"fetch_error,omitempty"`
	UpdatedAt          string              `json:"updated_at,omitempty"`
	Items              []MarketCatalogItem `json:"items"`
	Kinds              []MarketKindFacet   `json:"kinds"`
	WithdrawnInstalled []MarketWithdrawal  `json:"withdrawn_installed,omitempty"`
}

// Install phases reported through MarketInstallOptions.OnPhase.
const (
	MarketPhaseDownload = "download"
	MarketPhaseInstall  = "install"
)

// MarketInstallOptions controls InstallFromMarket.
type MarketInstallOptions struct {
	Version      string
	IncludeAlpha bool
	ForceRefresh bool
	Keyring      []plugin.SigningKey
	OnProgress   fetch.Progress
	// OnPhase is called when the install moves to a new phase.
	OnPhase func(phase string)
}

// MarketClientOptions configures MarketClient.
type MarketClientOptions struct {
	Layout                 plugin.PluginsLayout
	HostVersion            string
	URLs                   []string
	HTTPClient             *http.Client
	DownloadClient         *http.Client
	CacheTTL               time.Duration
	DownloadStallTimeout   time.Duration
	AllowInsecureLocalhost bool
	// FirstParty marks URLs as the project's own index, whose trust levels
	// carry over to installs. The built-in default URLs always are.
	FirstParty bool
}
