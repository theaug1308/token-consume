//go:build native && !cli

package main

import (
	"fmt"
	"strings"
	"syscall"
	"unsafe"
)

var (
	paintUser     = syscall.NewLazyDLL("user32.dll")
	paintGDI      = syscall.NewLazyDLL("gdi32.dll")
	beginPaint    = paintUser.NewProc("BeginPaint")
	endPaint      = paintUser.NewProc("EndPaint")
	fillRect      = paintUser.NewProc("FillRect")
	drawText      = paintUser.NewProc("DrawTextW")
	createBrush   = paintGDI.NewProc("CreateSolidBrush")
	selectObject  = paintGDI.NewProc("SelectObject")
	setTextColor  = paintGDI.NewProc("SetTextColor")
	setBkMode     = paintGDI.NewProc("SetBkMode")
	setBkColor    = paintGDI.NewProc("SetBkColor")
	drawFocusRect = paintUser.NewProc("DrawFocusRect")
)

const (
	cCanvas  = 0xF3F6F8
	cWhite   = 0xFFFFFF
	cInk     = 0x1C303D
	cMuted   = 0x526775
	cLine    = 0xDCE4E9
	cField   = 0xF6F8FA
	cAccent  = 0x176879
	cSuccess = 0x226A51
	cError   = 0xA63E3E
)

// GDI expects COLORREF (BGR), while the design tokens use ordinary RGB hex.
func rgb(value int) uintptr {
	return uintptr((value&255)<<16 | value&0xFF00 | (value>>16)&255)
}

type paintStruct struct {
	dc                 uintptr
	erase              int32
	rect               winRect
	restore, incUpdate int32
	reserved           [32]byte
}

type nativePainter struct {
	hwnd, white, field, canvas, hover                                 uintptr
	noteColor                                                         int
	body, label, small, bold, title, metric, metricSmall, mono, brand uintptr
	fonts                                                             []uintptr
	dpi                                                               int
}

func newNativePainter(hwnd uintptr) *nativePainter {
	white, _, _ := createBrush.Call(rgb(cWhite))
	field, _, _ := createBrush.Call(rgb(cField))
	canvas, _, _ := createBrush.Call(rgb(cCanvas))
	p := &nativePainter{hwnd: hwnd, white: white, field: field, canvas: canvas, noteColor: cMuted}
	p.setDPI(96)
	return p
}

func (p *nativePainter) setDPI(dpi int) {
	p.dpi = dpi
	old := p.fonts
	p.fonts = nil
	font := func(points float64, weight int, family string) uintptr {
		h := nativeFont(points, dpi, weight, family)
		p.fonts = append(p.fonts, h)
		return h
	}
	p.body = font(10.5, 400, "Segoe UI")
	p.label = font(10, 400, "Segoe UI")
	p.small = font(9, 400, "Segoe UI")
	p.bold = font(10.5, 600, "Segoe UI")
	p.title = font(22, 600, "Segoe UI")
	p.metric = font(39, 500, "Bahnschrift")
	p.metricSmall = font(29, 500, "Bahnschrift")
	p.brand = font(18, 600, "Segoe UI")
	p.mono = font(10, 400, "Consolas")
	// All controls receive their replacement fonts in the same UI-thread resize.
	for _, f := range old {
		nativeDeleteObject(f)
	}
}

func (p *nativePainter) close() {
	for _, f := range p.fonts {
		nativeDeleteObject(f)
	}
	nativeDeleteObject(p.white)
	nativeDeleteObject(p.field)
	nativeDeleteObject(p.canvas)
}

func (p *nativePainter) controlColor(msg uint32, dc, hwnd uintptr) (uintptr, bool) {
	switch msg {
	case 0x0133, 0x0138, 0x0135, 0x0134: // edit, static, button, listbox
		color := cInk
		if enabled, _, _ := nativeUser.NewProc("IsWindowEnabled").Call(hwnd); enabled == 0 {
			color = 0x6F818D
		}
		setTextColor.Call(dc, rgb(color))
		id, _, _ := nativeUser.NewProc("GetDlgCtrlID").Call(hwnd)
		if id == idNote {
			setTextColor.Call(dc, rgb(p.noteColor))
			setBkColor.Call(dc, rgb(cCanvas))
			return p.canvas, true
		}
		if id == idURL || id == idWorkers || id == idKeys {
			setBkColor.Call(dc, rgb(cField))
			return p.field, true
		}
		setBkColor.Call(dc, rgb(cWhite))
		return p.white, true
	}
	return 0, false
}

func paintBox(dc uintptr, r winRect, color int) {
	brush, _, _ := createBrush.Call(rgb(color))
	fillRect.Call(dc, uintptr(unsafe.Pointer(&r)), brush)
	nativeDeleteObject(brush)
}

func paintRound(dc uintptr, r winRect, radius, background, border int) {
	brush, _, _ := createBrush.Call(rgb(background))
	pen, _, _ := paintGDI.NewProc("CreatePen").Call(0, 1, rgb(border))
	oldBrush, _, _ := selectObject.Call(dc, brush)
	oldPen, _, _ := selectObject.Call(dc, pen)
	paintGDI.NewProc("RoundRect").Call(dc, uintptr(r.Left), uintptr(r.Top), uintptr(r.Right), uintptr(r.Bottom), uintptr(radius), uintptr(radius))
	selectObject.Call(dc, oldPen)
	selectObject.Call(dc, oldBrush)
	nativeDeleteObject(pen)
	nativeDeleteObject(brush)
}

func paintLine(dc uintptr, x, y, w, color int) {
	paintBox(dc, winRect{int32(x), int32(y), int32(x + w), int32(y + 1)}, color)
}

func paintDot(dc uintptr, x, y, size, color int) {
	brush, _, _ := createBrush.Call(rgb(color))
	oldBrush, _, _ := selectObject.Call(dc, brush)
	nullPen, _, _ := paintGDI.NewProc("GetStockObject").Call(8)
	oldPen, _, _ := selectObject.Call(dc, nullPen)
	paintGDI.NewProc("Ellipse").Call(dc, uintptr(x), uintptr(y), uintptr(x+size), uintptr(y+size))
	selectObject.Call(dc, oldPen)
	selectObject.Call(dc, oldBrush)
	nativeDeleteObject(brush)
}

func paintText(dc, font uintptr, x, y, w, h int, value string, color int, flags uint32) {
	if w <= 0 || h <= 0 {
		return
	}
	old, _, _ := selectObject.Call(dc, font)
	setBkMode.Call(dc, 1)
	setTextColor.Call(dc, rgb(color))
	r := winRect{int32(x), int32(y), int32(x + w), int32(y + h)}
	drawText.Call(dc, uintptr(unsafe.Pointer(nativeUTF16(value))), ^uintptr(0), uintptr(unsafe.Pointer(&r)), uintptr(flags|0x800)) // DT_NOPREFIX
	selectObject.Call(dc, old)
}

const lineText = 0x20 | 0x8000 // single line, end ellipsis

func nativeDuration(seconds float64) string {
	n := max(0, int(seconds))
	if n >= 3600 {
		return fmt.Sprintf("%02d:%02d:%02d", n/3600, n/60%60, n%60)
	}
	return fmt.Sprintf("%02d:%02d", n/60, n%60)
}

func nativeSessionStatus(s dashboardState) (string, int) {
	if s.Stopping {
		return "Đang dừng", 0x8A5D17
	}
	if s.Running {
		return "Đang chạy", cSuccess
	}
	if s.ID != "" {
		return "Đã kết thúc", cMuted
	}
	return "Sẵn sàng", cAccent
}

func (p *nativePainter) paint(a *nativeForm) {
	var ps paintStruct
	dc, _, _ := beginPaint.Call(p.hwnd, uintptr(unsafe.Pointer(&ps)))
	defer endPaint.Call(p.hwnd, uintptr(unsafe.Pointer(&ps)))
	ui, s := a.layout, a.state
	if dc == 0 || ui.Width <= 0 || ui.Height <= 0 {
		return
	}
	buffer, _, _ := paintGDI.NewProc("CreateCompatibleDC").Call(dc)
	bitmap, _, _ := paintGDI.NewProc("CreateCompatibleBitmap").Call(dc, uintptr(ui.Width), uintptr(ui.Height))
	if buffer == 0 || bitmap == 0 {
		if buffer != 0 {
			paintGDI.NewProc("DeleteDC").Call(buffer)
		}
		if bitmap != 0 {
			nativeDeleteObject(bitmap)
		}
		return
	}
	oldBitmap, _, _ := selectObject.Call(buffer, bitmap)
	defer func() {
		selectObject.Call(buffer, oldBitmap)
		nativeDeleteObject(bitmap)
		paintGDI.NewProc("DeleteDC").Call(buffer)
	}()
	u := ui.px
	text := func(x, y, w, h int, value string, font uintptr, color int) {
		paintText(buffer, font, x, y, w, h, value, color, lineText)
	}
	paintBox(buffer, winRect{0, 0, int32(ui.Width), int32(ui.Height)}, cCanvas)
	p.paintRail(buffer, a)
	paintRound(buffer, winRect{int32(ui.SidebarX), int32(ui.PanelY), int32(ui.SidebarX + ui.SidebarW), int32(ui.PanelY + ui.PanelH)}, u(12), cWhite, cLine)
	p.paintConfiguration(buffer, a)

	x, width := ui.TableX, ui.TableW
	my := func(y int) int {
		if ui.tiny() {
			if y >= 130 {
				return u(y - 36)
			}
			if y == 112 {
				return u(86)
			}
		}
		if ui.short() {
			return u(y - 20)
		}
		return u(y)
	}
	text(x, my(28), width-u(140), u(38), "Phiên chạy", p.title, cInk)
	text(x, my(76), width-u(130), u(22), "Theo dõi token và các team trong phiên.", p.body, cMuted)
	status, statusColor := nativeSessionStatus(s)
	statusX := x + width - u(130)
	paintRound(buffer, winRect{int32(statusX), int32(my(34)), int32(x + width), int32(my(65))}, u(10), cWhite, cLine)
	paintDot(buffer, statusX+u(12), my(46), u(7), statusColor)
	text(statusX+u(27), my(40), u(95), u(21), status, p.label, statusColor)
	paintText(buffer, p.label, statusX-u(20), my(77), u(150), u(20), nativeDuration(s.Stats.Elapsed), cMuted, lineText|2)
	paintLine(buffer, x, my(112), width, cLine)

	primaryW := width * 58 / 100
	text(x, my(135), primaryW, u(22), "Tổng token", p.bold, cMuted)
	counter := groupNumber(s.Stats.PromptTokens + s.Stats.CompletionTokens)
	counterFont := p.metric
	if len(counter) > 9 || (primaryW < u(330) && len(counter) > 7) {
		counterFont = p.metricSmall
	}
	if len(counter) > 13 {
		counterFont = p.title
	}
	text(x-u(2), my(156), primaryW-u(8), u(64), counter, counterFont, cInk)
	if ui.tiny() {
		text(x, u(183), primaryW, u(18), groupNumber(s.Stats.PromptTokens)+" vào / "+groupNumber(s.Stats.CompletionTokens)+" ra", p.small, cMuted)
	} else if ui.short() {
		text(x, u(211), primaryW, u(22), groupNumber(s.Stats.PromptTokens)+" vào / "+groupNumber(s.Stats.CompletionTokens)+" ra", p.small, cMuted)
	} else {
		text(x, u(226), primaryW, u(20), groupNumber(s.Stats.PromptTokens)+" đầu vào", p.label, cMuted)
		text(x, u(247), primaryW, u(20), groupNumber(s.Stats.CompletionTokens)+" đầu ra", p.label, cMuted)
	}
	rx, rw := x+primaryW+u(12), width-primaryW-u(12)
	for i, metric := range []struct {
		label string
		value int64
		color int
	}{{"Hoàn tất", s.Stats.Completed, cInk}, {"Đang xử lý", int64(s.Stats.Active), cAccent}, {"Thất bại", s.Stats.Failed, cError}} {
		y := my(139 + i*40)
		if ui.tiny() {
			y = u(99 + i*32)
		}
		text(rx, y+u(5), rw/2+u(10), u(22), metric.label, p.label, cMuted)
		color := metric.color
		if metric.value == 0 {
			color = cMuted
		}
		paintText(buffer, p.brand, rx+rw/2, y, rw/2, u(32), groupNumber(metric.value), color, lineText|2)
		if i < 2 {
			paintLine(buffer, rx, y+u(34), rw, cLine)
		}
	}

	text(x, ui.TableY-u(33), width/2, u(25), "Các team", p.bold, cInk)
	teamInfo := "Mỗi khóa là một team"
	if len(s.Teams) > 0 {
		teamInfo = fmt.Sprintf("%d team", len(s.Teams))
	}
	paintText(buffer, p.small, x+width/2, ui.TableY-u(31), width/2, u(22), teamInfo, cMuted, lineText|2)
	p.paintTable(buffer, a)

	text(x, ui.LogY-u(33), width-u(184), u(25), "Hoạt động", p.bold, cInk)
	paintRound(buffer, winRect{int32(x), int32(ui.LogY), int32(x + width), int32(ui.LogY + ui.LogH)}, u(10), cWhite, cLine)
	if !a.viewOutput && len(a.logs) == 0 {
		text(x+u(22), ui.LogY+u(20), width-u(44), u(24), "Chưa có hoạt động", p.bold, cInk)
		text(x+u(22), ui.LogY+u(48), width-u(44), u(22), "Nhật ký sẽ cập nhật khi phiên bắt đầu.", p.label, cMuted)
	} else if a.viewOutput && a.output == "" {
		text(x+u(22), ui.LogY+u(20), width-u(44), u(24), "Chưa có phản hồi", p.bold, cInk)
		text(x+u(22), ui.LogY+u(48), width-u(44), u(22), "Nội dung xuất hiện khi request đầu tiên trả kết quả.", p.label, cMuted)
	}

	paintGDI.NewProc("BitBlt").Call(dc, 0, 0, uintptr(ui.Width), uintptr(ui.Height), buffer, 0, 0, 0x00CC0020)
}

func (p *nativePainter) paintRail(dc uintptr, a *nativeForm) {
	ui, s := a.layout, a.state
	if ui.RailW == 0 {
		return
	}
	u := ui.px
	paintBox(dc, winRect{0, 0, int32(ui.RailW), int32(ui.Height)}, cInk)
	left, width := u(22), ui.RailW-u(44)
	text := func(y, h int, value string, font uintptr, color int) {
		paintText(dc, font, left, u(y), width, u(h), value, color, lineText)
	}
	text(30, 32, "Token", p.brand, cWhite)
	text(62, 32, "Consume", p.brand, cWhite)
	text(105, 20, "Bảng điều khiển", p.small, 0xBCD0DA)
	paintLine(dc, left, u(144), width, 0x38505E)
	text(170, 21, "Trạng thái", p.small, 0xBCD0DA)
	status, _ := nativeSessionStatus(s)
	dot := 0x91BAC7
	if s.Running {
		dot = 0x8ED1AE
	}
	if s.Stopping {
		dot = 0xF2C773
	}
	paintDot(dc, left, u(204), u(7), dot)
	paintText(dc, p.bold, left+u(17), u(198), width-u(17), u(25), status, cWhite, lineText)
	text(256, 21, "Model", p.small, 0xBCD0DA)
	paintText(dc, p.body, left, u(282), width, u(46), s.Config.Model, cWhite, 0x10|0x8000)
	text(352, 21, "Mỗi team", p.small, 0xBCD0DA)
	text(380, 22, fmt.Sprintf("%d worker", s.Config.Concurrency), p.body, cWhite)
	input := fmt.Sprintf("%s input / request", groupNumber(int64(s.Config.InputTokens)))
	paintText(dc, p.small, left, u(410), width, u(42), input, 0xD1DFE6, 0x10)
	text(470, 21, "Giới hạn chu kỳ", p.small, 0xBCD0DA)
	text(498, 22, groupNumber(int64(s.Config.MaxRequests))+" request", p.body, cWhite)
	text(528, 22, fmt.Sprintf("%g phút", s.Config.MaxMinutes), p.body, cWhite)
	if ui.Height > u(780) {
		text(577, 21, "Giao thức", p.small, 0xBCD0DA)
		mode := "Responses / JSON"
		if s.Config.Stream {
			mode = "Responses / SSE"
		}
		paintText(dc, p.label, left, u(603), width, u(42), mode, cWhite, 0x10)
	}
	paintLine(dc, left, ui.Height-u(82), width, 0x38505E)
	paintDot(dc, left, ui.Height-u(56), u(6), 0x8ED1AE)
	paintText(dc, p.small, left+u(15), ui.Height-u(63), width-u(15), u(22), "Trên máy này", 0xD1DFE6, lineText)
}

func (p *nativePainter) paintConfiguration(dc uintptr, a *nativeForm) {
	ui := a.layout
	u := ui.px
	x, y, width := ui.SidebarX+u(24), ui.PanelY, ui.SidebarW-u(48)
	fy := func(y int) int { return ui.PanelY + u(ui.formY(y)) }
	titleY, subtitleY, ruleY := 23, 59, 89
	if ui.short() {
		titleY, subtitleY, ruleY = 18, 50, 78
	}
	if ui.tiny() {
		titleY, ruleY = 12, 55
	}
	paintText(dc, p.brand, x, y+u(titleY), width, u(32), "Cấu hình", cInk, lineText)
	if !ui.tiny() {
		paintText(dc, p.label, x, y+u(subtitleY), width, u(23), "Áp dụng khi bắt đầu phiên.", cMuted, lineText)
	}
	paintLine(dc, x, y+u(ruleY), width, cLine)
	focus, _, _ := nativeUser.NewProc("GetFocus").Call()
	parent, _, _ := nativeUser.NewProc("GetParent").Call(focus)
	for _, id := range []int{idURL, idModel, idWorkers, idKeys} {
		r := ui.field(id)
		border := cLine
		if focus == a.controls[id] || parent == a.controls[id] {
			border = cAccent
		}
		paintRound(dc, r, u(8), cField, border)
	}
	keyField := ui.field(idKeys)
	if a.keyCount > 0 {
		labelOffset := 27
		if ui.tiny() {
			labelOffset = 25
		}
		paintText(dc, p.small, x+width-u(64), int(keyField.Top)-u(labelOffset), u(64), u(22), "Tùy chọn", cMuted, lineText|2)
	}
	hint := fmt.Sprintf("Để trống dùng %d khóa đã lưu.\nNhiều khóa cách nhau bằng dấu phẩy.", a.keyCount)
	if a.keyCount == 0 {
		hint = "Nhập khóa để bắt đầu phiên.\nNhiều khóa cách nhau bằng dấu phẩy."
	}
	hintH := 37
	if ui.tiny() {
		hintH = 29
		if a.keyCount > 0 {
			hint = fmt.Sprintf("Trống: dùng %d khóa đã lưu.\nDấu phẩy để thêm nhiều khóa.", a.keyCount)
		} else {
			hint = "Nhập khóa để bắt đầu.\nDấu phẩy để thêm nhiều khóa."
		}
	}
	paintText(dc, p.small, x, fy(416), width, u(hintH), hint, cMuted, 0x10)
	if !ui.short() {
		paintText(dc, p.small, x+u(23), fy(491), width-u(23), u(39), "Bắt đầu lại khi đạt giới hạn.\nNhấn Dừng để kết thúc tất cả team.", cMuted, 0x10)
		paintText(dc, p.small, x, fy(646), width, u(32), "Chỉ gửi request khi bạn nhấn Bắt đầu.", cMuted, 0x10)
	}
}

func (p *nativePainter) paintTable(dc uintptr, a *nativeForm) {
	ui := a.layout
	u := ui.px
	x, y, w, h := ui.TableX, ui.TableY, ui.TableW, ui.TableH
	paintRound(dc, winRect{int32(x), int32(y), int32(x + w), int32(y + h)}, u(10), cWhite, cLine)
	paintBox(dc, winRect{int32(x + u(1)), int32(y + u(1)), int32(x + w - u(1)), int32(y + u(36))}, 0xF8FAFB)
	paintLine(dc, x+1, y+u(36), w-2, cLine)
	available := w - u(18)
	cursor := x
	for i, label := range []string{"Team / khóa", "Trạng thái", "Hoàn tất", "Đang xử lý", "Token"} {
		col := available * []int{28, 25, 15, 15, 17}[i] / 100
		flags := uint32(lineText)
		if i > 1 {
			flags |= 2
		}
		paintText(dc, p.small, cursor+u(14), y+u(10), col-u(20), u(20), label, cMuted, flags)
		cursor += col
	}
	if len(a.rows) == 0 {
		center := y + u(36) + (h-u(36))/2 - u(29)
		paintText(dc, p.bold, x+u(24), center, w-u(48), u(25), "Các team sẽ xuất hiện ở đây", cInk, lineText|1)
		paintText(dc, p.label, x+u(24), center+u(30), w-u(48), u(24), "Thêm khóa API và nhấn Bắt đầu để tạo phiên.", cMuted, lineText|1)
	}
}

type drawItemStruct struct {
	controlType, controlID, itemID, action, state uint32
	hwnd, dc                                      uintptr
	rect                                          winRect
	itemData                                      uintptr
}

func (p *nativePainter) drawItem(a *nativeForm, ptr uintptr) bool {
	if ptr == 0 {
		return false
	}
	var item drawItemStruct
	nativeCopyMemory.Call(uintptr(unsafe.Pointer(&item)), ptr, unsafe.Sizeof(item))
	switch item.controlID {
	case idTeams:
		if int(item.itemID) < len(a.rows) {
			p.drawTeam(a, item)
		}
		return true
	case idLogs:
		if int(item.itemID) < len(a.logEntries) {
			p.drawLog(a, item)
		}
		return true
	case idStart, idStop, idPreview, idModels, idOutput, idLogTab:
		p.drawButton(a, item)
		return true
	}
	return false
}

func (p *nativePainter) drawTeam(a *nativeForm, item drawItemStruct) {
	u := a.layout.px
	r, dc := item.rect, item.dc
	bg := cWhite
	if item.state&1 != 0 {
		bg = 0xEDF5F7
	}
	paintBox(dc, r, bg)
	row := a.rows[item.itemID]
	name, key, _ := strings.Cut(row[0], "  ")
	x, y := int(r.Left), int(r.Top)
	available := a.layout.TableW - u(18)
	widths := [5]int{}
	for i, share := range []int{28, 25, 15, 15, 17} {
		widths[i] = available * share / 100
	}
	paintText(dc, p.bold, x+u(14), y+u(5), widths[0]-u(20), u(22), name, cInk, lineText)
	paintText(dc, p.small, x+u(14), y+u(27), widths[0]-u(20), u(18), key, cMuted, lineText)
	x += widths[0]
	statusBg, statusColor := 0xEDF1F4, cMuted
	switch row[1] {
	case "Đang chạy":
		statusBg, statusColor = 0xE8F4EE, cSuccess
	case "Đang dừng":
		statusBg, statusColor = 0xFFF2DC, 0x8A5D17
	case "Lỗi":
		statusBg, statusColor = 0xFBEDED, cError
	}
	badgeW := min(widths[1]-u(16), u(106))
	paintRound(dc, winRect{int32(x + u(10)), int32(y + u(12)), int32(x + u(10) + badgeW), int32(y + u(36))}, u(8), statusBg, statusBg)
	paintText(dc, p.small, x+u(14), y+u(15), badgeW-u(8), u(20), row[1], statusColor, lineText|1)
	x += widths[1]
	for col := 2; col < 5; col++ {
		paintText(dc, p.body, x+u(10), y+u(14), widths[col]-u(20), u(25), row[col], cInk, lineText|2)
		x += widths[col]
	}
	paintLine(dc, int(r.Left)+u(14), int(r.Bottom)-1, int(r.Right-r.Left)-u(28), 0xEDF1F4)
	if item.state&0x10 != 0 {
		focus := winRect{r.Left + 2, r.Top + 2, r.Right - 2, r.Bottom - 2}
		drawFocusRect.Call(dc, uintptr(unsafe.Pointer(&focus)))
	}
}

func (p *nativePainter) drawLog(a *nativeForm, item drawItemStruct) {
	u := a.layout.px
	dc, r := item.dc, item.rect
	entry := a.logEntries[item.itemID]
	bg := cWhite
	if item.state&1 != 0 {
		bg = 0xEDF5F7
	}
	paintBox(dc, r, bg)
	x, y := int(r.Left)+u(12), int(r.Top)+u(5)
	paintText(dc, p.small, x, y, u(58), u(21), entry.Time.Local().Format("15:04:05"), cMuted, lineText)
	level, color := "Info", cMuted
	switch entry.Level {
	case "error":
		level, color = "Lỗi", cError
	case "warning", "warn":
		level, color = "Chú ý", 0x8A5D17
	}
	paintText(dc, p.small, x+u(66), y, u(44), u(21), level, color, lineText)
	paintText(dc, p.label, x+u(120), y-u(1), u(1660), u(23), entry.Message, cInk, lineText)
}

func (p *nativePainter) updateHover(controls map[int]uintptr, hwnd uintptr) {
	next := uintptr(0)
	for _, id := range []int{idStart, idStop, idPreview, idModels, idOutput, idLogTab} {
		if controls[id] == hwnd {
			next = hwnd
			break
		}
	}
	if p.hover != next {
		if p.hover != 0 {
			nativeInvalidate(p.hover)
		}
		p.hover = next
		if next != 0 {
			nativeInvalidate(next)
		}
	}
}

func (p *nativePainter) drawButton(a *nativeForm, item drawItemStruct) {
	u := a.layout.px
	disabled, pressed := item.state&4 != 0, item.state&1 != 0
	hovered := p.hover == item.hwnd && !disabled
	background, foreground, border := cWhite, cInk, cLine
	font := p.bold
	id := int(item.controlID)
	switch id {
	case idStart:
		background, foreground, border = cAccent, cWhite, cAccent
		if hovered {
			background, border = 0x125967, 0x125967
		}
		if pressed {
			background, border = 0x0B4957, 0x0B4957
		}
	case idStop:
		font = p.label
		if !disabled {
			background, foreground, border = 0xFFF4F2, cError, 0xE6C2BD
			if hovered {
				background = 0xFBE8E4
			}
		}
	case idModels:
		font = p.small
		background, foreground, border = cWhite, cAccent, cWhite
		if hovered {
			background, border = 0xEAF3F6, 0xEAF3F6
		}
	case idPreview:
		font = p.label
		foreground = cAccent
		if hovered {
			background = 0xF0F6F8
		}
	case idOutput, idLogTab:
		font = p.label
		background, foreground, border = cCanvas, cMuted, cCanvas
		selected := (id == idOutput && a.viewOutput) || (id == idLogTab && !a.viewOutput)
		if selected {
			background, foreground, border = 0xDFE9EE, cInk, 0xDFE9EE
			font = p.bold
		} else if hovered {
			background, border = 0xE8EFF3, 0xE8EFF3
		}
	}
	if disabled {
		foreground = 0x748590
		if id == idStart {
			background, border = 0xE2E9ED, 0xE2E9ED
		}
	}
	paintRound(item.dc, item.rect, u(8), background, border)
	r := item.rect
	label := nativeWindowText(item.hwnd)
	if id == idStart {
		cx := int(r.Left) + u(19)
		cy := (int(r.Top) + int(r.Bottom)) / 2
		points := [3][2]int32{{int32(cx), int32(cy - u(5))}, {int32(cx), int32(cy + u(5))}, {int32(cx + u(7)), int32(cy)}}
		brush, _, _ := createBrush.Call(rgb(foreground))
		oldBrush, _, _ := selectObject.Call(item.dc, brush)
		pen, _, _ := paintGDI.NewProc("GetStockObject").Call(8)
		oldPen, _, _ := selectObject.Call(item.dc, pen)
		paintGDI.NewProc("Polygon").Call(item.dc, uintptr(unsafe.Pointer(&points)), 3)
		selectObject.Call(item.dc, oldPen)
		selectObject.Call(item.dc, oldBrush)
		nativeDeleteObject(brush)
		r.Left += int32(u(14))
	}
	paintText(item.dc, font, int(r.Left)+u(4), int(r.Top), int(r.Right-r.Left)-u(8), int(r.Bottom-r.Top), label, foreground, lineText|1|4)
	if item.state&0x10 != 0 {
		focus := item.rect
		focus.Left += int32(u(4))
		focus.Top += int32(u(4))
		focus.Right -= int32(u(4))
		focus.Bottom -= int32(u(4))
		drawFocusRect.Call(item.dc, uintptr(unsafe.Pointer(&focus)))
	}
}
