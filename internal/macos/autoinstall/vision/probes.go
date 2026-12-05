package vision

import (
	"image"
	"math"
	"regexp"
	"sort"
	"strings"

	"github.com/Nwflower/reims-go/internal/macos/autoinstall/ocr"
)

// ButtonBox represents a detected macOS accent primary button (e.g. blue Continue/Agree).
type ButtonBox struct {
	Rect    image.Rectangle
	Center  image.Point
	Enabled bool
	Text    string
}

func isAccentBlue(r, g, b uint8) bool {
	// Covers macOS Big Sur–Tahoe accent blue (#007AFF / #0A84FF / Liquid Glass translucent blue).
	return int(b) >= 150 && int(b)-int(r) >= 65 && int(b)-int(g) >= 20 && int(r) <= 135
}

// DetectAccentButtons scans roi for connected accent-blue macOS primary buttons.
func DetectAccentButtons(img image.Image, roi image.Rectangle) []ButtonBox {
	sub := Crop(img, roi)
	w, h := sub.Bounds().Dx(), sub.Bounds().Dy()
	if w < 24 || h < 14 {
		return nil
	}
	mask := make([]bool, w*h)
	for y := 0; y < h; y++ {
		row := sub.Pix[y*sub.Stride:]
		for x := 0; x < w; x++ {
			off := x * 4
			if isAccentBlue(row[off], row[off+1], row[off+2]) {
				mask[y*w+x] = true
			}
		}
	}
	visited := make([]bool, w*h)
	queue := make([]int, 0, 256)
	var out []ButtonBox

	for y := 0; y < h; y += 2 {
		for x := 0; x < w; x += 2 {
			idx := y*w + x
			if !mask[idx] || visited[idx] {
				continue
			}
			minX, maxX, minY, maxY := x, x, y, y
			count := 0
			queue = queue[:0]
			queue = append(queue, idx)
			visited[idx] = true
			for head := 0; head < len(queue); head++ {
				cur := queue[head]
				cx, cy := cur%w, cur/w
				count++
				if cx < minX {
					minX = cx
				}
				if cx > maxX {
					maxX = cx
				}
				if cy < minY {
					minY = cy
				}
				if cy > maxY {
					maxY = cy
				}
				for _, d := range [4][2]int{{2, 0}, {-2, 0}, {0, 2}, {0, -2}} {
					nx, ny := cx+d[0], cy+d[1]
					if nx >= 0 && nx < w && ny >= 0 && ny < h {
						nidx := ny*w + nx
						if mask[nidx] && !visited[nidx] {
							visited[nidx] = true
							queue = append(queue, nidx)
						}
					}
				}
			}
			bw, bh := maxX-minX+2, maxY-minY+2
			// Filter to realistic button dimensions (width 40..440, height 18..96, solid fill ratio >= 0.35).
			if bw < 40 || bw > 440 || bh < 18 || bh > 96 {
				continue
			}
			area := float64(bw * bh)
			fillRatio := float64(count*4) / area
			if fillRatio < 0.35 {
				continue
			}
			rect := image.Rect(roi.Min.X+minX, roi.Min.Y+minY, roi.Min.X+maxX+2, roi.Min.Y+maxY+2).Intersect(roi)
			if rect.Empty() {
				continue
			}
			out = append(out, ButtonBox{
				Rect:    rect,
				Center:  image.Pt((rect.Min.X+rect.Max.X)/2, (rect.Min.Y+rect.Max.Y)/2),
				Enabled: true,
			})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Center.Y != out[j].Center.Y {
			return out[i].Center.Y < out[j].Center.Y
		}
		return out[i].Center.X < out[j].Center.X
	})
	return out
}

// ProbeCheckboxState inspects the small checkbox square immediately left of a
// label's bounding rect and determines checked/unchecked from accent-blue fill.
func ProbeCheckboxState(img image.Image, labelRect image.Rectangle) (checked bool, blueRatio float64, clickPt image.Point) {
	cy := (labelRect.Min.Y + labelRect.Max.Y) / 2
	box := image.Rect(labelRect.Min.X-30, cy-11, labelRect.Min.X-6, cy+11).Intersect(img.Bounds())
	clickPt = image.Pt(max(0, labelRect.Min.X-18), cy)
	if box.Empty() {
		return false, 0, clickPt
	}
	total, blue := 0, 0
	for y := box.Min.Y; y < box.Max.Y; y++ {
		for x := box.Min.X; x < box.Max.X; x++ {
			r, g, b, _ := img.At(x, y).RGBA()
			total++
			if isAccentBlue(uint8(r>>8), uint8(g>>8), uint8(b>>8)) {
				blue++
			}
		}
	}
	if total == 0 {
		return false, 0, clickPt
	}
	ratio := float64(blue) / float64(total)
	return ratio >= 0.14, ratio, clickPt
}

func pixelLuma(img image.Image, x, y int) (luma int, blue bool) {
	r, g, b, _ := img.At(x, y).RGBA()
	r8, g8, b8 := uint8(r>>8), uint8(g>>8), uint8(b>>8)
	return (299*int(r8) + 587*int(g8) + 114*int(b8)) / 1000, isAccentBlue(r8, g8, b8)
}

// DetectInputFieldNearLabel locates a clickable center inside the input field
// immediately to the right of a form field label. It returns ok=false when no
// visual input-field evidence (interior/background luminance contrast, box
// border edges, or accent-blue focus ring) exists, preventing blind clicks or
// password injection onto uniform window backgrounds.
func DetectInputFieldNearLabel(img image.Image, labelRect image.Rectangle) (image.Point, image.Rectangle, bool) {
	if img == nil || labelRect.Empty() {
		return image.Point{}, image.Rectangle{}, false
	}
	bounds := img.Bounds()
	cy := (labelRect.Min.Y + labelRect.Max.Y) / 2
	// macOS account creation forms lay out labels on the left and fields ~16-260px to the right.
	rightProbe := image.Rect(labelRect.Max.X+16, cy-14, min(bounds.Max.X, labelRect.Max.X+260), cy+14).Intersect(bounds)
	if rightProbe.Empty() || rightProbe.Dx() < 40 || rightProbe.Dy() < 12 {
		return image.Point{}, image.Rectangle{}, false
	}

	// 1. Sample interior band around label midline and detect accent focus ring.
	innerMinY := max(rightProbe.Min.Y, cy-4)
	innerMaxY := min(rightProbe.Max.Y, cy+5)
	var innerSum, innerTotal, blueCount int
	for y := innerMinY; y < innerMaxY; y += 2 {
		for x := rightProbe.Min.X; x < rightProbe.Max.X; x += 2 {
			l, isBlue := pixelLuma(img, x, y)
			innerSum += l
			innerTotal++
			if isBlue {
				blueCount++
			}
		}
	}
	if innerTotal == 0 {
		return image.Point{}, image.Rectangle{}, false
	}
	innerMean := innerSum / innerTotal

	// 2. Sample surrounding strips immediately above and below rightProbe as background reference.
	var bgSum, bgTotal int
	for _, band := range [][2]int{{cy - 22, cy - 16}, {cy + 16, cy + 22}} {
		y0 := max(bounds.Min.Y, band[0])
		y1 := min(bounds.Max.Y, band[1])
		for y := y0; y < y1; y += 2 {
			for x := rightProbe.Min.X; x < rightProbe.Max.X; x += 4 {
				l, isBlue := pixelLuma(img, x, y)
				bgSum += l
				bgTotal++
				if isBlue {
					blueCount++
				}
			}
		}
	}

	// 3. Measure vertical border transitions across columns (captures input-box
	//    top/bottom borders in both light and dark modes).
	scanMinY := max(bounds.Min.Y, cy-16)
	scanMaxY := min(bounds.Max.Y, cy+17)
	var edgeCols, totalCols int
	for x := rightProbe.Min.X; x < rightProbe.Max.X; x += 4 {
		minL, maxL := 255, 0
		for y := scanMinY; y < scanMaxY; y++ {
			l, isBlue := pixelLuma(img, x, y)
			if l < minL {
				minL = l
			}
			if l > maxL {
				maxL = l
			}
			if isBlue {
				blueCount++
			}
		}
		totalCols++
		if maxL-minL >= 12 {
			edgeCols++
		}
	}

	hasContrast := bgTotal > 0 && absInt(innerMean-(bgSum/bgTotal)) >= 10
	hasBorder := totalCols > 0 && float64(edgeCols)/float64(totalCols) >= 0.35
	hasFocusRing := blueCount >= 8
	if !hasContrast && !hasBorder && !hasFocusRing {
		return image.Point{}, image.Rectangle{}, false
	}
	return image.Pt((rightProbe.Min.X+rightProbe.Max.X)/2, cy), rightProbe, true
}

// DetectCircularButton looks for the centered circular next-arrow button on the
// macOS "hello" welcome screen.
func DetectCircularButton(img image.Image, roi image.Rectangle) (image.Point, bool) {
	sub := Crop(img, roi)
	w, h := sub.Bounds().Dx(), sub.Bounds().Dy()
	if w < 40 || h < 40 {
		return image.Point{}, false
	}
	// Sample horizontal center band for bright/accent circular button.
	cx := w / 2
	minX, maxX := max(0, cx-60), min(w, cx+60)
	var sumX, sumY, hits int
	for y := 0; y < h; y++ {
		row := sub.Pix[y*sub.Stride:]
		for x := minX; x < maxX; x++ {
			off := x * 4
			r, g, b := row[off], row[off+1], row[off+2]
			luma := (299*int(r) + 587*int(g) + 114*int(b)) / 1000
			if isAccentBlue(r, g, b) || luma >= 210 {
				sumX += x
				sumY += y
				hits++
			}
		}
	}
	if hits < 150 || hits > (maxX-minX)*h*6/10 {
		return image.Point{}, false
	}
	return image.Pt(roi.Min.X+sumX/hits, roi.Min.Y+sumY/hits), true
}

// DetectAppleProgress identifies the black boot/install screen featuring the
// centered white Apple logo and horizontal progress bar underneath (>85% dark).
func DetectAppleProgress(img image.Image) bool {
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if w < 160 || h < 90 {
		return false
	}
	dark, total := 0, 0
	centerBright, centerTotal := 0, 0
	barBright, barTotal := 0, 0

	stepX := max(1, w/160)
	stepY := max(1, h/90)
	for y := 0; y < h; y += stepY {
		for x := 0; x < w; x += stepX {
			r, g, bl, _ := img.At(b.Min.X+x, b.Min.Y+y).RGBA()
			l := (299*int(r>>8) + 587*int(g>>8) + 114*int(bl>>8)) / 1000
			total++
			if l < 36 {
				dark++
			}
			fx := float64(x) / float64(w)
			fy := float64(y) / float64(h)
			if fx >= 0.42 && fx <= 0.58 && fy >= 0.30 && fy <= 0.56 {
				centerTotal++
				if l > 180 {
					centerBright++
				}
			}
			if fx >= 0.32 && fx <= 0.68 && fy >= 0.58 && fy <= 0.72 {
				barTotal++
				if l > 110 {
					barBright++
				}
			}
		}
	}
	if total == 0 || centerTotal == 0 || barTotal == 0 {
		return false
	}
	darkRatio := float64(dark) / float64(total)
	logoRatio := float64(centerBright) / float64(centerTotal)
	barRatio := float64(barBright) / float64(barTotal)
	return darkRatio >= 0.85 && logoRatio >= 0.04 && logoRatio <= 0.65 && barRatio >= 0.015 && barRatio <= 0.35
}

// FrameDiffRatio computes normalized mean pixel difference on a 160x90 grayscale
// grid between two frames (returning 0..1; cursor blink stays < 0.002).
func FrameDiffRatio(a, b image.Image) float64 {
	if a == nil || b == nil {
		return 1.0
	}
	ga := downsampleGray(a, 160, 90)
	gb := downsampleGray(b, 160, 90)
	var diffSum float64
	for i := range ga {
		d := math.Abs(float64(ga[i]) - float64(gb[i]))
		if d > 8 { // ignore subtle quantization/cursor flicker
			diffSum += d / 255.0
		}
	}
	return diffSum / float64(len(ga))
}

func downsampleGray(img image.Image, dw, dh int) []uint8 {
	b := img.Bounds()
	sw, sh := b.Dx(), b.Dy()
	out := make([]uint8, dw*dh)
	if sw <= 0 || sh <= 0 {
		return out
	}
	for y := 0; y < dh; y++ {
		sy := b.Min.Y + y*sh/dh
		for x := 0; x < dw; x++ {
			sx := b.Min.X + x*sw/dw
			r, g, bl, _ := img.At(sx, sy).RGBA()
			out[y*dw+x] = uint8((299*int(r>>8) + 587*int(g>>8) + 114*int(bl>>8)) / 1000)
		}
	}
	return out
}

// DetectMaskDotsDelta checks whether pixels inside a password field changed
// after calling host/console.typeSecret (confirming bullet dots appeared without
// ever running OCR on the password box).
func DetectMaskDotsDelta(before, after image.Image, fieldRect image.Rectangle) bool {
	if before == nil || after == nil || fieldRect.Empty() {
		return false
	}
	clamped := fieldRect.Intersect(before.Bounds()).Intersect(after.Bounds())
	if clamped.Empty() {
		return false
	}
	changed := 0
	for y := clamped.Min.Y; y < clamped.Max.Y; y++ {
		for x := clamped.Min.X; x < clamped.Max.X; x++ {
			r1, g1, b1, _ := before.At(x, y).RGBA()
			r2, g2, b2, _ := after.At(x, y).RGBA()
			diff := absInt(int(r1>>8)-int(r2>>8)) + absInt(int(g1>>8)-int(g2>>8)) + absInt(int(b1>>8)-int(b2>>8))
			if diff > 45 {
				changed++
			}
		}
	}
	return changed >= 12
}

var reMenuClock = regexp.MustCompile(`(?:[01]?\d|2[0-3])\s*[:：]\s*[0-5]\d`)

// DetectDesktopReady evaluates the multi-signal desktop readiness criterion:
// menu_bar shows Finder/访达 + at least 2 standard menu verbs + clock text,
// and no Setup Assistant or Keyboard Setup Assistant modal is open.
func DetectDesktopReady(menuBarLines []ocr.Line, centerText string) bool {
	var parts []string
	for _, ln := range menuBarLines {
		parts = append(parts, ln.Text)
	}
	rawMenu := strings.Join(parts, " ")
	compactMenu := strings.ToLower(strings.ReplaceAll(rawMenu, " ", ""))

	hasFinder := strings.Contains(compactMenu, "finder") || strings.Contains(compactMenu, "访达") || strings.Contains(compactMenu, "訪達")
	if !hasFinder {
		return false
	}
	verbs := [][]string{
		{"file", "文件", "檔案", "ファイル"},
		{"edit", "编辑", "編輯", "編集"},
		{"view", "显示", "顯示", "表示"},
		{"go", "前往", "移動"},
		{"window", "窗口", "視窗", "ウインドウ"},
		{"help", "帮助", "輔助說明", "ヘルプ"},
	}
	matchedVerbs := 0
	for _, group := range verbs {
		for _, token := range group {
			if strings.Contains(compactMenu, token) {
				matchedVerbs++
				break
			}
		}
	}
	if matchedVerbs < 2 {
		return false
	}
	if !reMenuClock.MatchString(rawMenu) {
		return false
	}
	compactCenter := strings.ToLower(strings.ReplaceAll(centerText, " ", ""))
	blockers := []string{
		"setupassistant", "keyboardsetupassistant", "键盘设置助理", "鍵盤設定輔助程式", "キーボード設定アシスタント",
		"选择国家", "selectyourcountry", "createacomputeraccount", "创建电脑账户", "创建mac账户", "filevault", "termsandconditions",
	}
	for _, b := range blockers {
		if strings.Contains(compactCenter, b) {
			return false
		}
	}
	return true
}

func absInt(v int) int {
	if v < 0 {
		return -v
	}
	return v
}
