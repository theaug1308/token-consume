//go:build !cli && !browser

package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unsafe"
)

const (
	idURL = 101 + iota
	idModel
	idWorkers
	idKeys
	idRepeat
	idStart
	idStop
	idPreview
	idModels
	idOutput
	idTeams
	idLogs
	idResponse
	idLogTab
	idNote
)

const (
	nChild   = 0x50000000
	nTab     = 0x00010000
	nVScroll = 0x00200000
	nEdit    = nChild | nTab | 0x0080
)

type nativeLayout struct {
	Width, Height, RailW, SidebarX, SidebarW, PanelY, PanelH int
	TableX, TableY, TableW, TableH, LogY, LogH, Scale        int
}

func (ui nativeLayout) px(n int) int { return n * ui.Scale / 100 }

func (ui nativeLayout) short() bool { return ui.Height < ui.px(640) }

func (ui nativeLayout) tiny() bool { return ui.Height < ui.px(540) }

func (ui nativeLayout) formY(y int) int {
	if ui.tiny() {
		if compact, ok := map[int]int{130: 82, 210: 138, 290: 194, 370: 250, 416: 282, 460: 312, 542: 344}[y]; ok {
			return compact
		}
	}
	if ui.short() {
		if compact, ok := map[int]int{130: 112, 210: 181, 290: 250, 370: 319, 416: 362, 460: 408, 542: 451}[y]; ok {
			return compact
		}
	}
	if ui.Height < ui.px(760) {
		return y - min(64, max(0, (y-90)/8))
	}
	return y
}

func (ui nativeLayout) field(id int) winRect {
	p := ui.px
	y := ui.formY(map[int]int{idURL: 130, idModel: 210, idWorkers: 290, idKeys: 370}[id])
	height := 36
	if ui.tiny() {
		height = 28
	}
	return winRect{int32(ui.SidebarX + p(24)), int32(ui.PanelY + p(y)),
		int32(ui.SidebarX + ui.SidebarW - p(24)), int32(ui.PanelY + p(y+height))}
}

type nativeForm struct {
	hwnd, font uintptr
	controls   map[int]uintptr
	style      *nativePainter
	layout     nativeLayout
	runner     *runner
	localKeys  []string
	keyCount   int
	state      dashboardState
	note       string
	noteError  bool
	rows       [][5]string
	logs       []string
	logEntries []logEntry
	output     string
	viewOutput bool
	exiting    bool
	models     chan nativeModels
	finding    bool
	initErr    error
	rowImages  uintptr
}

type nativeModels struct {
	names []string
	err   error
}

type nativeColumn struct {
	mask                   uint32
	format, width          int32
	text                   *uint16
	textMax, subitem       int32
	image, order           int32
	minWidth, defaultWidth int32
	idealWidth             int32
}

type nativeRow struct {
	mask                  uint32
	item, subitem         int32
	state, stateMask      uint32
	text                  *uint16
	textMax, image        int32
	param                 uintptr
	indent, group         int32
	columns               uint32
	columnIDs, columnFmts uintptr
	groupIndex            int32
}

func groupNumber(value int64) string {
	s := strconv.FormatInt(value, 10)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}

func calcNativeLayout(w, h, scale int) nativeLayout {
	p := func(x int) int { return x * scale / 100 }
	railW := p(176)
	if w < p(1200) {
		railW = p(156)
	}
	if w < p(1080) || h < p(640) {
		railW = 0
	}
	gap, sideW := p(24), p(308)
	if w < p(1000) {
		gap, sideW = p(16), p(292)
	}
	sideX := w - gap - sideW
	tableX := railW + gap
	tableW := sideX - gap - tableX
	tableY, minTableH := p(310), p(182)
	if h < p(720) {
		minTableH = p(128)
	}
	tableH := min(p(282), max(minTableH, h-p(526)))
	logY := tableY + tableH + p(52)
	logH := max(p(64), h-logY-p(76))
	panelY := p(24)
	if h < p(640) {
		panelY = p(16)
		tableY = p(270)
		tableH = max(p(100), h-p(444))
		logY = tableY + tableH + p(44)
		logH = max(p(56), h-logY-p(48))
	}
	if h < p(540) {
		tableY = p(232)
		tableH = max(p(84), h-p(412))
		logY = tableY + tableH + p(36)
		logH = max(p(40), h-logY-p(40))
	}
	return nativeLayout{Width: w, Height: h, RailW: railW, SidebarX: sideX, SidebarW: sideW,
		PanelY: panelY, PanelH: h - 2*panelY, TableX: tableX, TableY: tableY,
		TableW: tableW, TableH: tableH, LogY: logY, LogH: logH, Scale: scale}
}

func (a *nativeForm) init(hwnd uintptr) error {
	a.hwnd = hwnd
	a.controls = make(map[int]uintptr)
	cc := [2]uint32{8, 1}
	syscall.NewLazyDLL("comctl32.dll").NewProc("InitCommonControlsEx").Call(uintptr(unsafe.Pointer(&cc)))
	a.style = newNativePainter(hwnd)
	a.font = a.style.body
	// The STATIC labels precede their fields in the native accessibility/tab order.
	for _, control := range []struct {
		id          int
		class, text string
		style       uint32
	}{
		{201, "STATIC", "&API URL", nChild},
		{idURL, "EDIT", a.runner.local.BaseURL, nEdit},
		{202, "STATIC", "&Model", nChild},
		{idModel, "COMBOBOX", a.runner.local.Model, nChild | nTab | nVScroll | 2 | 0x40},
		{203, "STATIC", "&Workers per team", nChild},
		{idWorkers, "EDIT", strconv.Itoa(a.runner.local.Concurrency), nEdit | 0x2000},
		{204, "STATIC", "API &keys", nChild},
		{idKeys, "EDIT", "", nEdit | 0x20},
		{idRepeat, "BUTTON", "Repeat cycles", nChild | nTab | 3},
		{idStart, "BUTTON", "Start", nChild | nTab | 0xB},
		{idStop, "BUTTON", "Stop", nChild | nTab | 0xB},
		{idPreview, "BUTTON", "Estimate context", nChild | nTab | 0xB},
		{idModels, "BUTTON", "Find models", nChild | nTab | 0xB},
		{idLogTab, "BUTTON", "Logs", nChild | nTab | 0xB},
		{idOutput, "BUTTON", "Response", nChild | nTab | 0xB},
		{idTeams, "SysListView32", "", nChild | nTab | 1 | 4 | 8 | 0x0040 | 0x0400 | 0x4000},
		{idLogs, "LISTBOX", "", nChild | nTab | nVScroll | 0x00100000 | 0x10 | 0x40 | 0x100},
		{idResponse, "EDIT", "", (nChild &^ 0x10000000) | nTab | nVScroll | 0x0004 | 0x0040 | 0x0800},
		{idNote, "STATIC", "", nChild},
	} {
		h := nativeCreateWindow(control.class, control.text, control.style, 0, hwnd, uintptr(control.id))
		if h == 0 {
			return fmt.Errorf("could not create %s control", control.class)
		}
		a.controls[control.id] = h
	}
	nativeSetText(a.controls[idModel], a.runner.local.Model)
	if a.runner.local.AutoRepeat {
		nativeSend(a.controls[idRepeat], 0x00F1, 1, 0)
	}
	nativeSend(a.controls[idKeys], 0x00C5, 86000, 0)
	for _, id := range []int{idURL, idWorkers, idKeys} {
		nativeSend(a.controls[id], 0x00D3, 3, 0)
	}
	team := a.controls[idTeams]
	nativeSend(team, 0x1036, 0, 0x10020)
	nativeSend(team, 0x1024, 0, rgb(0x1C303D))
	nativeSend(team, 0x1026, 0, rgb(0xFFFFFF))
	nativeSend(team, 0x1001, 0, rgb(0xFFFFFF))
	for i, label := range []string{"Team / key", "Status", "Done", "Active", "Tokens"} {
		column := nativeColumn{mask: 7, width: 80, text: nativeUTF16(label)}
		if i > 1 {
			column.format = 1
		}
		nativeSend(team, 0x1061, uintptr(i), uintptr(unsafe.Pointer(&column)))
	}
	a.resize()
	a.refresh()
	nativeUser.NewProc("SetTimer").Call(hwnd, 1, 250, 0)
	return nil
}

func (a *nativeForm) resize() {
	if a.controls[idTeams] == 0 {
		return
	}
	rect := nativeGetClientRect(a.hwnd)
	dpi, _, _ := nativeUser.NewProc("GetDpiForWindow").Call(a.hwnd)
	if dpi == 0 {
		dpi = 96
	}
	ui := calcNativeLayout(int(rect.Right), int(rect.Bottom), int(dpi)*100/96)
	newScale := a.style.dpi != int(dpi) || a.rowImages == 0
	a.layout = ui
	p := ui.px
	if newScale {
		a.style.setDPI(int(dpi))
		a.font = a.style.body
		for id, h := range a.controls {
			font := a.font
			if id == idResponse {
				font = a.style.mono
			} else if id == idNote {
				font = a.style.small
			}
			nativeSend(h, 0x0030, font, 1)
		}
		rows, _, _ := syscall.NewLazyDLL("comctl32.dll").NewProc("ImageList_Create").Call(1, uintptr(p(46)), 0x20, 0, 1)
		if rows != 0 {
			nativeSend(a.controls[idTeams], 0x1003, 1, rows)
			if a.rowImages != 0 {
				syscall.NewLazyDLL("comctl32.dll").NewProc("ImageList_Destroy").Call(a.rowImages)
			}
			a.rowImages = rows
		}
		nativeSend(a.controls[idLogs], 0x01A0, 0, uintptr(p(28)))
		nativeSend(a.controls[idLogs], 0x0194, uintptr(p(1800)), 0)
	}
	for index, id := range []int{idURL, idModel, idWorkers, idKeys} {
		r := ui.field(id)
		labelOffset := 27
		if ui.tiny() {
			labelOffset = 25
		}
		nativeMove(a.controls[201+index], int(r.Left), int(r.Top)-p(labelOffset), p(180), p(22))
		if id == idModel {
			nativeMove(a.controls[id], int(r.Left)+p(9), int(r.Top)+p(5), int(r.Right-r.Left)-p(18), p(240))
		} else {
			inset := 8
			if ui.tiny() {
				inset = 3
			}
			nativeMove(a.controls[id], int(r.Left)+p(12), int(r.Top)+p(inset), int(r.Right-r.Left)-p(24), p(23))
		}
	}
	sx, sw, sy := ui.SidebarX+p(24), ui.SidebarW-p(48), ui.PanelY
	fy := func(y int) int { return sy + p(ui.formY(y)) }
	modelField := ui.field(idModel)
	linkOffset := 29
	if ui.tiny() {
		linkOffset = 27
	}
	nativeMove(a.controls[idModels], sx+sw-p(92), int(modelField.Top)-p(linkOffset), p(92), p(25))
	nativeMove(a.controls[idRepeat], sx, fy(460), sw, p(25))
	nativeMove(a.controls[idStart], sx, fy(542), sw-p(96), p(42))
	nativeMove(a.controls[idStop], sx+sw-p(84), fy(542), p(84), p(42))
	previewLabel := "Estimate context"
	if ui.short() {
		workerField := ui.field(idWorkers)
		nativeMove(a.controls[idPreview], sx+sw-p(92), int(workerField.Top)-p(linkOffset), p(92), p(25))
		previewLabel = "Estimate"
	} else {
		nativeMove(a.controls[idPreview], sx, fy(600), sw, p(30))
	}
	if nativeWindowText(a.controls[idPreview]) != previewLabel {
		nativeSetText(a.controls[idPreview], previewLabel)
	}
	nativeMove(a.controls[idTeams], ui.TableX+p(1), ui.TableY+p(37), ui.TableW-p(2), ui.TableH-p(38))
	available := ui.TableW - p(18)
	for i, share := range []int{28, 25, 15, 15, 17} {
		nativeSend(a.controls[idTeams], 0x101E, uintptr(i), uintptr(available*share/100))
	}
	nativeMove(a.controls[idLogTab], ui.TableX+ui.TableW-p(172), ui.LogY-p(37), p(80), p(29))
	nativeMove(a.controls[idOutput], ui.TableX+ui.TableW-p(86), ui.LogY-p(37), p(86), p(29))
	nativeMove(a.controls[idLogs], ui.TableX+p(1), ui.LogY+p(5), ui.TableW-p(2), ui.LogH-p(10))
	nativeMove(a.controls[idResponse], ui.TableX+p(16), ui.LogY+p(14), ui.TableW-p(32), ui.LogH-p(28))
	noteY := ui.Height - p(57)
	if ui.short() {
		noteY = ui.Height - p(37)
	}
	nativeMove(a.controls[idNote], ui.TableX, noteY, ui.TableW, p(34))
	nativeInvalidate(a.hwnd)
}

func nativeStatus(t teamState) string {
	switch {
	case t.Stopping:
		return "Stopping"
	case t.Running:
		return "Running"
	case t.Reason == requestLimit || t.Reason == timeLimit || t.Reason == spendLimit:
		return "Limit reached"
	case t.LastError != "" && t.Reason != stopPressed:
		return "Error"
	default:
		return "Stopped"
	}
}

func nativeShow(hwnd uintptr, show bool) {
	visible, _, _ := nativeUser.NewProc("IsWindowVisible").Call(hwnd)
	if (visible != 0) == show {
		return
	}
	mode := uintptr(0)
	if show {
		mode = 5
	}
	nativeUser.NewProc("ShowWindow").Call(hwnd, mode)
}

func (a *nativeForm) syncPanes() {
	nativeShow(a.controls[idTeams], len(a.rows) > 0)
	nativeShow(a.controls[idLogs], !a.viewOutput && len(a.logs) > 0)
	nativeShow(a.controls[idResponse], a.viewOutput && a.output != "")
}

func (a *nativeForm) refresh() {
	s := a.runner.dashboard()
	dirty := a.state.Running != s.Running || a.state.Stopping != s.Stopping ||
		a.state.Stats.Usage != s.Stats.Usage || a.state.Stats.Active != s.Stats.Active ||
		a.state.Stats.Completed != s.Stats.Completed || a.state.Stats.Failed != s.Stats.Failed ||
		a.state.Stats.Unknown != s.Stats.Unknown || len(a.state.Teams) != len(s.Teams) ||
		int(a.state.Stats.Elapsed) != int(s.Stats.Elapsed) || a.state.ID != s.ID || a.state.Reason != s.Reason
	a.state = s
	if a.exiting && !s.Running {
		nativeUser.NewProc("DestroyWindow").Call(a.hwnd)
		return
	}
	rows := make([][5]string, 0, len(s.Teams))
	for _, t := range s.Teams {
		rows = append(rows, [5]string{t.Name + "  " + t.KeyLabel, nativeStatus(t), groupNumber(t.Stats.Completed),
			groupNumber(int64(t.Stats.Active)), groupNumber(t.Stats.PromptTokens + t.Stats.CompletionTokens)})
	}
	if !slices.Equal(rows, a.rows) {
		h := a.controls[idTeams]
		nativeSend(h, 0x000B, 0, 0)
		// Update rows in place so selections and scrolling survive usage updates.
		for len(a.rows) > len(rows) {
			nativeSend(h, 0x1008, uintptr(len(a.rows)-1), 0)
			a.rows = a.rows[:len(a.rows)-1]
		}
		for i, row := range rows {
			item := nativeRow{mask: 1, item: int32(i), text: nativeUTF16(row[0])}
			if i >= len(a.rows) {
				nativeSend(h, 0x104D, 0, uintptr(unsafe.Pointer(&item)))
			} else if a.rows[i] != row {
				nativeSend(h, 0x1074, uintptr(i), uintptr(unsafe.Pointer(&item)))
			}
			for j := 1; j < len(row); j++ {
				item.subitem, item.text = int32(j), nativeUTF16(row[j])
				nativeSend(h, 0x1074, uintptr(i), uintptr(unsafe.Pointer(&item)))
			}
		}
		a.rows = rows
		nativeSend(h, 0x000B, 1, 0)
		nativeInvalidate(h)
		dirty = true
	}
	logs := make([]string, 0, len(s.Logs))
	entries := make([]logEntry, 0, len(s.Logs))
	for i := len(s.Logs) - 1; i >= 0; i-- {
		entry := s.Logs[i]
		entries = append(entries, entry)
		logs = append(logs, entry.Time.Local().Format("15:04:05")+"   "+entry.Level+"   "+entry.Message)
	}
	if !slices.Equal(logs, a.logs) {
		h := a.controls[idLogs]
		top := int(nativeSend(h, 0x018E, 0, 0))
		if top > 0 && top < len(a.logs) {
			if index := slices.Index(logs, a.logs[top]); index >= 0 {
				top = index
			}
		}
		a.logEntries = entries
		nativeSend(h, 0x000B, 0, 0)
		nativeSend(h, 0x0184, 0, 0)
		for _, line := range logs {
			nativeSend(h, 0x0180, 0, uintptr(unsafe.Pointer(nativeUTF16(line))))
		}
		nativeSend(h, 0x0197, uintptr(min(max(top, 0), max(0, len(logs)-1))), 0)
		nativeSend(h, 0x000B, 1, 0)
		nativeInvalidate(h)
		a.logs = logs
		dirty = true
	}
	if a.output != s.Preview {
		a.output = s.Preview
		nativeSetText(a.controls[idResponse], strings.ReplaceAll(s.Preview, "\n", "\r\n"))
		dirty = true
	}
	for _, id := range []int{idURL, idModel, idWorkers, idKeys, idRepeat, idStart, idPreview, idModels} {
		nativeEnable(a.controls[id], !s.Running && !a.finding && !a.exiting)
	}
	nativeEnable(a.controls[idStop], s.Running && !s.Stopping && !a.exiting)
	label := "Stop"
	if s.Stopping {
		label = "Stopping"
	}
	if nativeWindowText(a.controls[idStop]) != label {
		nativeSetText(a.controls[idStop], label)
	}
	a.syncPanes()
	a.syncNote()
	if dirty {
		nativeInvalidate(a.hwnd)
	}
}

func (a *nativeForm) configured() (config, []string, error) {
	cfg := a.runner.local
	cfg.BaseURL = nativeWindowText(a.controls[idURL])
	cfg.Model = nativeWindowText(a.controls[idModel])
	workers, err := strconv.Atoi(strings.TrimSpace(nativeWindowText(a.controls[idWorkers])))
	if err != nil || workers < 1 || workers > 64 {
		return cfg, nil, errors.New("Workers per team must be an integer from 1 to 64.")
	}
	cfg.Concurrency = workers
	cfg.AutoRepeat = nativeSend(a.controls[idRepeat], 0x00F0, 0, 0) != 0
	keys := effectiveKeys(splitKeys(nativeWindowText(a.controls[idKeys])), a.localKeys)
	if err := cfg.validate(); err != nil {
		return cfg, nil, err
	}
	return cfg, keys, validateKeys(keys)
}

func (a *nativeForm) syncNote() {
	note, color := a.note, cMuted
	if note == "" {
		note = "Set up the connection, then click Start. No requests sent yet."
	}
	if a.state.ID != "" && !a.state.Running && !a.noteError &&
		(strings.HasPrefix(note, "Session running") || strings.HasPrefix(note, "New requests stopped")) {
		note = "Session finished. Results are saved in the runs folder."
	}
	if a.noteError {
		color = cError
	} else if a.state.Stats.Unknown > 0 && !a.state.Running {
		note = fmt.Sprintf("%d requests have no usage data. Check the gateway dashboard.", a.state.Stats.Unknown)
		color = 0x8A5D17
	}
	h := a.controls[idNote]
	changed := nativeWindowText(h) != note
	if a.style.noteColor != color {
		a.style.noteColor = color
		nativeInvalidate(h)
	}
	if changed {
		nativeSetText(h, note)
		// Standard MSAA notification: OBJID_CLIENT, CHILDID_SELF.
		nativeUser.NewProc("NotifyWinEvent").Call(0x800C, h, ^uintptr(3), 0)
	}
}

func (a *nativeForm) setNote(note string) {
	a.note, a.noteError = note, false
	a.syncNote()
	nativeInvalidate(a.hwnd)
}

func (a *nativeForm) setError(note string) {
	a.note, a.noteError = note, true
	a.syncNote()
	nativeInvalidate(a.hwnd)
}

func (a *nativeForm) toggleOutput(show bool) {
	a.viewOutput = show
	a.syncPanes()
	nativeInvalidate(a.controls[idLogTab])
	nativeInvalidate(a.controls[idOutput])
	nativeInvalidate(a.hwnd)
}

func (a *nativeForm) action(id int) {
	switch id {
	case idStop:
		a.runner.stop()
		a.setNote("New requests stopped. Waiting for active requests to finish.")
		a.refresh()
		return
	case idOutput:
		a.toggleOutput(true)
		return
	case idLogTab:
		a.toggleOutput(false)
		return
	}
	if a.state.Running || a.finding || a.exiting {
		return
	}
	cfg, keys, err := a.configured()
	if err != nil {
		a.setError(err.Error())
		return
	}
	switch id {
	case idStart:
		if len(keys) == 0 || cfg.Model == "" {
			a.setError("Enter a model and at least one API key before starting.")
			return
		}
		if _, err := a.runner.start(cfg, keys); err != nil {
			a.setError(err.Error())
			return
		}
		a.setNote("Session running. Stop waits for active requests to record full usage.")
	case idPreview:
		result := previewConfig(cfg)
		tokens, _ := result["input_tokens_estimate"].(int64)
		a.setNote("Estimated " + groupNumber(tokens) + " input tokens per request. No model requests sent.")
	case idModels:
		if len(keys) == 0 {
			a.setError("At least one API key is required to fetch the model list.")
			return
		}
		a.finding = true
		a.setNote("Fetching models…")
		go func() {
			ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
			defer cancel()
			names, err := fetchModels(ctx, cfg, keys[0])
			names = slices.DeleteFunc(names, func(name string) bool { return redact(name, keys) != name })
			if err != nil {
				err = errors.New(redact(err.Error(), keys))
			}
			a.models <- nativeModels{names, err}
		}()
	}
	a.refresh()
}

func (a *nativeForm) acceptModels(result nativeModels) {
	a.finding = false
	if result.err != nil {
		a.setError(result.err.Error())
		return
	}
	h := a.controls[idModel]
	value := nativeWindowText(h)
	nativeSend(h, 0x014B, 0, 0)
	for _, name := range result.names {
		nativeSend(h, 0x0143, 0, uintptr(unsafe.Pointer(nativeUTF16(name))))
	}
	nativeSetText(h, value)
	a.setNote(fmt.Sprintf("Found %d models. Choose one from the Model dropdown.", len(result.names)))
}

func (a *nativeForm) handle(hwnd uintptr, msg uint32, w, l uintptr) (uintptr, bool) {
	switch msg {
	case 1: // WM_CREATE
		if a.initErr = a.init(hwnd); a.initErr != nil {
			return ^uintptr(0), true
		}
	case 5: // WM_SIZE
		if w != 1 {
			a.resize()
		}
	case 0x0024: // WM_GETMINMAXINFO
		if l != 0 {
			scale := max(100, a.layout.Scale)
			work := nativeMonitorWork(hwnd)
			minSize := [2]int32{min(int32(1120*scale/100), work.Right-work.Left), min(int32(760*scale/100), work.Bottom-work.Top)}
			nativeCopyMemory.Call(l+24, uintptr(unsafe.Pointer(&minSize)), unsafe.Sizeof(minSize))
			return 0, true
		}
	case 0x02E0: // WM_DPICHANGED
		if l != 0 {
			a.layout.Scale = int(w&0xFFFF) * 100 / 96
			var r winRect
			nativeCopyMemory.Call(uintptr(unsafe.Pointer(&r)), l, unsafe.Sizeof(r))
			nativeUser.NewProc("SetWindowPos").Call(hwnd, 0, uintptr(r.Left), uintptr(r.Top), uintptr(r.Right-r.Left), uintptr(r.Bottom-r.Top), 0x14)
			a.resize()
			return 0, true
		}
	case 0x0014: // WM_ERASEBKGND -- paint uses a back buffer.
		return 1, true
	case 0x0020: // WM_SETCURSOR also reaches the parent for child controls.
		if a.style != nil {
			a.style.updateHover(a.controls, w)
		}
	case 0x000F: // WM_PAINT
		if a.style != nil {
			a.style.paint(a)
			return 0, true
		}
	case 0x002B: // WM_DRAWITEM
		if a.style != nil && a.style.drawItem(a, l) {
			return 1, true
		}
	case 0x0111: // WM_COMMAND
		code, id := w>>16, int(w&0xFFFF)
		if code == 0 {
			switch id {
			case idStart, idStop, idPreview, idModels, idOutput, idLogTab:
				a.action(id)
			}
		}
		if code == 0x100 || code == 0x200 || code == 3 || code == 4 {
			nativeInvalidate(hwnd)
		}
	case 0x0113: // WM_TIMER
		select {
		case result := <-a.models:
			a.acceptModels(result)
		default:
		}
		a.refresh()
	case 0x0010: // WM_CLOSE
		// Read current runner state instead of the last timer snapshot.
		if a.runner.dashboard().Running {
			if !a.exiting && nativeMessageBox(hwnd, "Close Token Consume", "Stop sending new requests and close after all usage is recorded?", 0x24) == 6 {
				a.exiting = true
				a.runner.stop()
				a.setNote("Waiting for requests to finish before closing the app.")
				a.refresh()
			}
			return 0, true
		}
	case 0x0002: // WM_DESTROY
		nativeUser.NewProc("KillTimer").Call(hwnd, 1)
		if a.style != nil {
			a.style.close()
		}
		if a.rowImages != 0 {
			nativeSend(a.controls[idTeams], 0x1003, 1, 0)
			syscall.NewLazyDLL("comctl32.dll").NewProc("ImageList_Destroy").Call(a.rowImages)
			a.rowImages = 0
		}
		nativeUser.NewProc("PostQuitMessage").Call(0)
		return 0, true
	default:
		if a.style != nil {
			return a.style.controlColor(msg, w, l)
		}
	}
	return 0, false
}

func runNative() error {
	settings := flag.String("config", "", "path to the local settings JSON")
	runRoot := flag.String("runs", "", "directory for run results")
	flag.Parse()
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	base := filepath.Dir(exe)
	if *settings == "" {
		*settings = filepath.Join(base, ".local-settings.json")
	}
	if *runRoot == "" {
		*runRoot = filepath.Join(base, "runs")
	}
	cfg, keys, err := loadLocal(*settings)
	if err != nil {
		return fmt.Errorf("could not load local settings: %w", err)
	}
	app := nativeForm{
		runner: &runner{local: cfg, root: *runRoot, provide: callProvider}, localKeys: keys,
		keyCount: len(effectiveKeys(nil, keys)), models: make(chan nativeModels, 1),
	}
	err = nativeRunWindow(app.handle)
	if app.initErr != nil {
		return app.initErr
	}
	return err
}

func main() {
	if err := runNative(); err != nil {
		nativeMessageBox(0, "Token Consume", err.Error(), 0x10)
		os.Exit(1)
	}
}
