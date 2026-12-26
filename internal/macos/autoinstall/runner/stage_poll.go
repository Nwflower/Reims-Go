package runner

import (
	"context"
	"image"
	"time"

	"github.com/Nwflower/reims-go/internal/macos/autoinstall/hostclient"
	"github.com/Nwflower/reims-go/internal/macos/autoinstall/vision"
	"github.com/Nwflower/reims-go/pkg/pluginsdk"
)

// Keep one poller per stage invocation. Install can consume a serial milestone
// before taking a screenshot, and both install and setup can recognize success
// before checking a non-fatal watchdog on an otherwise usable frame.
type stagePoll struct {
	runner       *Runner
	wd           *Watchdog
	stage        string
	interval     time.Duration
	tel          pluginsdk.VMTelemetry
	previous     image.Image
	changed      bool
	bootProgress bool
}

func (r *Runner) pollStage(stage string, wd *Watchdog) *stagePoll {
	interval := r.opts.PollInterval
	if stage == StageInstallWait {
		interval = r.opts.Stage3Interval
	}
	return &stagePoll{runner: r, stage: stage, wd: wd, interval: interval}
}

func (p *stagePoll) begin(ctx context.Context) error {
	r := p.runner
	if err := r.waitIfPaused(ctx); err != nil {
		return err
	}
	if p.stage == StageBootRecovery {
		r.setState(ctx, StageBootRecovery, StatusRunning, "Waiting for macOS Recovery screen", "")
	}
	if p.stage != StageOfflineTerminal {
		p.tel, _ = r.host.Telemetry(ctx, r.cfg.VM)
	}
	return ctx.Err()
}

func (p *stagePoll) watchdog(ctx context.Context) (bool, error) {
	r := p.runner
	reason, detail, tripped := p.wd.Check(r.opts.NowFunc(), p.tel, p.stage, p.changed)
	if !tripped {
		return false, nil
	}
	prefix := "Watchdog halted boot: "
	switch p.stage {
	case StageInstallWait:
		prefix = "Install watchdog paused: "
	case StageSetupAssistant:
		prefix = "Watchdog paused during Setup Assistant: "
	}
	if err := r.pauseAndWaitResume(ctx, reason, prefix+detail, detail); err != nil {
		return false, err
	}
	p.wd.ResetAfterResume(r.opts.NowFunc())
	return true, nil
}

func (p *stagePoll) retry(ctx context.Context) error {
	if p.stage == StageInstallWait || p.stage == StageSetupAssistant {
		if resumed, err := p.watchdog(ctx); resumed || err != nil {
			return err
		}
	}
	return p.runner.sleep(ctx, p.interval)
}

// A nil frame with no error means the poll has handled the retry or resume.
func (p *stagePoll) capture(ctx context.Context) (image.Image, hostclient.ScreenshotMeta, error) {
	var empty hostclient.ScreenshotMeta
	if p.stage == StageBootRecovery {
		if resumed, err := p.watchdog(ctx); resumed || err != nil {
			return nil, empty, err
		}
	}
	img, meta, err := p.runner.captureFull(ctx)
	p.changed = false
	p.bootProgress = false
	if err != nil {
		kind := classifyHostError(err)
		if !kind.interrupts() && (p.stage == StageInstallWait || p.stage == StageSetupAssistant) {
			if resumed, wdErr := p.watchdog(ctx); resumed || wdErr != nil {
				return nil, empty, wdErr
			}
		}
		if kind.retryable() {
			p.bootProgress = true
			return nil, empty, p.runner.sleep(ctx, p.interval)
		}
		return nil, empty, err
	}
	if p.stage == StageInstallWait && img != nil {
		p.changed = p.previous != nil && vision.FrameDiffRatio(p.previous, img) > 0.015
		p.previous = img
	}
	if img == nil || meta.Blank || vision.DetectAppleProgress(img) {
		p.bootProgress = meta.Blank || img != nil
		return nil, empty, p.retry(ctx)
	}
	return img, meta, nil
}
