package builtin

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestCachedQMPResolverCachesExistingSocketAndInvalidatesOnMissingOrEvent(t *testing.T) {
	dir := t.TempDir()
	sockA := filepath.Join(dir, "a.qmp")
	sockB := filepath.Join(dir, "b.qmp")
	if err := os.WriteFile(sockA, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(sockB, nil, 0o600); err != nil {
		t.Fatal(err)
	}

	probes := 0
	current := sockA
	r := newCachedQMPResolver(
		func(string) string { return filepath.Join(dir, "fallback.qmp") },
		func(context.Context, string) (string, bool) {
			probes++
			return current, true
		},
	)

	ctx := t.Context()
	if got := r.Resolve(ctx, dir); got != sockA || probes != 1 {
		t.Fatalf("first resolve = (%q, probes=%d), want (%q, 1)", got, probes, sockA)
	}
	// Second call hits cache without running probe again.
	if got := r.Resolve(ctx, dir); got != sockA || probes != 1 {
		t.Fatalf("cached resolve = (%q, probes=%d), want (%q, 1)", got, probes, sockA)
	}

	// Removing the cached socket invalidates the cache and triggers a fresh probe.
	if err := os.Remove(sockA); err != nil {
		t.Fatal(err)
	}
	current = sockB
	if got := r.Resolve(ctx, dir); got != sockB || probes != 2 {
		t.Fatalf("re-probe after removal = (%q, probes=%d), want (%q, 2)", got, probes, sockB)
	}

	// Explicit lifecycle invalidation forces re-probe even when socket still exists.
	r.Invalidate(dir)
	if got := r.Resolve(ctx, dir); got != sockB || probes != 3 {
		t.Fatalf("re-probe after Invalidate = (%q, probes=%d), want (%q, 3)", got, probes, sockB)
	}
}

func TestCachedQMPResolverBacksOffAfterFailedProbe(t *testing.T) {
	dir := t.TempDir()
	fallbackPath := filepath.Join(dir, "fallback.qmp")
	now := time.Date(2026, 12, 26, 10, 0, 0, 0, time.UTC)

	probes := 0
	r := newCachedQMPResolver(
		func(string) string { return fallbackPath },
		func(context.Context, string) (string, bool) {
			probes++
			return fallbackPath, false
		},
	)
	r.now = func() time.Time { return now }

	ctx := t.Context()
	if got := r.Resolve(ctx, dir); got != fallbackPath || probes != 1 {
		t.Fatalf("initial failed probe = (%q, probes=%d), want (%q, 1)", got, probes, fallbackPath)
	}
	// Within backoff window, skip probe and return fallback immediately.
	now = now.Add(5 * time.Second)
	if got := r.Resolve(ctx, dir); got != fallbackPath || probes != 1 {
		t.Fatalf("backoff resolve = (%q, probes=%d), want (%q, 1)", got, probes, fallbackPath)
	}
	// Past backoff window, re-probe once.
	now = now.Add(qmpProbeBackoff)
	if got := r.Resolve(ctx, dir); got != fallbackPath || probes != 2 {
		t.Fatalf("post-backoff resolve = (%q, probes=%d), want (%q, 2)", got, probes, fallbackPath)
	}
}
