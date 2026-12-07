//go:build windows && nativeui

package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"unsafe"
)

type openFileName struct {
	size                                             uint32
	owner, instance, filter, customFilter            uintptr
	maxCustom, filterIndex                           uint32
	file                                             uintptr
	maxFile                                          uint32
	fileTitle                                        uintptr
	maxFileTitle                                     uint32
	initDir, title                                   uintptr
	flags                                            uint32
	fileOffset, fileExtension                        uint16
	defaultExt, customData, hook, template, reserved uintptr
	reservedInt, flagsEx                             uint32
}

func chooseFiles(owner uintptr) ([]string, error) {
	buffer := make([]uint16, 65536)
	filter := []uint16{'모', '든', ' ', '파', '일', 0, '*', '.', '*', 0, 0}
	d := openFileName{owner: owner, filter: uintptrFrom(&filter[0]), file: uintptrFrom(&buffer[0]), maxFile: uint32(len(buffer)), flags: 0x081A0C}
	d.size = uint32(unsafe.Sizeof(d))
	if win(dialog32, "GetOpenFileNameW", uintptr(unsafe.Pointer(&d))) == 0 {
		if code := win(dialog32, "CommDlgExtendedError"); code != 0 {
			return nil, fmt.Errorf("파일 선택 오류 (0x%x)", code)
		}
		return nil, nil
	}
	var values []string
	for len(buffer) > 0 && buffer[0] != 0 {
		n := 0
		for n < len(buffer) && buffer[n] != 0 {
			n++
		}
		values = append(values, syscall.UTF16ToString(buffer[:n]))
		buffer = buffer[n+1:]
	}
	if len(values) <= 1 {
		return values, nil
	}
	dir := values[0]
	for i := range values[1:] {
		values[i+1] = filepath.Join(dir, values[i+1])
	}
	return values[1:], nil
}

func (w *replayWindow) dropped(handle uintptr) {
	defer win(shell32, "DragFinish", handle)
	if w.page != 1 || w.caseOpen || w.busy {
		return
	}
	count := win(shell32, "DragQueryFileW", handle, 0xffffffff, 0, 0)
	paths := make([]string, 0, count)
	for i := uintptr(0); i < count; i++ {
		n := win(shell32, "DragQueryFileW", handle, i, 0, 0)
		buffer := make([]uint16, n+1)
		win(shell32, "DragQueryFileW", handle, i, uintptrFrom(&buffer[0]), n+1)
		paths = append(paths, syscall.UTF16ToString(buffer))
	}
	w.addFiles(paths)
}
func (w *replayWindow) addFiles(paths []string) {
	w.draftName = read(w.fields[83])
	for _, p := range paths {
		add := true
		for _, existing := range w.files {
			if strings.EqualFold(p, existing) {
				add = false
				break
			}
		}
		if add {
			w.files = append(w.files, p)
		}
	}
	w.draft = nil
	w.ranges = nil
	w.render()
}

func (w *replayWindow) checkFiles(files []string, name, zone string) (any, error) {
	const maxSize = 20 << 30
	var total int64
	for _, path := range files {
		stat, e := os.Stat(path)
		if e != nil {
			return nil, e
		}
		if !stat.Mode().IsRegular() || stat.Size() == 0 {
			return nil, fmt.Errorf("파일을 확인하세요: %s", stat.Name())
		}
		total += stat.Size()
		if total > maxSize {
			return nil, errors.New("파일 합계는 20GB 이하여야 합니다")
		}
	}
	var imports []any
	var ids []string
	defer func() {
		for _, key := range ids {
			w.post("import/upload/cancel", Fields{"upload_id": key})
		}
	}()
	for _, path := range files {
		f, e := os.Open(path)
		if e != nil {
			return nil, e
		}
		stat, e := f.Stat()
		if e != nil {
			f.Close()
			return nil, e
		}
		v, e := w.post("import/upload/begin", Fields{"name": stat.Name(), "size": float64(stat.Size())})
		if e != nil {
			f.Close()
			return nil, e
		}
		key := str(v.(Fields)["upload_id"])
		ids = append(ids, key)
		dest, e := w.a.uploadPath(key)
		if e != nil {
			f.Close()
			return nil, e
		}
		dst, e := os.OpenFile(dest+".bin", os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
		if e != nil {
			f.Close()
			return nil, e
		}
		_, e = io.Copy(dst, io.LimitReader(f, stat.Size()+1))
		f.Close()
		closeErr := dst.Close()
		if e != nil {
			return nil, e
		}
		if closeErr != nil {
			return nil, closeErr
		}
		imports = append(imports, Fields{"upload_id": key, "format": "auto", "encoding": "auto"})
	}
	return w.post("import/preview", Fields{"name": name, "timezone": zone, "files": imports})
}
func (w *replayWindow) casePage() {
	if w.caseOpen {
		w.button(80, "Cases 목록", 920, 41, 135, func() { w.caseOpen = false; w.render() })
		w.replayPage(false)
		return
	}
	cases, _ := w.get("cases", nil)
	rows := cases.(Fields)["cases"].([]Fields)
	var names []string
	for _, r := range rows {
		names = append(names, str(r["name"]))
	}
	w.label("저장된 Cases", 160, 42, 400)
	w.list(81, names, 160, 70, 710, 72)
	w.button(82, "선택 열기", 882, 71, 173, func() {
		i := int(send(w.fields[81], 0x188, 0, 0))
		if i >= 0 && i < len(rows) {
			w.action("cases/select", rows[i], func(any) { w.caseOpen = true; w.render() })
		}
	})
	w.label("Cases 추가", 160, 160, 400)
	w.label("케이스 이름", 160, 195, 95)
	w.edit(83, w.draftName, 259, 192, 330, false)
	w.label("시간 설정", 615, 195, 95)
	selectedZone := "+09:00"
	if w.draft != nil {
		selectedZone = str(w.draft["timezone"])
	}
	w.edit(84, selectedZone, 714, 192, 105, false)
	w.button(89, "파일 선택", 831, 190, 110, func() {
		p, e := chooseFiles(w.hwnd)
		if e != nil {
			w.message(e.Error())
		}
		if len(p) > 0 {
			w.addFiles(p)
		}
	})
	w.button(90, "파일 비우기", 947, 190, 108, func() { w.files = nil; w.addFiles(nil) })
	fileNames := make([]string, 0, len(w.files))
	for _, path := range w.files {
		fileNames = append(fileNames, filepath.Base(path))
	}
	if len(fileNames) == 0 {
		fileNames = append(fileNames, "파일을 선택하거나 창에 끌어 놓으세요.")
	}
	w.list(88, fileNames, 160, 229, 710, 76)
	w.button(91, "파일 확인", 882, 229, 173, func() {
		if len(w.files) == 0 {
			w.message("로그 파일을 선택하세요.")
			return
		}
		name, zone := read(w.fields[83]), read(w.fields[84])
		w.draftName = name
		w.async("로그 파일 확인 중…", func() (any, error) { return w.checkFiles(w.files, name, zone) }, func(v any) {
			w.draft = v.(Fields)
			w.ranges = nil
			w.render()
			if w.draft["issues"].(int) > 0 {
				w.message(fmt.Sprintf("읽을 수 없는 로그 %v줄이 있습니다. 연도가 없는 시각은 해석되지 않을 수 있습니다. 읽힌 로그를 사용해 저장할 수 있습니다.", w.draft["issues"]))
			}
		})
	})
	if w.draft == nil {
		return
	}
	w.label(fmt.Sprintf("시간대별 로그 건수 · %v건   그래프에서 범위를 드래그하세요.", w.draft["total"]), 160, 312, 895)
	w.makeGraph(w.draft["density"].(Fields))
	w.label("시작", 160, 479, 42)
	w.edit(85, "", 207, 475, 230, false)
	w.label("종료", 448, 479, 42)
	w.edit(86, "", 496, 475, 230, false)
	w.edit(87, fmt.Sprintf("구간 %d", len(w.ranges)+1), 737, 475, 193, false)
	w.button(92, "구간 추가", 939, 475, 116, func() {
		start, end := read(w.fields[85]), read(w.fields[86])
		lo, e := timestamp(start, kst)
		hi, e2 := timestamp(end, kst)
		name := strings.TrimSpace(read(w.fields[87]))
		if e != nil || e2 != nil || !lo.Before(hi) || name == "" {
			w.message("구간 이름과 시작·종료 시각을 확인하세요.")
			return
		}
		w.draftName = read(w.fields[83])
		w.ranges = append(w.ranges, Fields{"name": name, "start": start, "end": end})
		w.render()
	})
	names = nil
	for _, item := range w.ranges {
		r := item.(Fields)
		names = append(names, fmt.Sprintf("%s · %s ~ %s", r["name"], r["start"], r["end"]))
	}
	w.list(93, names, 160, 520, 710, 110)
	w.button(94, "케이스 저장", 882, 521, 173, func() {
		w.action("import/apply", Fields{"project_id": w.draft["project_id"], "name": read(w.fields[83]), "stages": w.ranges}, func(any) {
			w.draft = nil
			w.files = nil
			w.ranges = nil
			w.draftName = ""
			w.caseOpen = true
			w.render()
		})
	})
	w.button(95, "선택 구간 제거", 882, 558, 173, func() {
		i := int(send(w.fields[93], 0x188, 0, 0))
		if i >= 0 && i < len(w.ranges) {
			w.draftName = read(w.fields[83])
			w.ranges = append(w.ranges[:i], w.ranges[i+1:]...)
			w.render()
		}
	})
}

type graphSelection struct {
	hw, original uintptr
	anchor       int
	dragging     bool
	data         Fields
}

var graphHandler = syscall.NewCallback(graphProc)

func (w *replayWindow) makeGraph(data Fields) {
	h := w.control(96, "Static", "", 0, 160, 338, 895, 126, true)
	old := win(user32, "SetWindowLongPtrW", h, ^uintptr(3), graphHandler)
	w.graph = graphSelection{hw: h, original: old, data: data}
}
func graphProc(h, msg, wp, lp uintptr) uintptr {
	w := nativeWindow
	g := &w.graph
	var bounds rect
	win(user32, "GetClientRect", h, uintptr(unsafe.Pointer(&bounds)))
	x := min(max(0, int(int16(lp))), int(bounds.right))
	switch msg {
	case 0x201:
		g.dragging = true
		g.anchor = x
		win(user32, "SetCapture", h)
		return 0
	case 0x202:
		if g.dragging && bounds.right > 0 {
			g.dragging = false
			win(user32, "ReleaseCapture")
			lo, hi := g.data["start"].(int64), g.data["end"].(int64)
			t := func(pos int) int64 { return lo + (hi-lo)*int64(pos)/int64(bounds.right) }
			start, end := t(min(g.anchor, x)), t(max(g.anchor, x))
			put(w.fields[85], caseTime(start))
			put(w.fields[86], caseTime(max(start+1, end)))
		}
		return 0
	case 0x215:
		g.dragging = false
	case 0xf:
		var paint [80]byte
		p := uintptr(unsafe.Pointer(&paint[0]))
		dc := win(user32, "BeginPaint", h, p)
		fill := func(r rect, brush uintptr) { win(user32, "FillRect", dc, uintptr(unsafe.Pointer(&r)), brush) }
		fill(bounds, 16)
		bars := g.data["counts"].([]int)
		peak := 1
		for _, n := range bars {
			peak = max(peak, n)
		}
		violet := win(gdi32, "CreateSolidBrush", 0xC55B81)
		gray := win(gdi32, "CreateSolidBrush", 0x888888)
		lo, hi := g.data["start"].(int64), g.data["end"].(int64)
		step := g.data["bucket_seconds"].(int64)
		for i, n := range bars {
			if n == 0 {
				continue
			}
			at := lo + int64(i)*step
			left := int32((at - lo) * int64(bounds.right) / (hi - lo))
			right := int32((min(at+step, hi) - lo) * int64(bounds.right) / (hi - lo))
			bar := violet
			for _, item := range w.ranges {
				r := item.(Fields)
				a, _ := timestamp(str(r["start"]), kst)
				b, _ := timestamp(str(r["end"]), kst)
				if a.Unix() < at+step && b.Unix() > at {
					bar = gray
					break
				}
			}
			fill(rect{left, bounds.bottom - max(2, int32(n*bounds.bottomAsInt()/peak)), max(left+1, right-1), bounds.bottom}, bar)
		}
		win(gdi32, "DeleteObject", violet)
		win(gdi32, "DeleteObject", gray)
		win(user32, "EndPaint", h, p)
		return 0
	}
	return win(user32, "CallWindowProcW", g.original, h, msg, wp, lp)
}
func (r rect) bottomAsInt() int { return int(r.bottom) }
