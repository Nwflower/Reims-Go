package app

import (
	"github.com/Nwflower/reims-go/internal/config"
	"github.com/Nwflower/reims-go/internal/netproxy"
)

func (a *App) githubMirrorConfigLocked() netproxy.GitHubMirrorConfig {
	if a.cfg == nil {
		return netproxy.GitHubMirrorConfig{}
	}
	return netproxy.GitHubMirrorConfig{
		Enabled: a.cfg.GitHubMirrorEnabled,
		URL:     a.cfg.GitHubMirrorURL,
	}
}

func (a *App) syncGitHubMirrorLocked() {
	netproxy.SetGitHubMirrorConfig(a.githubMirrorConfigLocked())
}

// GetGitHubMirrorConfig returns the saved GitHub China mirror setting with the
// default preset URL populated for display (without enabling it).
func (a *App) GetGitHubMirrorConfig() netproxy.GitHubMirrorConfig {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.githubMirrorConfigLocked().WithDefaults()
}

// SetGitHubMirrorConfig validates, persists, and immediately applies the
// optional GitHub China mirror acceleration setting.
func (a *App) SetGitHubMirrorConfig(cfg netproxy.GitHubMirrorConfig) error {
	normalized, err := cfg.Normalize()
	if err != nil {
		return err
	}
	if err := a.setPreference(func(c *config.Config) {
		c.GitHubMirrorEnabled = normalized.Enabled
		c.GitHubMirrorURL = normalized.URL
	}); err != nil {
		return err
	}
	a.mu.Lock()
	a.syncGitHubMirrorLocked()
	a.mu.Unlock()
	return nil
}

// TestGitHubMirror probes the candidate GitHub mirror URL and returns latency
// and HTTP status without altering the persisted setting.
func (a *App) TestGitHubMirror(cfg netproxy.GitHubMirrorConfig) (netproxy.GitHubMirrorTestResult, error) {
	return netproxy.TestGitHubMirror(a.baseCtx(), cfg)
}
