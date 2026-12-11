package image

import (
	"context"
	"fmt"
	"strings"
	"sync"

	"github.com/Nwflower/reims-go/internal/host"
)

// Release describes one downloadable image offered by a SourceProvider.
type Release struct {
	ProviderID string `json:"provider_id"`
	ID         string `json:"id"`
	Title      string `json:"title"`
	Version    string `json:"version,omitempty"`
	SizeBytes  int64  `json:"size_bytes,omitempty"`
}

// SourceProvider is the guest-agnostic backend contract for an image catalog,
// cache, and downloader (built-in macOS or future third-party guest sources).
type SourceProvider interface {
	ID() string
	ListReleases(ctx context.Context) ([]Release, error)
	ListCached(ctx context.Context) ([]CachedItem, error)
	DeleteCached(ctx context.Context, name string) error
	Download(ctx context.Context, version string, onUpdate func(host.Update)) (string, error)
}

// QualifiedID combines a provider ID and provider-local item ID into a stable
// collision-free identifier (`<providerID>:<itemID>`).
func QualifiedID(providerID, itemID string) string {
	p := strings.TrimSpace(providerID)
	id := strings.TrimSpace(itemID)
	if p == "" {
		return id
	}
	return p + ":" + id
}

// SplitQualifiedID splits a provider-qualified ID into (providerID, itemID).
// When no separator is present, providerID defaults to defaultProvider.
func SplitQualifiedID(qualified, defaultProvider string) (providerID, itemID string) {
	if p, id, ok := strings.Cut(strings.TrimSpace(qualified), ":"); ok && p != "" {
		return p, strings.TrimSpace(id)
	}
	return strings.TrimSpace(defaultProvider), strings.TrimSpace(qualified)
}

// SourceRegistry holds active image source providers keyed by provider ID.
type SourceRegistry struct {
	mu        sync.RWMutex
	providers map[string]SourceProvider
}

// Register adds or replaces p in the registry.
func (r *SourceRegistry) Register(p SourceProvider) error {
	if p == nil || strings.TrimSpace(p.ID()) == "" {
		return fmt.Errorf("image source provider ID cannot be empty")
	}
	r.mu.Lock()
	if r.providers == nil {
		r.providers = make(map[string]SourceProvider)
	}
	r.providers[p.ID()] = p
	r.mu.Unlock()
	return nil
}

// Resolve returns the provider matching qualified (falling back to defaultID
// when unqualified) along with the provider-local item ID.
func (r *SourceRegistry) Resolve(qualified, defaultID string) (SourceProvider, string, error) {
	pid, itemID := SplitQualifiedID(qualified, defaultID)
	r.mu.RLock()
	p := r.providers[pid]
	r.mu.RUnlock()
	if p == nil {
		return nil, "", fmt.Errorf("image source provider %q not found", pid)
	}
	return p, itemID, nil
}
