//go:build windows

package installguide

import (
	"syscall"
	"unsafe"

	"github.com/Nwflower/reims-go/pkg/winui"
)

var btnSubclassProc uintptr

func init() {
	btnSubclassProc = syscall.NewCallback(func(hwnd, msg, wp, lp, id, ref uintptr) uintptr {
		switch msg {
		case 0x0014: // WM_ERASEBKGND: owner-drawn buttons paint 100% of their area; suppress white flash.
			return 1
		case 0x0200: // WM_MOUSEMOVE
			if _, alreadyHovered := hoveredControls.LoadOrStore(hwnd, struct{}{}); !alreadyHovered {
				tme := trackMouseStruct{size: uint32(unsafe.Sizeof(trackMouseStruct{})), flags: 2, hwndTrack: hwnd} // TME_LEAVE
				trackMouseEvent.Call(uintptr(unsafe.Pointer(&tme)))
				invalidateRect.Call(hwnd, 0, 0)
			}
		case 0x02a3: // WM_MOUSELEAVE
			if _, wasHovered := hoveredControls.LoadAndDelete(hwnd); wasHovered {
				invalidateRect.Call(hwnd, 0, 0)
			}
		case 0x0020: // WM_SETCURSOR: pointer cursor on all interactive buttons, matching Reims-Go.
			cur, _, _ := loadCursorW.Call(0, 32649) // IDC_HAND
			if cur != 0 {
				setCursor.Call(cur)
				return 1
			}
		case 0x0082: // WM_NCDESTROY
			hoveredControls.Delete(hwnd)
			removeSubclass.Call(hwnd, btnSubclassProc, id)
		}
		r, _, _ := defSubclassProc.Call(hwnd, msg, wp, lp)
		return r
	})
}

func stylePanel(hwnd, flags uintptr) {
	// Keep newly created dialogs at alpha=0 until synchronously painted so DWM
	// never shows an unpainted black/white frame during step transitions.
	setLayeredAttr.Call(hwnd, 0, 0, 2) // LWA_ALPHA

	meta := dialogMeta{
		dark:      flags&dialogDark != 0,
		compact:   flags&dialogCompact != 0,
		isConfirm: flags&dialogConfirm != 0,
		stageTone: tone((flags >> dialogToneShift) & 0xf),
		script:    scriptKind((flags >> dialogScriptShift) & 0xf),
	}
	pal := paletteFor(meta.dark)

	// Prefer Windows 11 DWM smooth rounded corners + native drop shadow + single 1px border.
	var darkMode int32
	if meta.dark {
		darkMode = 1
	}
	dwmSetWindowAttr.Call(hwnd, 20, uintptr(unsafe.Pointer(&darkMode)), unsafe.Sizeof(darkMode)) // DWMWA_USE_IMMERSIVE_DARK_MODE

	corner := uint32(2)                                                                                  // DWMWCP_ROUND (8 DIPs)
	hr, _, _ := dwmSetWindowAttr.Call(hwnd, 33, uintptr(unsafe.Pointer(&corner)), unsafe.Sizeof(corner)) // DWMWA_WINDOW_CORNER_PREFERENCE
	if hr == 0 {
		meta.dwm = true
		border := uint32(pal.cardBorder.colorref())
		dwmSetWindowAttr.Call(hwnd, 34, uintptr(unsafe.Pointer(&border)), unsafe.Sizeof(border)) // DWMWA_BORDER_COLOR
	}

	panelStatesMu.Lock()
	panelStates[hwnd] = &panelState{meta: meta, dpi: windowDPI(hwnd)}
	panelStatesMu.Unlock()

	layoutPanel(hwnd)
	if !meta.dwm {
		roundPanel(hwnd)
	}

	for _, id := range []uintptr{idFold, idLeft, idRight, idExtra, idJump, idCancel} {
		if ctrl, _, _ := getDlgItem.Call(hwnd, id); ctrl != 0 {
			setWindowSubclass.Call(ctrl, btnSubclassProc, id, 0)
		}
	}
}

func controlText(ctrl uintptr) string {
	if ctrl == 0 {
		return ""
	}
	var buf [512]uint16
	n, _, _ := getWindowTextW.Call(ctrl, uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)))
	if n == 0 {
		return ""
	}
	return syscall.UTF16ToString(buf[:n])
}

func measureLineWidth(dc, font uintptr, text string) int32 {
	return winui.MeasureTextWidth(dc, font, text)
}

// wrapLines splits text into visual lines fitting within maxW pixels using GDI
// font metrics, respecting Latin word boundaries and CJK punctuation rules.
func wrapLines(dc, font uintptr, text string, maxW int32, maxLines int) []string {
	return winui.WrapLines(dc, font, text, maxW, winui.WrapOptions{
		MaxLines:               maxLines,
		Ellipsis:               "…",
		AvoidOpeningPunctAtEnd: true,
	})
}

func moveControl(ctrl uintptr, x, y, w, h int32) {
	if ctrl == 0 {
		return
	}
	// SWP_NOZORDER | SWP_NOACTIVATE
	setWindowPos.Call(ctrl, 0, uintptr(x), uintptr(y), uintptr(w), uintptr(h), 0x14)
}

func setCtrlFont(ctrl, font uintptr) {
	if ctrl != 0 && font != 0 {
		sendMessage.Call(ctrl, 0x0030, font, 0) // WM_SETFONT
	}
}

// layoutPanel computes exact DPI-scaled pixel geometry for every control on
// Reims-Go's 4px spacing grid (--sp-1..--sp-4, 31px .btn, 20px .badge, 32px .cmd-line).
func layoutPanel(hwnd uintptr) {
	st := getPanelState(hwnd)
	if st == nil {
		return
	}
	dpi := windowDPI(hwnd)
	st.dpi = dpi
	st.dividerY = 0
	st.extraStacked = false
	st.buttonsStacked = false
	st.titleLines = nil
	st.bodyLines = nil

	fonts := getFonts(dpi, st.meta.script)
	dc, _, _ := getDC.Call(hwnd)
	if dc == 0 {
		return
	}
	defer releaseDC.Call(hwnd, dc)

	if st.meta.compact {
		fold, _, _ := getDlgItem.Call(hwnd, idFold)
		setCtrlFont(fold, fonts.btn)
		textW := measureLineWidth(dc, fonts.btn, controlText(fold))
		w := dp(dpi, 11) + dp(dpi, 7) + dp(dpi, 7) + textW + dp(dpi, 12)
		h := dp(dpi, 32)
		moveControl(fold, 0, 0, w, h)
		setWindowPos.Call(hwnd, 0, 0, 0, uintptr(w), uintptr(h), 0x16) // SWP_NOMOVE | SWP_NOZORDER | SWP_NOACTIVATE
		return
	}

	cardW := dp(dpi, 340)
	if !st.meta.script.isCJK() {
		cardW = dp(dpi, 376)
	}
	maxCardW := dp(dpi, 480)
	padX := dp(dpi, 16)

	stageCtrl, _, _ := getDlgItem.Call(hwnd, idStage)
	foldCtrl, _, _ := getDlgItem.Call(hwnd, idFold)
	titleCtrl, _, _ := getDlgItem.Call(hwnd, idTitle)
	bodyCtrl, _, _ := getDlgItem.Call(hwnd, idBody)
	codeCtrl, _, _ := getDlgItem.Call(hwnd, idCode)
	hintCtrl, _, _ := getDlgItem.Call(hwnd, idInputHint)
	leftCtrl, _, _ := getDlgItem.Call(hwnd, idLeft)
	extraCtrl, _, _ := getDlgItem.Call(hwnd, idExtra)
	rightCtrl, _, _ := getDlgItem.Call(hwnd, idRight)
	cancelCtrl, _, _ := getDlgItem.Call(hwnd, idCancel)
	jumpCtrl, _, _ := getDlgItem.Call(hwnd, idJump)

	// Adaptively widen cardW up to maxCardW when single-line controls (footer strip,
	// input hint, or primary/secondary buttons) experience long-locale text expansion.
	if jumpCtrl != 0 {
		needW := measureLineWidth(dc, fonts.smallMed, controlText(jumpCtrl)) + dp(dpi, 24) + dp(dpi, 16)
		if needW > cardW {
			cardW = min(maxCardW, needW)
		}
	}
	if hintCtrl != 0 {
		needW := measureLineWidth(dc, fonts.small, controlText(hintCtrl)) + padX*2
		if needW > cardW {
			cardW = min(maxCardW, needW)
		}
	}
	if rightCtrl != 0 {
		rw := measureLineWidth(dc, fonts.btnBold, controlText(rightCtrl)) + dp(dpi, 26) + padX*2
		if rw > cardW {
			cardW = min(maxCardW, rw)
		}
	}
	if leftCtrl != 0 {
		lw := measureLineWidth(dc, fonts.btn, controlText(leftCtrl)) + dp(dpi, 26) + padX*2
		if lw > cardW {
			cardW = min(maxCardW, lw)
		}
	}

	innerW := cardW - padX*2
	y := dp(dpi, 14)

	if stageCtrl != 0 || foldCtrl != 0 {
		rowH := dp(dpi, 22)
		maxStageW := innerW
		if foldCtrl != 0 {
			setCtrlFont(foldCtrl, fonts.smallMed)
			foldPadX := dp(dpi, 8)
			foldW := measureLineWidth(dc, fonts.smallMed, controlText(foldCtrl)) + foldPadX*2
			foldH := dp(dpi, 24)
			foldX := cardW - padX - foldW + foldPadX
			foldY := y + (rowH-foldH)/2
			moveControl(foldCtrl, foldX, foldY, foldW, foldH)
			maxStageW = max(dp(dpi, 40), (foldX-dp(dpi, 8))-padX)
		}
		if stageCtrl != 0 {
			setCtrlFont(stageCtrl, fonts.badge)
			pillPadX := dp(dpi, 8)
			pillH := dp(dpi, 20)
			pillW := min(maxStageW, measureLineWidth(dc, fonts.badge, controlText(stageCtrl))+pillPadX*2)
			moveControl(stageCtrl, padX, y+(rowH-pillH)/2, pillW, pillH)
		}
		y += rowH + dp(dpi, 10)
	}

	if titleCtrl != 0 {
		setCtrlFont(titleCtrl, fonts.title)
		tLineH := dp(dpi, 22)
		tLines := wrapLines(dc, fonts.title, controlText(titleCtrl), innerW, 3)
		st.titleLines = tLines
		st.titleLineH = tLineH
		titleH := max(tLineH, int32(len(tLines))*tLineH)
		moveControl(titleCtrl, padX, y, innerW, titleH)
		y += titleH + dp(dpi, 4)
	}

	if bodyCtrl != 0 {
		setCtrlFont(bodyCtrl, fonts.body)
		lineH := dp(dpi, 20)
		lines := wrapLines(dc, fonts.body, controlText(bodyCtrl), innerW, 8)
		st.bodyLines = lines
		st.bodyLineH = lineH
		bodyH := max(lineH, int32(len(lines))*lineH)
		moveControl(bodyCtrl, padX, y, innerW, bodyH)
		y += bodyH
	}

	if codeCtrl != 0 {
		setCtrlFont(codeCtrl, fonts.code)
		y += dp(dpi, 12)
		codeH := dp(dpi, 32)
		moveControl(codeCtrl, padX, y, innerW, codeH)
		y += codeH
	}

	if hintCtrl != 0 {
		setCtrlFont(hintCtrl, fonts.small)
		y += dp(dpi, 8)
		hintH := dp(dpi, 18)
		moveControl(hintCtrl, padX, y, innerW, hintH)
		y += hintH
	}

	if leftCtrl != 0 || extraCtrl != 0 || rightCtrl != 0 {
		btnH := dp(dpi, 31)
		btnPadX := dp(dpi, 13)
		ghostPadX := dp(dpi, 10)
		gap := dp(dpi, 8)

		var leftW, rightW, extraW int32
		if leftCtrl != 0 {
			setCtrlFont(leftCtrl, fonts.btn)
			leftW = min(innerW, max(dp(dpi, 60), measureLineWidth(dc, fonts.btn, controlText(leftCtrl))+btnPadX*2))
		}
		if rightCtrl != 0 {
			setCtrlFont(rightCtrl, fonts.btnBold)
			rightW = min(innerW, max(dp(dpi, 64), measureLineWidth(dc, fonts.btnBold, controlText(rightCtrl))+btnPadX*2))
		}
		if extraCtrl != 0 {
			setCtrlFont(extraCtrl, fonts.btn)
			extraW = measureLineWidth(dc, fonts.btn, controlText(extraCtrl)) + ghostPadX*2
		}

		needInline := rightW
		if leftCtrl != 0 {
			needInline += leftW + dp(dpi, 12)
		}
		if extraCtrl != 0 {
			needInline += extraW + gap
		}
		if cancelCtrl != 0 {
			setCtrlFont(cancelCtrl, fonts.btn)
			cancelW := min(innerW, max(dp(dpi, 60), measureLineWidth(dc, fonts.btn, controlText(cancelCtrl))+btnPadX*2))
			y += dp(dpi, 16)
			if leftW+rightW+cancelW+gap*2 <= innerW {
				x := cardW - padX - cancelW
				moveControl(cancelCtrl, x, y, cancelW, btnH)
				x -= gap + rightW
				moveControl(rightCtrl, x, y, rightW, btnH)
				moveControl(leftCtrl, x-gap-leftW, y, leftW, btnH)
				y += btnH
			} else {
				for _, ctrl := range []uintptr{leftCtrl, rightCtrl, cancelCtrl} {
					moveControl(ctrl, padX, y, innerW, btnH)
					y += btnH + gap
				}
				y -= gap
			}
			setWindowPos.Call(hwnd, 0, 0, 0, uintptr(cardW), uintptr(y+dp(dpi, 16)), 0x16)
			return
		}
		if extraCtrl != 0 && needInline > innerW {
			st.extraStacked = true
			setCtrlFont(extraCtrl, fonts.smallMed)
			stackPadX := dp(dpi, 8)
			stackW := min(innerW+stackPadX*2, measureLineWidth(dc, fonts.smallMed, controlText(extraCtrl))+stackPadX*2)
			stackH := dp(dpi, 26)
			y += dp(dpi, 10)
			moveControl(extraCtrl, padX-stackPadX, y, stackW, stackH)
			y += stackH + dp(dpi, 10)
		} else {
			y += dp(dpi, 16)
		}

		// Stack primary & secondary buttons vertically if both together exceed innerW.
		if leftCtrl != 0 && rightCtrl != 0 && leftW+rightW+gap > innerW {
			st.buttonsStacked = true
			moveControl(rightCtrl, padX, y, innerW, btnH)
			y += btnH + gap
			moveControl(leftCtrl, padX, y, innerW, btnH)
			y += btnH
		} else {
			rightX := cardW - padX - rightW
			if rightCtrl != 0 {
				moveControl(rightCtrl, rightX, y, rightW, btnH)
			}
			if st.meta.isConfirm {
				if leftCtrl != 0 {
					moveControl(leftCtrl, rightX-gap-leftW, y, leftW, btnH)
				}
			} else {
				if leftCtrl != 0 {
					if rightCtrl == 0 {
						moveControl(leftCtrl, cardW-padX-leftW, y, leftW, btnH)
					} else {
						moveControl(leftCtrl, padX, y, leftW, btnH)
					}
				}
				if extraCtrl != 0 && !st.extraStacked {
					if leftCtrl != 0 {
						moveControl(extraCtrl, rightX-gap-extraW, y, extraW, btnH)
					} else {
						moveControl(extraCtrl, padX-ghostPadX, y, extraW, btnH)
					}
				}
			}
			if leftCtrl != 0 || rightCtrl != 0 || (extraCtrl != 0 && !st.extraStacked) {
				y += btnH
			}
		}
	}

	if jumpCtrl != 0 {
		setCtrlFont(jumpCtrl, fonts.smallMed)
		y += dp(dpi, 14)
		st.dividerY = y
		y++ // 1px hairline divider
		stripPadX := dp(dpi, 8)
		stripPadY := dp(dpi, 4)
		jumpH := dp(dpi, 30)
		moveControl(jumpCtrl, stripPadX, y+stripPadY, cardW-stripPadX*2, jumpH)
		y += jumpH + stripPadY*2
	} else {
		y += dp(dpi, 16)
	}

	// SWP_NOMOVE | SWP_NOZORDER | SWP_NOACTIVATE
	setWindowPos.Call(hwnd, 0, 0, 0, uintptr(cardW), uintptr(y), 0x16)
}

// revealPanel synchronously repaints the dialog and every child control before
// setting panelAlpha, guaranteeing the first visible DWM frame is complete.
func revealPanel(hwnd uintptr) {
	// RDW_INVALIDATE | RDW_ERASE | RDW_ALLCHILDREN | RDW_UPDATENOW | RDW_FRAME
	redrawWindow.Call(hwnd, 0, 0, 0x0585)
	gdiFlush.Call()
	setLayeredAttr.Call(hwnd, 0, panelAlpha, 2) // LWA_ALPHA
}

func roundPanel(hwnd uintptr) {
	st := getPanelState(hwnd)
	if st == nil || st.meta.dwm {
		return
	}
	var r rect
	getClientRect.Call(hwnd, uintptr(unsafe.Pointer(&r)))
	if r.right <= 0 || r.bottom <= 0 {
		return
	}
	diameter := uintptr(dp(st.dpi, 8) * 2)
	region, _, _ := createRoundRectRgn.Call(0, 0, uintptr(r.right+1), uintptr(r.bottom+1), diameter, diameter)
	if region != 0 {
		if ok, _, _ := setWindowRgn.Call(hwnd, region, 1); ok == 0 {
			deleteGDI.Call(region)
		}
	}
}

func panelBrush(hwnd, dc uintptr) uintptr {
	pal := paletteFor(getDialogMeta(hwnd).dark)
	textColor.Call(dc, pal.text2.colorref())
	bkMode.Call(dc, 1) // TRANSPARENT
	brushColor.Call(dc, pal.surface.colorref())
	brush, _, _ := stockObject.Call(18) // DC_BRUSH
	return brush
}
