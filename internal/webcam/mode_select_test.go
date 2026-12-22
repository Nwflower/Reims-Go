package webcam

import "testing"

func TestSelectBestNativeMode(t *testing.T) {
	cases := []struct {
		name   string
		modes  []nativeVideoMode
		wantW  int
		wantH  int
		expect nativeVideoMode
		ok     bool
	}{
		{
			name: "exact 720p prefers NV12@30 over MJPG@30",
			modes: []nativeVideoMode{
				{index: 0, fmtName: "MJPG", w: 1280, h: 720, fps: 30},
				{index: 1, fmtName: "NV12", w: 1280, h: 720, fps: 30},
			},
			wantW: 1280, wantH: 720,
			expect: nativeVideoMode{index: 1, fmtName: "NV12", w: 1280, h: 720, fps: 30},
			ok: true,
		},
		{
			name: "exact 480p match",
			modes: []nativeVideoMode{
				{index: 0, fmtName: "NV12", w: 1280, h: 720, fps: 30},
				{index: 1, fmtName: "YUY2", w: 640, h: 480, fps: 30},
			},
			wantW: 640, wantH: 480,
			expect: nativeVideoMode{index: 1, fmtName: "YUY2", w: 640, h: 480, fps: 30},
			ok: true,
		},
		{
			name: "USB 2.0 MJPG@30 beats YUY2@10",
			modes: []nativeVideoMode{
				{index: 0, fmtName: "YUY2", w: 1280, h: 720, fps: 10},
				{index: 1, fmtName: "MJPG", w: 1280, h: 720, fps: 30},
			},
			wantW: 1280, wantH: 720,
			expect: nativeVideoMode{index: 1, fmtName: "MJPG", w: 1280, h: 720, fps: 30},
			ok: true,
		},
		{
			name: "1080p-only camera selects 1080p for resize",
			modes: []nativeVideoMode{
				{index: 0, fmtName: "NV12", w: 1920, h: 1080, fps: 30},
			},
			wantW: 1280, wantH: 720,
			expect: nativeVideoMode{index: 0, fmtName: "NV12", w: 1920, h: 1080, fps: 30},
			ok: true,
		},
		{
			name: "missing 640x480 picks 720p over 1080p",
			modes: []nativeVideoMode{
				{index: 0, fmtName: "NV12", w: 1920, h: 1080, fps: 30},
				{index: 1, fmtName: "NV12", w: 1280, h: 720, fps: 30},
			},
			wantW: 640, wantH: 480,
			expect: nativeVideoMode{index: 1, fmtName: "NV12", w: 1280, h: 720, fps: 30},
			ok: true,
		},
		{
			name: "YUY2@10-only still succeeds",
			modes: []nativeVideoMode{
				{index: 0, fmtName: "YUY2", w: 640, h: 480, fps: 10},
			},
			wantW: 640, wantH: 480,
			expect: nativeVideoMode{index: 0, fmtName: "YUY2", w: 640, h: 480, fps: 10},
			ok: true,
		},
		{
			name: "640x480@30 beats 1280x720@7.5",
			modes: []nativeVideoMode{
				{index: 0, fmtName: "YUY2", w: 1280, h: 720, fps: 7.5},
				{index: 1, fmtName: "YUY2", w: 640, h: 480, fps: 30},
			},
			wantW: 1280, wantH: 720,
			expect: nativeVideoMode{index: 1, fmtName: "YUY2", w: 640, h: 480, fps: 30},
			ok: true,
		},
		{
			name:  "unsupported formats rejected",
			modes: []nativeVideoMode{{index: 0, fmtName: "H264", w: 1280, h: 720, fps: 30}},
			wantW: 1280, wantH: 720,
			ok: false,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := selectBestNativeMode(tc.modes, tc.wantW, tc.wantH)
			if ok != tc.ok {
				t.Fatalf("ok=%v want=%v (got=%+v)", ok, tc.ok, got)
			}
			if ok && got != tc.expect {
				t.Fatalf("got %+v want %+v", got, tc.expect)
			}
		})
	}
}

func TestSelectCameraByID(t *testing.T) {
	cams := []CameraDevice{
		{ID: `\\?\ir-cam`, Name: "IR Camera", IsIR: true},
		{ID: `\\?\rgb-cam`, Name: "Integrated Camera", IsIR: false},
	}
	idx, err := selectCameraByID(cams, "")
	if err != nil || idx != 1 {
		t.Fatalf("auto-pick expected index 1, got idx=%d err=%v", idx, err)
	}
	idx, err = selectCameraByID(cams, `\\?\IR-CAM`)
	if err != nil || idx != 0 {
		t.Fatalf("explicit ID match expected 0, got idx=%d err=%v", idx, err)
	}
	idx, err = selectCameraByID(cams, "integrated camera")
	if err != nil || idx != 1 {
		t.Fatalf("explicit name match expected 1, got idx=%d err=%v", idx, err)
	}
	if _, err := selectCameraByID(cams, `\\?\missing-usb-cam`); err == nil {
		t.Fatal("missing explicit deviceID must return error, not silently fall back")
	}
	if _, err := selectCameraByID(nil, ""); err == nil {
		t.Fatal("empty camera list must return error")
	}
}
