package runtime

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/i18n"
	rt "github.com/Nwflower/reims-go/internal/runtime"
)

func TestNormalizeChannel(t *testing.T) {
	if got, err := NormalizeChannel("candidate"); err != nil || got != rt.ChannelAlpha {
		t.Fatalf("NormalizeChannel(candidate) = (%q, %v), want (%q, nil)", got, err, rt.ChannelAlpha)
	}
	if got, err := NormalizeChannel(rt.ChannelStable); err != nil || got != rt.ChannelStable {
		t.Fatalf("NormalizeChannel(stable) = (%q, %v), want (%q, nil)", got, err, rt.ChannelStable)
	}
	if _, err := NormalizeChannel("nightly"); err == nil {
		t.Fatal("expected unknown channel error")
	}
}

func TestRemoveTranslatesNotFound(t *testing.T) {
	cfg := &config.Config{DataRoot: t.TempDir()}
	_, err := Remove(cfg, i18n.EnUS, "deadbeef")
	if err == nil || !strings.Contains(err.Error(), "deadbeef") {
		t.Fatalf("expected localized not-found error mentioning commit, got %v", err)
	}
}

func TestTranslateActivateError(t *testing.T) {
	err := TranslateActivateError(i18n.EnUS, "abc1234", rt.ErrNotFound)
	if err == nil || !strings.Contains(err.Error(), "abc1234") {
		t.Fatalf("expected localized not-found error, got %v", err)
	}
	other := errors.New("boom")
	if got := TranslateActivateError(i18n.EnUS, "abc1234", other); !errors.Is(got, other) {
		t.Fatalf("expected passthrough error, got %v", got)
	}
	if _, _, err := New(nil).InstallArchive(context.Background(), &config.Config{DataRoot: t.TempDir()}, i18n.EnUS, "missing.zip", nil); err == nil {
		t.Fatal("expected install error for missing archive")
	}
}
