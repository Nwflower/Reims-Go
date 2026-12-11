package image

import (
	"context"
	"testing"

	"github.com/Nwflower/reims-go/internal/host"
)

type stubImageProvider struct {
	id string
}

func (s *stubImageProvider) ID() string                                           { return s.id }
func (s *stubImageProvider) ListReleases(context.Context) ([]Release, error)      { return nil, nil }
func (s *stubImageProvider) ListCached(context.Context) ([]CachedItem, error)     { return nil, nil }
func (s *stubImageProvider) DeleteCached(context.Context, string) error           { return nil }
func (s *stubImageProvider) Download(context.Context, string, func(host.Update)) (string, error) {
	return "", nil
}

func TestSourceRegistryQualifiedIDs(t *testing.T) {
	var reg SourceRegistry
	p := &stubImageProvider{id: "builtin.images.macos"}
	if err := reg.Register(p); err != nil {
		t.Fatalf("Register failed: %v", err)
	}
	qid := QualifiedID("builtin.images.macos", "15.5")
	if qid != "builtin.images.macos:15.5" {
		t.Fatalf("QualifiedID = %q", qid)
	}
	got, item, err := reg.Resolve(qid, "other")
	if err != nil || got != p || item != "15.5" {
		t.Fatalf("Resolve(qualified) = (%v, %q, %v)", got, item, err)
	}
	got, item, err = reg.Resolve("15.5", "builtin.images.macos")
	if err != nil || got != p || item != "15.5" {
		t.Fatalf("Resolve(default) = (%v, %q, %v)", got, item, err)
	}
	if _, _, err := reg.Resolve("missing:1.0", "builtin.images.macos"); err == nil {
		t.Fatal("expected error for unknown provider")
	}
}
