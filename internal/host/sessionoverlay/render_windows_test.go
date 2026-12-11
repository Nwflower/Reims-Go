//go:build windows

package sessionoverlay

import "testing"

func TestRenderIslandFramePremultipliedAlphaAndContent(t *testing.T) {
	screenDC, _, _ := procGetDC.Call(0)
	if screenDC == 0 {
		t.Fatal("GetDC(0) returned 0")
	}
	defer procReleaseDC.Call(0, screenDC)

	var dw dwriteEngine
	defer dw.release()
	var canvas, scratch dibSurface
	defer canvas.release()
	defer scratch.release()

	st := State{
		VMKey:         "builtin.guest.macos:render-test",
		Locale:        "zh-CN",
		Title:         "AI 正在操作（安装器已授权）",
		StepBadge:     "当前步骤",
		StepText:      "步骤 2 · 磁盘工具抹盘",
		StatusLine:    "画面已锁定防干扰 · 正在抹掉目标磁盘并准备恢复环境，稍候自动继续",
		CanPause:      true,
		PauseLabel:    "暂停",
		ResumeLabel:   "继续",
		StopLabel:     "停止",
		CollapseLabel: "收起",
		InputLocked:   true,
		Dark:          true,
	}

	for _, tc := range []struct {
		name      string
		dpi       int32
		morph     float64
		pulse     float64
		paused    bool
		completed bool
	}{
		{"compact-96dpi", 96, 0, 0, false, false},
		{"mid-morph-96dpi", 96, 0.5, 0, false, false},
		{"expanded-96dpi", 96, 1, 0, false, false},
		{"expanded-96dpi-pulse", 96, 1, 0.8, false, false},
		{"expanded-144dpi-paused", 144, 1, 0, true, false},
		{"compact-96dpi-completed", 96, 0, 0, false, true},
		{"expanded-96dpi-completed", 96, 1, 0, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cur := st
			if tc.paused {
				cur.CanPause = false
				cur.CanResume = true
				cur.InputLocked = false
			}
			if tc.completed {
				cur.Title = "macOS 自动装机助手"
				cur.StepText = "已完成"
				cur.StatusLine = "已完成恢复模式安装并进入 macOS，画面输入已解锁"
				cur.Completed = true
				cur.CanPause = false
				cur.CanResume = false
				cur.InputLocked = false
				cur.CloseLabel = "关闭"
			}
			fonts := getIslandFonts(tc.dpi, scriptForLocale(cur.Locale))
			titleW := measureLineWidthDC(screenDC, fonts.compactTitle, cur.Title)
			lines := wrapStatusLines(screenDC, fonts.status, cur.StatusLine, scaleDP(tc.dpi, 324), 2)
			layout := computeIslandLayout(cur, tc.dpi, 1280, titleW, max(1, len(lines)), tc.morph)

			ok := renderIslandFrame(&canvas, &scratch, screenDC, renderParams{
				state:       cur,
				layout:      layout,
				statusLines: lines,
				fonts:       fonts,
				dw:          &dw,
				hoverZone:   zoneToggle,
				breath:      0.7,
				pulse:       tc.pulse,
			})
			if !ok {
				t.Fatal("renderIslandFrame returned false")
			}
			if canvas.w != layout.CanvasW || canvas.h != layout.CanvasH {
				t.Fatalf("canvas size = %dx%d, want %dx%d", canvas.w, canvas.h, layout.CanvasW, layout.CanvasH)
			}

			// Verify premultiplied alpha invariant (B,G,R <= A) across every pixel.
			nonZeroAlpha := 0
			for i := 0; i < len(canvas.bits); i += 4 {
				b, g, r, a := canvas.bits[i], canvas.bits[i+1], canvas.bits[i+2], canvas.bits[i+3]
				if b > a || g > a || r > a {
					t.Fatalf("pixel %d violates premultiplied alpha: BGRA=(%d,%d,%d,%d)", i/4, b, g, r, a)
				}
				if a > 0 {
					nonZeroAlpha++
				}
			}
			if nonZeroAlpha < int(layout.PillW*layout.PillH/2) {
				t.Fatalf("too few visible pixels rendered: %d", nonZeroAlpha)
			}
			// Corner pixel of outer shadow gutter should be fully transparent.
			if canvas.bits[3] != 0 {
				t.Fatalf("top-left outer corner alpha = %d, want 0", canvas.bits[3])
			}
			// Interior surface must be 100% solid opaque light macOS card (no frosted glass translucency).
			bgX := int(layout.PadX + scaleDP(tc.dpi, 12))
			bgY := int(layout.PadTop + layout.PillH - scaleDP(tc.dpi, 5))
			off := (bgY*int(canvas.w) + bgX) * 4
			bgB, bgG, bgR, bgA := canvas.bits[off], canvas.bits[off+1], canvas.bits[off+2], canvas.bits[off+3]
			if bgA != 255 || bgR < 235 || bgG < 235 || bgB < 235 {
				t.Fatalf("solid light macOS interior BGRA=(%d,%d,%d,%d), want opaque light (>=235,235,235,255)", bgB, bgG, bgR, bgA)
			}
		})
	}
}

func TestScriptForStateResolvesAutoAndMixedCJK(t *testing.T) {
	cases := []struct {
		name string
		st   State
		want scriptKind
	}{
		{
			name: "auto locale with Simplified Chinese step text",
			st:   State{Locale: "auto", Title: "AI 正在操作", StepText: "步骤 1 · 进入恢复环境"},
			want: scriptHans,
		},
		{
			name: "empty locale with Chinese text",
			st:   State{Locale: "", StatusLine: "画面已锁定防干扰"},
			want: scriptHans,
		},
		{
			name: "en-US locale displaying Chinese text avoids Latin CJK fallback",
			st:   State{Locale: "en-US", StepText: "步骤 2 · 磁盘工具抹盘"},
			want: scriptHans,
		},
		{
			name: "explicit Traditional Chinese locale preserved",
			st:   State{Locale: "zh-TW", StepText: "步驟 1 · 進入復原環境"},
			want: scriptHant,
		},
		{
			name: "auto locale with Japanese kana",
			st:   State{Locale: "auto", StepText: "ステップ 1 · リカバリ起動"},
			want: scriptJpan,
		},
		{
			name: "auto locale with Korean hangul",
			st:   State{Locale: "auto", StepText: "단계 1 · 복구 모드"},
			want: scriptKore,
		},
		{
			name: "pure English stays Latin",
			st:   State{Locale: "en-US", Title: "AI controlling VM", StepText: "Step 1 · Boot into Recovery", StopLabel: "Stop"},
			want: scriptLatn,
		},
	}
	for _, tc := range cases {
		if got := scriptForState(tc.st); got != tc.want {
			t.Errorf("%s: scriptForState(%+v) = %v, want %v", tc.name, tc.st, got, tc.want)
		}
	}
}

func TestDWriteEngineRenderTextAndEndDraw(t *testing.T) {
	screenDC, _, _ := procGetDC.Call(0)
	if screenDC == 0 {
		t.Skip("no desktop DC available")
	}
	defer procReleaseDC.Call(0, screenDC)

	var dw dwriteEngine
	defer dw.release()
	if !dw.ensureInit() {
		t.Fatal("dwriteEngine.ensureInit() returned false; Direct2D/DirectWrite vtable init failed")
	}
	var canvas dibSurface
	defer canvas.release()
	if !canvas.ensure(screenDC, 240, 48) {
		t.Fatal("dibSurface.ensure failed")
	}
	canvas.clear()
	if !dw.beginSurface(&canvas) {
		t.Fatal("dwriteEngine.beginSurface failed (BindDC / BeginDraw)")
	}
	ok := dw.drawText(96, scriptHans, styleHero, "macOS 自动装机", rect2i{Left: 8, Top: 8, Right: 232, Bottom: 40}, dwAlignLeading, 1, rgba{29, 29, 31}, 1.0)
	endOK := dw.endSurface()
	if !ok || !endOK {
		t.Fatalf("dwrite draw/end failed: drawOK=%v endOK=%v", ok, endOK)
	}
	nonZero := 0
	for i := 3; i < len(canvas.bits); i += 4 {
		if canvas.bits[i] > 0 {
			nonZero++
		}
	}
	if nonZero < 40 {
		t.Fatalf("expected rendered text pixels with non-zero alpha, got %d", nonZero)
	}
}

func TestCachedBaseFrameMatchesFullRenderAcrossBreathLevels(t *testing.T) {
	screenDC, _, _ := procGetDC.Call(0)
	if screenDC == 0 {
		t.Skip("no desktop DC available")
	}
	defer procReleaseDC.Call(0, screenDC)

	st := State{
		VMKey:         "builtin.guest.macos:cache-test",
		Locale:        "zh-CN",
		Title:         "macOS 自动装机助手",
		StepBadge:     "当前步骤",
		StepText:      "步骤 2 · 安装系统",
		StatusLine:    "正在写入 macOS 系统文件",
		CanPause:      true,
		PauseLabel:    "暂停",
		StopLabel:     "停止",
		CollapseLabel: "收起",
		InputLocked:   true,
	}
	layout := computeIslandLayout(st, 96, 1280, 120, 1, 1)
	fonts := getIslandFonts(96, scriptForState(st))

	var dw dwriteEngine
	defer dw.release()
	var fullCanvas, cachedCanvas, scratch dibSurface
	var baseCache islandBaseCache
	defer fullCanvas.release()
	defer cachedCanvas.release()
	defer scratch.release()
	defer baseCache.release()

	for _, breath := range []float64{0.15, 0.85} {
		params := renderParams{
			state:       st,
			layout:      layout,
			statusLines: []string{st.StatusLine},
			fonts:       fonts,
			dw:          &dw,
			breath:      breath,
		}
		if !renderIslandFrame(&fullCanvas, &scratch, screenDC, params) {
			t.Fatalf("full render failed at breath=%v", breath)
		}
		cachedParams := params
		cachedParams.baseCache = &baseCache
		if !renderIslandFrame(&cachedCanvas, &scratch, screenDC, cachedParams) {
			t.Fatalf("cached render failed at breath=%v", breath)
		}
		if !baseCache.valid {
			t.Fatal("expected baseCache to remain valid")
		}
		if string(fullCanvas.bits) != string(cachedCanvas.bits) {
			t.Fatalf("cached render diverged from full render at breath=%v", breath)
		}
	}
}
