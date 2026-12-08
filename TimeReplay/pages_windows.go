//go:build windows && nativeui

package main

import (
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"time"
)

func (w *replayWindow) render() {
	for _, c := range w.controls {
		win(user32, "DestroyWindow", c.hwnd)
	}
	w.controls = nil
	w.fields = map[int]uintptr{}
	w.actions = map[int]func(){}
	for i, title := range []string{"홈", "Cases", "기록", "설정"} {
		w.button(10+i, title, 20, 32+uintptr(i)*42, 120, func() {
			if i == 1 && w.page != 1 {
				w.caseOpen = false
			}
			w.page = i
			w.offset = 0
			if i == 0 {
				w.action("cases/select", Fields{"id": "example"}, func(any) { w.render() })
				return
			}
			w.render()
		})
	}
	w.service = w.label(w.services, 650, 16, 325)
	w.button(15, "새로고침", 976, 10, 80, w.refreshServices)
	w.status = w.label("", 160, 695, 890)
	w.progress = w.label("", 160, 659, 892)
	w.label("v1.0", 24, 695, 50)
	switch w.page {
	case 0:
		w.replayPage(true)
	case 1:
		w.casePage()
	case 2:
		w.historyPage()
	case 3:
		w.settingsPage()
	}
	w.layout()
	w.updateProgress()
}

func (w *replayWindow) replayPage(home bool) {
	heading := "구간 선택"
	if home {
		heading = "공격 단계 선택"
	}
	w.label(heading, 160, 39, 450)
	w.a.Lock()
	d := w.a.data
	if home {
		d = w.a.home
	}
	stages := append([]Stage(nil), d.Stages...)
	files := append([]Fields(nil), d.Files...)
	summary := fmt.Sprintf("로그 %d건 · 파일 %d개 · 파싱 확인 %d줄", len(d.Events), len(files), d.Issues)
	w.a.Unlock()
	w.label(summary, 160, 66, 680)
	titles := []string{"전체 재생"}
	for _, stage := range stages {
		titles = append(titles, fmt.Sprintf("%s   %s ~ %s   %d건", stage.Name, stage.From.In(kst).Format("15:04:05"), stage.Until.In(kst).Format("15:04:05"), stage.Count))
	}
	w.list(30, titles, 160, 94, 895, 143)
	w.label("전송 모드", 160, 252, 90)
	w.choice(31, []string{"미리보기", "AiSOC"}, 249, 249, 120)
	w.label("배속", 390, 252, 50)
	w.choice(32, []string{"1000", "100", "10", "1"}, 442, 249, 90)
	stageID := func() string {
		idx := int(send(w.fields[30], 0x188, 0, 0))
		if idx > 0 && idx <= len(stages) {
			return stages[idx-1].ID
		}
		return "all"
	}
	w.button(33, "선택 구간 재생", 552, 248, 120, func() {
		mode := "preview"
		if send(w.fields[31], 0x147, 0, 0) == 1 {
			mode = "live"
		}
		speed, _ := strconv.ParseFloat(read(w.fields[32]), 64)
		w.action("start", Fields{"stage": stageID(), "mode": mode, "speed": speed}, nil)
	})
	w.button(34, "중지", 684, 248, 75, func() { w.action("stop", nil, nil) })
	w.label("원본 로그 검색", 160, 300, 135)
	w.edit(35, "", 292, 295, 274, false)
	sources := []string{"모든 파일"}
	for _, f := range files {
		sources = append(sources, fmt.Sprintf("%s · %v건", f["name"], f["count"]))
	}
	w.choice(36, sources, 577, 295, 245)
	view := func() {
		idx := int(send(w.fields[36], 0x147, 0, 0))
		q := url.Values{"stage": {stageID()}, "q": {read(w.fields[35])}, "offset": {strconv.Itoa(w.offset)}}
		if idx > 0 && idx <= len(files) {
			q.Set("source", str(files[idx-1]["id"]))
		}
		w.async("원본 로그 확인 중…", func() (any, error) { return w.get("original-events", q) }, func(v any) {
			data := v.(Fields)
			var b strings.Builder
			fmt.Fprintf(&b, "검색 결과 %v건\r\n\r\n", data["total"])
			for _, ev := range data["records"].([]Event) {
				fmt.Fprintf(&b, "%s  %s · %d–%d행\r\n%s\r\n\r\n", ev.Stamp.In(kst).Format("2006-01-02 15:04:05"), ev.File, ev.First, ev.Last, windowsLines(ev.Raw))
			}
			put(w.fields[40], b.String())
			win(user32, "EnableWindow", w.fields[38], boolParam(w.offset > 0))
			win(user32, "EnableWindow", w.fields[39], boolParam(w.offset+30 < data["total"].(int)))
		})
	}
	w.button(37, "로그 보기", 832, 294, 84, func() { w.offset = 0; view() })
	w.button(38, "이전", 922, 294, 61, func() { w.offset = max(0, w.offset-30); view() })
	w.button(39, "다음", 990, 294, 65, func() { w.offset += 30; view() })
	for _, id := range []int{38, 39} {
		win(user32, "EnableWindow", w.fields[id], 0)
	}
	w.textBox(40, "", 160, 332, 895, 310)
}

func windowsLines(s string) string {
	return strings.ReplaceAll(strings.ReplaceAll(s, "\r\n", "\n"), "\n", "\r\n")
}
func boolParam(v bool) uintptr {
	if v {
		return 1
	}
	return 0
}
func (w *replayWindow) historyPage() {
	v, _ := w.get("history", nil)
	rows := v.(Fields)["runs"].([]Fields)
	titles := make([]string, 0, len(rows))
	for _, h := range rows {
		titles = append(titles, fmt.Sprintf("%s   %s   %v / %v건   %s", str(h["started_at"]), str(h["stage_name"]), h["sent"], h["total"], str(h["status"])))
	}
	w.label("재생 기록", 160, 45, 500)
	w.list(50, titles, 160, 80, 895, 165)
	selected := func() string {
		i := int(send(w.fields[50], 0x188, 0, 0))
		if i >= 0 && i < len(rows) {
			return str(rows[i]["session"])
		}
		return ""
	}
	view := func() {
		key := selected()
		if key == "" {
			return
		}
		q := url.Values{"offset": {strconv.Itoa(w.offset)}}
		w.async("기록 확인 중…", func() (any, error) { return w.get("history/"+key, q) }, func(v any) {
			data := v.(Fields)
			var b strings.Builder
			for _, row := range data["records"].([]Fields) {
				fmt.Fprintf(&b, "%s · %s\r\n%s\r\n\r\n", str(row["original_time"]), str(row["source_file"]), windowsLines(str(row["original"])))
			}
			put(w.fields[51], b.String())
			win(user32, "EnableWindow", w.fields[53], boolParam(w.offset > 0))
			win(user32, "EnableWindow", w.fields[54], boolParam(data["has_more"] == true))
		})
	}
	w.textBox(51, "", 160, 293, 895, 350)
	w.button(52, "보기", 160, 255, 90, func() { w.offset = 0; view() })
	w.button(53, "이전", 260, 255, 76, func() { w.offset = max(0, w.offset-50); view() })
	w.button(54, "다음", 346, 255, 76, func() { w.offset += 50; view() })
	for _, id := range []int{53, 54} {
		win(user32, "EnableWindow", w.fields[id], 0)
	}
	w.button(55, "선택 기록 삭제", 432, 255, 115, func() {
		if key := selected(); key != "" && w.confirm("선택한 재생 기록을 삭제할까요?") {
			w.action("history/delete", Fields{"session": key}, func(any) { w.render() })
		}
	})
}

func (w *replayWindow) settingsPage() {
	v, _ := w.get("config-status", nil)
	cfg := v.(Fields)
	w.label("AiSOC 연결", 160, 44, 500)
	labels := []string{"API 주소", "수신 주소", "Docker 컨텍스트", "Docker 프로젝트", "이메일", "비밀번호"}
	values := []string{str(cfg["api_url"]), str(cfg["ingest_url"]), str(cfg["docker_context"]), str(cfg["docker_project"]), "admin@aisoc.internal", ""}
	for i, label := range labels {
		y := uintptr(81 + i*37)
		w.label(label, 160, y, 155)
		w.edit(60+i, values[i], 320, y, 500, i == 5)
	}
	w.button(66, "Docker 환경 찾기", 160, 312, 150, func() {
		w.action("docker/discover", Fields{"docker_context": read(w.fields[62])}, func(v any) {
			out := v.(Fields)
			items := out["environments"].([]Fields)
			if len(items) == 0 {
				w.message("실행 중인 AiSOC 환경을 찾지 못했습니다.")
				return
			}
			selected := items[0]
			for _, env := range items {
				if str(env["project"]) == read(w.fields[63]) || str(env["project"]) == "aisoc" {
					selected = env
					break
				}
			}
			for i, k := range []string{"api_url", "ingest_url", "selected_context", "project"} {
				item := selected
				if i == 2 {
					item = out
				}
				put(w.fields[60+i], str(item[k]))
			}
		})
	})
	w.button(67, "로그인 및 연동", 324, 312, 145, func() {
		b := Fields{}
		for i, key := range []string{"api_url", "ingest_url", "docker_context", "docker_project", "email", "password"} {
			b[key] = strings.TrimSpace(read(w.fields[60+i]))
		}
		b["password"] = read(w.fields[65])
		w.action("login", b, func(any) { put(w.fields[65], ""); w.refreshServices() })
	})
	cases, _ := w.get("cases", nil)
	rows := cases.(Fields)["cases"].([]Fields)
	names := make([]string, 0, len(rows))
	for _, r := range rows {
		names = append(names, str(r["name"]))
	}
	w.label("Cases 관리", 160, 367, 500)
	w.list(68, names, 160, 396, 525, 113)
	w.edit(69, "", 700, 396, 350, false)
	caseID := func() string {
		i := int(send(w.fields[68], 0x188, 0, 0))
		if i >= 0 && i < len(rows) {
			return str(rows[i]["id"])
		}
		return ""
	}
	w.button(70, "이름 바꾸기", 700, 431, 104, func() {
		if key := caseID(); key != "" {
			w.action("cases/rename", Fields{"id": key, "name": read(w.fields[69])}, func(any) { w.render() })
		}
	})
	w.button(71, "삭제", 818, 431, 82, func() {
		if key := caseID(); key != "" && w.confirm("선택한 케이스를 삭제할까요?") {
			w.action("cases/delete", Fields{"id": key}, func(any) { w.render() })
		}
	})
	w.button(72, "폴더 열기", 912, 431, 120, func() { w.action("cases/open-folder", nil, nil) })
	w.label("AiSOC 데이터 관리", 160, 532, 500)
	w.button(73, "AiSOC 데이터 초기화", 160, 560, 195, func() {
		w.action("aisoc-reset/preview", nil, func(v any) {
			p := v.(Fields)
			c := p["counts"].(Fields)
			text := fmt.Sprintf("백업 후 AiSOC 데이터를 삭제할까요?\n이벤트 %v건 · 경보 %v건 · 케이스 %v건", c["events"], c["alerts"], c["cases"])
			if w.confirm(text) {
				w.action("aisoc-reset/start", Fields{"ticket": p["ticket"], "confirmation": "INITIALIZE_AISOC"}, nil)
			}
		})
	})
}

func caseTime(epoch int64) string { return time.Unix(epoch, 0).In(kst).Format(time.RFC3339) }
