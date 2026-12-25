package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"github.com/Nwflower/reims-go/internal/distro"
	"github.com/Nwflower/reims-go/internal/host"
)

// DistroDownloadRequest selects which official upstream Linux distribution
// asset set to download into <DataRoot>/images/<distro-id>/.
type DistroDownloadRequest struct {
	DistroID  string   `json:"distro_id"`
	ChannelID string   `json:"channel_id,omitempty"`
	BootModes []string `json:"boot_modes,omitempty"`
}

// DistroDownloadResult is serialized as JSON in Task.Result when a
// distro-download task succeeds, so the wizard can auto-fill driver form fields.
type DistroDownloadResult struct {
	DistroID   string `json:"distro_id"`
	RootFSPath string `json:"rootfs_path,omitempty"`
	Kernel     string `json:"kernel,omitempty"`
	Initrd     string `json:"initrd,omitempty"`
	Disk       string `json:"disk,omitempty"`
}

// ListDistributions returns the built-in read-only metadata catalog of
// official upstream Linux distributions.
func (a *App) ListDistributions() []distro.Distribution {
	return distro.BuiltinCatalog()
}

// ListAndroidPortals returns the curated read-only directory of verified
// official upstream Android / OEM download portals (no third-party mirrors).
func (a *App) ListAndroidPortals() []distro.OfficialAndroidPortal {
	var inspector distro.AndroidMediaInspector
	return inspector.OfficialPortals()
}

// InspectAndroidMedia inspects a local Android ROM, ISO, OTA zip, payload.bin,
// Fastboot .tgz, boot.img, or sparse/raw image by binary signature.
func (a *App) InspectAndroidMedia(path string) (distro.AndroidMediaReport, error) {
	var inspector distro.AndroidMediaInspector
	return inspector.Inspect(path)
}

// DownloadDistributionAssets starts (or attaches to) a background task that
// downloads and checksum-verifies the official upstream assets for a Linux
// distribution matching the driver's supported boot modes.
func (a *App) DownloadDistributionAssets(req DistroDownloadRequest) (string, error) {
	if err := a.requireWritableDataRoot(); err != nil {
		return "", err
	}
	cfg := a.runtimeConfig()
	if err := cfg.EnsureDirs(); err != nil {
		return "", err
	}
	dist, ch, assets, modeKey, err := selectDistroAssets(distro.BuiltinCatalog(), req)
	if err != nil {
		return "", err
	}
	return a.startDistroDownloadTask(cfg.DataRoot, dist, ch, assets, modeKey, nil)
}

func (a *App) startDistroDownloadTask(
	dataRoot string,
	dist distro.Distribution,
	ch distro.ReleaseChannel,
	assets []distro.OfficialAsset,
	modeKey string,
	dlOverride *distro.Downloader,
) (string, error) {
	a.ensureTaskEmitter()
	taskKey := fmt.Sprintf("distro:%s:%s", dist.ID, modeKey)
	if chID := strings.ToLower(strings.TrimSpace(ch.ID)); chID != "" {
		taskKey += ":" + chID
	}
	subject := ch.Name
	if strings.TrimSpace(subject) == "" {
		subject = dist.Name
	}
	var (
		ctx    context.Context
		cancel context.CancelFunc
	)
	id, attached := a.tasks.mgr.startOrAttachRunning("distro-download", subject, taskKey, func(string) context.CancelFunc {
		ctx, cancel = context.WithCancel(a.baseCtx())
		return cancel
	})
	if attached {
		return id, nil
	}

	dl := dlOverride
	if dl == nil {
		dl = &distro.Downloader{DataRoot: dataRoot}
	}

	go func() {
		defer cancel()
		resolved := make([]distro.OfficialAsset, len(assets))
		copy(resolved, assets)
		for i, asset := range resolved {
			if strings.EqualFold(dist.ID, "alpine") && strings.TrimSpace(asset.IndexURL) != "" {
				a.tasks.mgr.update(id, host.Update{Kind: host.KindStep, Message: "resolving latest Alpine release"})
				if latest, err := dl.ResolveAlpineLatest(ctx, asset.IndexURL, "alpine-minirootfs"); err == nil {
					resolved[i] = latest
				}
			}
		}

		indexByID := make(map[string]int, len(resolved))
		for i, asset := range resolved {
			indexByID[asset.ID] = i
		}
		paths, err := dl.DownloadAssets(ctx, dist.ID, resolved, func(assetID string, done, total int64) {
			idx := indexByID[assetID]
			step := fmt.Sprintf("downloading %s (%d/%d)", resolved[idx].Filename, idx+1, len(resolved))
			a.tasks.mgr.update(id, host.Update{
				Kind:    host.KindProgress,
				Message: step,
				Done:    done,
				Total:   total,
				Percent: percent(done, total),
			})
		})
		if err != nil {
			a.tasks.mgr.finish(id, "", err)
			return
		}
		res := buildDistroDownloadResult(dist.ID, resolved, paths)
		raw, mErr := json.Marshal(res)
		if mErr != nil {
			a.tasks.mgr.finish(id, "", mErr)
			return
		}
		a.tasks.mgr.finish(id, string(raw), nil)
	}()
	return id, nil
}

func selectDistroAssets(catalog []distro.Distribution, req DistroDownloadRequest) (distro.Distribution, distro.ReleaseChannel, []distro.OfficialAsset, string, error) {
	distroID := strings.ToLower(strings.TrimSpace(req.DistroID))
	if distroID == "" {
		return distro.Distribution{}, distro.ReleaseChannel{}, nil, "", errors.New("distribution ID is required")
	}
	var dist *distro.Distribution
	for i := range catalog {
		if strings.EqualFold(catalog[i].ID, distroID) {
			dist = &catalog[i]
			break
		}
	}
	if dist == nil || len(dist.Channels) == 0 {
		return distro.Distribution{}, distro.ReleaseChannel{}, nil, "", fmt.Errorf("unknown official distribution %q", req.DistroID)
	}
	ch := dist.Channels[0]
	if cid := strings.TrimSpace(req.ChannelID); cid != "" {
		found := false
		for _, candidate := range dist.Channels {
			if strings.EqualFold(candidate.ID, cid) {
				ch = candidate
				found = true
				break
			}
		}
		if !found {
			return distro.Distribution{}, distro.ReleaseChannel{}, nil, "", fmt.Errorf("unknown channel %q for %s", cid, dist.ID)
		}
	}

	modeSet := make(map[string]bool, len(req.BootModes))
	for _, m := range req.BootModes {
		norm := strings.ToLower(strings.TrimSpace(m))
		if norm == "rootfs" || norm == "catalog" {
			norm = distro.BootModeWSLRootFS
		}
		if norm != "" {
			modeSet[norm] = true
		}
	}
	if len(modeSet) == 0 {
		for _, m := range dist.SupportedBootModes {
			modeSet[strings.ToLower(strings.TrimSpace(m))] = true
		}
	}

	// Priority 1: WSL rootfs mode (single archive).
	if modeSet[distro.BootModeWSLRootFS] && !modeSet[distro.BootModeLinuxDirect] && !modeSet[distro.BootModeCloudImage] {
		var wslAssets []distro.OfficialAsset
		for _, a := range ch.Assets {
			if a.BootMode == distro.BootModeWSLRootFS {
				wslAssets = append(wslAssets, a)
			}
		}
		if len(wslAssets) > 0 {
			return *dist, ch, wslAssets, distro.BootModeWSLRootFS, nil
		}
	}

	// Priority 2: Linux direct boot + optional cloud image disk for VMM.
	if modeSet[distro.BootModeLinuxDirect] || modeSet[distro.BootModeCloudImage] {
		var vmmAssets []distro.OfficialAsset
		for _, a := range ch.Assets {
			if (modeSet[distro.BootModeLinuxDirect] && a.BootMode == distro.BootModeLinuxDirect) ||
				(modeSet[distro.BootModeCloudImage] && a.BootMode == distro.BootModeCloudImage) {
				vmmAssets = append(vmmAssets, a)
			}
		}
		if len(vmmAssets) > 0 {
			return *dist, ch, vmmAssets, "vmm", nil
		}
	}

	// Fallback: match any requested boot mode in catalog order.
	var matched []distro.OfficialAsset
	for _, a := range ch.Assets {
		if modeSet[strings.ToLower(a.BootMode)] {
			matched = append(matched, a)
		}
	}
	if len(matched) == 0 {
		return distro.Distribution{}, distro.ReleaseChannel{}, nil, "", fmt.Errorf("no official assets for %s matching requested boot modes", dist.ID)
	}
	return *dist, ch, matched, matched[0].BootMode, nil
}

func buildDistroDownloadResult(distroID string, assets []distro.OfficialAsset, paths []string) DistroDownloadResult {
	res := DistroDownloadResult{DistroID: distroID}
	for i, asset := range assets {
		if i >= len(paths) {
			break
		}
		switch asset.Role {
		case "rootfs":
			res.RootFSPath = paths[i]
		case "kernel":
			res.Kernel = paths[i]
		case "initrd":
			res.Initrd = paths[i]
		case "cloud-image", "iso":
			if res.Disk == "" {
				res.Disk = paths[i]
			}
		}
	}
	return res
}
