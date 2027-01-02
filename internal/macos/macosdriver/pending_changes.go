package macosdriver

import (
	"slices"
	"strconv"
	"strings"

	"github.com/Nwflower/reims-go/internal/macos/reims"
)

type PendingChange struct {
	Field string `json:"field"`
	From  string `json:"from"`
	To    string `json:"to"`
}

func PendingVMSettingsChanges(outcome SettingsOutcome, opts reims.SetOpts, nativeAspectLock, aspectLockStarting, clientSnapActive bool) []PendingChange {
	if !outcome.Valid || !outcome.Running {
		return nil
	}
	before, after := outcome.Before, outcome.After
	candidates := []struct {
		touched bool
		change  PendingChange
	}{
		{opts.CPUs > 0, PendingChange{Field: "cpus", From: strconv.Itoa(before.CPUs), To: strconv.Itoa(after.CPUs)}},
		{opts.Memory != "", PendingChange{Field: "memory", From: before.Memory, To: after.Memory}},
		{opts.AutoResolution != nil, PendingChange{Field: "auto_resolution", From: strconv.FormatBool(before.AutoResolution), To: strconv.FormatBool(after.AutoResolution)}},
		{opts.Resolution != "", PendingChange{Field: "resolution", From: before.Resolution, To: after.Resolution}},
		{opts.GPU != "", PendingChange{Field: "gpu", From: before.GPU, To: after.GPU}},
		{opts.Displays > 0, PendingChange{Field: "displays", From: strconv.Itoa(before.Displays), To: strconv.Itoa(after.Displays)}},
		{strings.TrimSpace(opts.DiskController) != "", PendingChange{Field: "disk_controller", From: before.DiskController, To: after.DiskController}},
		{strings.TrimSpace(opts.DiskCache) != "", PendingChange{Field: "disk_cache", From: before.DiskCache, To: after.DiskCache}},
		{opts.Borderless != nil, PendingChange{Field: "borderless", From: strconv.FormatBool(before.Borderless), To: strconv.FormatBool(after.Borderless)}},
		{opts.NestedVirt != nil, PendingChange{Field: "nested_virt", From: strconv.FormatBool(before.NestedVirt), To: strconv.FormatBool(after.NestedVirt)}},
		{opts.Audio != nil, PendingChange{Field: "audio", From: strconv.FormatBool(before.Audio), To: strconv.FormatBool(after.Audio)}},
		{opts.AudioBackend != "", PendingChange{Field: "audio_backend", From: before.AudioBackend, To: after.AudioBackend}},
		{strings.TrimSpace(opts.GuestLang) != "", PendingChange{Field: "guest_lang", From: before.GuestLang, To: after.GuestLang}},
	}
	out := make([]PendingChange, 0, len(candidates))
	for _, item := range candidates {
		if item.touched || !noPendingChange(item.change) {
			out = append(out, item.change)
		}
	}
	if !aspectLockStarting && (opts.LockAspectRatio != nil || before.LockAspectRatio != after.LockAspectRatio) {
		switch {
		case nativeAspectLock:
			out = append(out, PendingChange{Field: "lock_aspect_ratio", From: "true", To: strconv.FormatBool(after.LockAspectRatio)})
		case clientSnapActive:
			out = append(out, PendingChange{Field: "lock_aspect_ratio", From: "false", To: "false"})
		default:
			out = append(out, PendingChange{Field: "lock_aspect_ratio", From: "false", To: strconv.FormatBool(after.LockAspectRatio)})
		}
	}
	return out
}

func MergePendingChanges(existing, incoming []PendingChange) []PendingChange {
	merged := make([]PendingChange, 0, len(existing)+len(incoming))
	for _, changes := range [2][]PendingChange{existing, incoming} {
		for _, change := range changes {
			index := slices.IndexFunc(merged, func(pending PendingChange) bool { return pending.Field == change.Field })
			if index < 0 {
				merged = append(merged, change)
			} else {
				merged[index].To = change.To
			}
		}
	}
	return slices.DeleteFunc(merged, noPendingChange)
}

func noPendingChange(change PendingChange) bool {
	if change.Field == "memory" || change.Field == "resolution" || change.Field == "disk_controller" || change.Field == "disk_cache" {
		return strings.EqualFold(change.From, change.To)
	}
	return change.From == change.To
}
