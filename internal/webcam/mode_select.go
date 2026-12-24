package webcam

import (
	"errors"
	"fmt"
	"strings"
)

type nativeVideoMode struct {
	index   uint32
	fmtName string
	w, h    int
	fps     float64
}

func selectBestNativeMode(modes []nativeVideoMode, wantW, wantH int) (nativeVideoMode, bool) {
	var best nativeVideoMode
	bestScore := -1
	for _, m := range modes {
		if m.w <= 0 || m.h <= 0 || m.w > 3840 || m.h > 2160 {
			continue
		}
		var fmtScore int
		switch m.fmtName {
		case "NV12":
			fmtScore = 60
		case "YUY2":
			fmtScore = 40
		case "MJPG":
			fmtScore = 20
		default:
			continue
		}

		score := fmtScore
		if m.fps >= 14.0 {
			score += 10000
		}
		switch {
		case m.w == wantW && m.h == wantH:
			score += 2000
		case m.w >= wantW && m.h >= wantH:
			diff := (m.w*m.h - wantW*wantH) / 10000
			if diff > 400 {
				diff = 400
			}
			score += 1200 - diff
		default:
			diff := (wantW*wantH - m.w*m.h) / 10000
			if diff < 0 {
				diff = -diff
			}
			if diff > 300 {
				diff = 300
			}
			score += 400 - diff
		}

		switch {
		case m.fps >= 29.0 && m.fps <= 31.0:
			score += 600
		case m.fps > 31.0:
			score += 550
		case m.fps >= 24.0:
			score += 400
		case m.fps >= 14.0:
			score += 200
		case m.fps > 0:
			score += 50
		}

		if score > bestScore {
			bestScore = score
			best = m
		}
	}
	return best, bestScore >= 0
}

func selectCameraByID(cams []CameraDevice, deviceID string) (int, error) {
	if len(cams) == 0 {
		return -1, errors.New("no Windows video capture cameras found")
	}
	if deviceID != "" {
		for i, c := range cams {
			if strings.EqualFold(c.ID, deviceID) {
				return i, nil
			}
		}
		for i, c := range cams {
			if strings.EqualFold(c.Name, deviceID) {
				return i, nil
			}
		}
		return -1, fmt.Errorf("selected camera %q not found", deviceID)
	}
	for i, c := range cams {
		if !c.IsIR {
			return i, nil
		}
	}
	return 0, nil
}
