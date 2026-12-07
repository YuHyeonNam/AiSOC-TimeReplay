//go:build windows && nativeui

package main

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"syscall"
	"unsafe"
)

var (
	user32       = syscall.NewLazyDLL("user32.dll")
	gdi32        = syscall.NewLazyDLL("gdi32.dll")
	kernel32     = syscall.NewLazyDLL("kernel32.dll")
	controls32   = syscall.NewLazyDLL("comctl32.dll")
	shell32      = syscall.NewLazyDLL("shell32.dll")
	dialog32     = syscall.NewLazyDLL("comdlg32.dll")
	nativeWindow *replayWindow
)

func win(dll *syscall.LazyDLL, name string, params ...uintptr) uintptr {
	value, _, _ := dll.NewProc(name).Call(params...)
	return value
}
func wstr(value string) uintptr {
	return uintptrFrom(syscall.StringToUTF16Ptr(strings.ReplaceAll(value, "\x00", "")))
}
func send(hwnd, msg, w, l uintptr) uintptr { return win(user32, "SendMessageW", hwnd, msg, w, l) }
func put(hwnd uintptr, value string)       { win(user32, "SetWindowTextW", hwnd, wstr(value)) }
func read(hwnd uintptr) string {
	n := win(user32, "GetWindowTextLengthW", hwnd)
	data := make([]uint16, n+1)
	win(user32, "GetWindowTextW", hwnd, uintptrFrom(&data[0]), n+1)
	return syscall.UTF16ToString(data)
}

type point struct{ X, Y int32 }
type rect struct{ left, top, right, bottom int32 }
type winClass struct {
	size, style                                                uint32
	proc                                                       uintptr
	extraClass, extraWindow                                    int32
	instance, icon, cursor, background, menu, class, smallIcon uintptr
}
type winMessage struct {
	hwnd    uintptr
	message uint32
	w, l    uintptr
	time    uint32
	pos     point
	private uint32
}
type layoutControl struct {
	hwnd, x, y, w, h uintptr
	grow             bool
}
type replayWindow struct {
	a                         *app
	hwnd, instance, font      uintptr
	page                      int
	controls                  []layoutControl
	fields                    map[int]uintptr
	actions                   map[int]func()
	status, service, progress uintptr
	services                  string
	busy                      bool
	pending                   chan func()
	files                     []string
	draft                     Fields
	ranges                    []any
	offset                    int
	graph                     graphSelection
	caseOpen                  bool
	draftName                 string
}

func runWindow(a *app) error {
	w := &replayWindow{a: a, services: "Docker 확인 중 · AiSOC 미연동", pending: make(chan func(), 1)}
	nativeWindow = w
	w.instance = win(kernel32, "GetModuleHandleW", 0)
	w.font = win(gdi32, "GetStockObject", 17)
	win(controls32, "InitCommonControls")
	class := wstr("TimeReplayNative")
	c := winClass{proc: syscall.NewCallback(windowProc), instance: w.instance, cursor: win(user32, "LoadCursorW", 0, 32512), background: 16, class: class}
	c.size = uint32(unsafe.Sizeof(c))
	if win(user32, "RegisterClassExW", uintptr(unsafe.Pointer(&c))) == 0 {
		return fmt.Errorf("Windows 창 클래스를 등록할 수 없습니다")
	}
	w.hwnd = win(user32, "CreateWindowExW", 0, class, wstr("Time Replay"), 0x00CF0000, 0x80000000, 0x80000000, 1100, 800, 0, 0, w.instance, 0)
	if w.hwnd == 0 {
		return fmt.Errorf("Time Replay 창을 열 수 없습니다")
	}
	w.render()
	win(shell32, "DragAcceptFiles", w.hwnd, 1)
	win(user32, "SetTimer", w.hwnd, 1, 500, 0)
	win(user32, "ShowWindow", w.hwnd, 5)
	w.refreshServices()
	var msg winMessage
	for {
		p := uintptr(unsafe.Pointer(&msg))
		rc := int32(win(user32, "GetMessageW", p, 0, 0, 0))
		if rc == 0 {
			return nil
		}
		if rc < 0 {
			return fmt.Errorf("Windows 메시지 처리 오류")
		}
		if msg.message == 0x100 && msg.w == 0x74 {
			w.refreshServices()
			continue
		}
		if win(user32, "IsDialogMessageW", w.hwnd, p) == 0 {
			win(user32, "TranslateMessage", p)
			win(user32, "DispatchMessageW", p)
		}
	}
}

func windowProc(hwnd, msg, wp, lp uintptr) uintptr {
	w := nativeWindow
	switch msg {
	case 2:
		win(user32, "PostQuitMessage", 0)
	case 5:
		w.layout()
	case 0x24:
		info := (*[5]point)(unsafe.Pointer(lp))
		info[3] = point{1090, 795}
	case 0x10:
		if w.busy {
			w.message("작업이 끝난 뒤 창을 닫으세요.")
			return 0
		}
		win(user32, "DestroyWindow", hwnd)
	case 0x111:
		if f := w.actions[int(wp&0xffff)]; f != nil && wp>>16 == 0 && !w.busy {
			f()
		}
	case 0x113:
		w.updateProgress()
	case 0x233:
		w.dropped(wp)
	case 0x8001:
		f := <-w.pending
		w.busy = false
		f()
	default:
		return win(user32, "DefWindowProcW", hwnd, msg, wp, lp)
	}
	return 0
}

func (w *replayWindow) control(id int, class, label string, style, x, y, width, height uintptr, grow bool) uintptr {
	h := win(user32, "CreateWindowExW", 0, wstr(class), wstr(label), 0x50000000|style, x, y, width, height, w.hwnd, uintptr(id), w.instance, 0)
	send(h, 0x30, w.font, 1)
	w.controls = append(w.controls, layoutControl{h, x, y, width, height, grow})
	w.fields[id] = h
	return h
}
func (w *replayWindow) layout() {
	var bounds rect
	win(user32, "GetClientRect", w.hwnd, uintptr(unsafe.Pointer(&bounds)))
	extra := uintptr(max(0, bounds.right-1070))
	for _, c := range w.controls {
		width := c.w
		if c.grow {
			width += extra
		}
		win(user32, "MoveWindow", c.hwnd, c.x, c.y, width, c.h, 1)
	}
}
func (w *replayWindow) label(text string, x, y, width uintptr) uintptr {
	return w.control(0, "Static", text, 0, x, y, width, 24, false)
}
func (w *replayWindow) button(id int, text string, x, y, width uintptr, f func()) {
	w.control(id, "Button", text, 0x10000, x, y, width, 29, false)
	w.actions[id] = f
}
func (w *replayWindow) edit(id int, value string, x, y, width uintptr, password bool) {
	style := uintptr(0x810080)
	if password {
		style |= 0x20
	}
	w.control(id, "Edit", value, style, x, y, width, 26, false)
}
func (w *replayWindow) list(id int, items []string, x, y, width, height uintptr) {
	h := w.control(id, "ListBox", "", 0xA10101, x, y, width, height, false)
	for _, name := range items {
		send(h, 0x180, 0, wstr(name))
	}
	if len(items) > 0 {
		send(h, 0x186, 0, 0)
	}
}
func (w *replayWindow) choice(id int, items []string, x, y, width uintptr) {
	h := w.control(id, "ComboBox", "", 0x210003, x, y, width, 300, false)
	for _, name := range items {
		send(h, 0x143, 0, wstr(name))
	}
	send(h, 0x14e, 0, 0)
}
func (w *replayWindow) textBox(id int, value string, x, y, width, height uintptr) {
	w.control(id, "Edit", value, 0xA10844, x, y, width, height, true)
}
func (w *replayWindow) message(text string) {
	win(user32, "MessageBoxW", w.hwnd, wstr(text), wstr("Time Replay"), 0x40)
}
func (w *replayWindow) confirm(text string) bool {
	return win(user32, "MessageBoxW", w.hwnd, wstr(text), wstr("Time Replay"), 0x124) == 6
}
func (w *replayWindow) async(text string, run func() (any, error), done func(any)) {
	w.busy = true
	put(w.status, text)
	go func() {
		v, err := run()
		w.pending <- func() {
			put(w.status, "")
			if err != nil {
				w.message(err.Error())
				return
			}
			if done != nil {
				done(v)
			}
		}
		win(user32, "PostMessageW", w.hwnd, 0x8001, 0, 0)
	}()
}
func (w *replayWindow) get(path string, query url.Values) (any, error) {
	u := &url.URL{RawQuery: query.Encode()}
	w.a.Lock()
	defer w.a.Unlock()
	return w.a.get(path, &http.Request{URL: u})
}
func (w *replayWindow) post(path string, data Fields) (any, error) {
	w.a.Lock()
	defer w.a.Unlock()
	return w.a.post(path, data, &http.Request{})
}
func (w *replayWindow) action(path string, data Fields, done func(any)) {
	w.async("처리 중…", func() (any, error) { return w.post(path, data) }, done)
}
func (w *replayWindow) refreshServices() {
	if w.busy {
		return
	}
	w.async("연결 상태 확인 중…", func() (any, error) {
		d, _ := w.get("docker-status", nil)
		a, _ := w.get("connection-status", nil)
		docker, aisoc := "Docker 비활성", "AiSOC 미연동"
		if d.(Fields)["running"] == true {
			docker = "Docker 활성"
		}
		if a.(Fields)["connected"] == true {
			aisoc = "AiSOC 연동"
		}
		return docker + " · " + aisoc, nil
	}, func(v any) { w.services = v.(string); put(w.service, w.services) })
}
func (w *replayWindow) updateProgress() {
	if !w.a.TryLock() {
		return
	}
	s := w.a.state
	playStatus := str(s["status"])
	sent, total := s["sent"], s["total"]
	err := str(s["error"])
	reset := w.a.resetState
	resetStatus, resetMessage := str(reset["status"]), str(reset["message"])
	resetProgress := reset["progress"]
	w.a.Unlock()
	if w.progress == 0 {
		return
	}
	names := map[string]string{"idle": "대기", "running": "재생 중", "completed": "완료", "stopped": "중지", "failed": "실패"}
	text := fmt.Sprintf("%s · %v / %v건 %s", names[playStatus], sent, total, err)
	if w.page == 3 && resetStatus != "" {
		text = fmt.Sprintf("초기화 %v%% · %s", resetProgress, resetMessage)
	}
	put(w.progress, text)
}
