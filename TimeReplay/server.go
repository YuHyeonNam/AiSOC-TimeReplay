package main

import (
	"context"
	"crypto/rand"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

//go:embed index.html
var html string

func id() string { var b [16]byte; rand.Read(b[:]); return hex.EncodeToString(b[:]) }

type app struct {
	sync.Mutex
	root, host, nonce string
	home, data        *Dataset
	state, settings   Fields
	tokens            map[string]string
	cancel            context.CancelFunc
	done              chan struct{}
	start             time.Time
	selected, pending string
	candidate         *Dataset
	project           Project
	admin             string
	resetTicket       *resetPlan
	resetState        Fields
	resetting         chan struct{}
}

func writeJSON(path string, v any) error {
	b, e := json.Marshal(v)
	if e != nil {
		return e
	}
	t, e := os.CreateTemp(filepath.Dir(path), ".tmp")
	if e != nil {
		return e
	}
	defer os.Remove(t.Name())
	_, e = t.Write(b)
	closeErr := t.Close()
	if e != nil {
		return e
	}
	if closeErr != nil {
		return closeErr
	}
	return os.Rename(t.Name(), path)
}
func readJSON(path string, v any) error {
	b, e := os.ReadFile(path)
	if e != nil {
		return e
	}
	return json.Unmarshal(b, v)
}
func newApp(root, host, scenario string) (*app, error) {
	data, e := loadDataset(scenario)
	if e != nil {
		return nil, e
	}
	a := &app{root: root, host: host, nonce: id(), home: data, data: data, state: Fields{"status": "idle", "sent": 0, "total": 0}, settings: Fields{"api_url": "http://127.0.0.1:3000/api/v1", "ingest_url": "http://127.0.0.1:8081"}, tokens: map[string]string{}}
	var pointer Fields
	if readJSON(filepath.Join(a.imports(), "active-project.json"), &pointer) == nil {
		parts := strings.Split(filepath.ToSlash(str(pointer["project"])), "/")
		if len(parts) == 3 && parts[0] == "projects" && keyRE.MatchString(parts[1]) && parts[2] == "project.json" {
			if _, err := os.Stat(filepath.Join(a.projects(), parts[1], "saved-case")); err == nil {
				a.selected = parts[1]
			}
		}
	}
	e = os.MkdirAll(a.runs(), 0700)
	return a, e
}
func (a *app) runs() string { return filepath.Join(a.root, "runs") }
func (d *Dataset) catalog() Fields {
	counts := map[string]int{}
	for _, f := range d.Files {
		counts[str(f["id"])] = f["count"].(int)
	}
	return Fields{"name": d.Name, "total": len(d.Events), "stages": d.Stages, "files": d.Files, "by_source": counts, "issues": d.Issues, "display_timezone": "KST", "manifest": d.Files}
}
func (d *Dataset) selectEvents(stage string) ([]Event, error) {
	if stage == "" || stage == "all" {
		return d.Events, nil
	}
	for _, s := range d.Stages {
		if s.ID == stage {
			i := sort.Search(len(d.Events), func(i int) bool { return !d.Events[i].Stamp.Before(s.From) })
			j := sort.Search(len(d.Events), func(i int) bool { return !d.Events[i].Stamp.Before(s.Until) })
			return d.Events[i:j], nil
		}
	}
	return nil, errors.New("알 수 없는 구간입니다")
}
func jsonCall(ctx context.Context, endpoint, token string, body any) (Fields, error) {
	var rd io.Reader
	method := "GET"
	if body != nil {
		method = "POST"
		b, e := json.Marshal(body)
		if e != nil {
			return nil, e
		}
		rd = strings.NewReader(string(b))
	}
	req, e := http.NewRequestWithContext(ctx, method, endpoint, rd)
	if e != nil {
		return nil, e
	}
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	client := http.Client{Timeout: 20 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, e := client.Do(req)
	if e != nil {
		return nil, errors.New("수신 서버 연결 실패")
	}
	defer res.Body.Close()
	if res.StatusCode/100 != 2 {
		return nil, fmt.Errorf("HTTP %d", res.StatusCode)
	}
	var result Fields
	e = json.NewDecoder(io.LimitReader(res.Body, 8<<20)).Decode(&result)
	return result, e
}
func (a *app) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if r.Host != a.host {
		http.Error(w, "localhost only", 403)
		return
	}
	if r.Method == "POST" && (r.Header.Get("X-Replay-Key") != a.nonce || (r.Header.Get("Origin") != "" && r.Header.Get("Origin") != "http://"+a.host)) {
		http.Error(w, "invalid origin", 403)
		return
	}
	w.Header().Set("Cache-Control", "no-store")
	if r.URL.Path == "/" && r.Method == "GET" {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("X-Frame-Options", "DENY")
		io.WriteString(w, strings.ReplaceAll(html, "__NONCE__", a.nonce))
		return
	}
	p := strings.TrimPrefix(r.URL.Path, "/api/")
	var v any
	var e error
	if r.Method == "GET" {
		v, e = a.readRequest(p, r)
	} else if r.Method == "POST" && p == "import/upload/chunk" {
		a.Lock()
		v, e = a.chunk(r)
		a.Unlock()
	} else if r.Method == "POST" {
		var b Fields
		if e = json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<20)).Decode(&b); e == nil {
			if p == "docker/discover" {
				v, e = discoverDocker(str(b["docker_context"]))
			} else {
				a.Lock()
				v, e = a.post(p, b, r)
				a.Unlock()
			}
		}
	} else {
		e = errors.New("unsupported method")
	}
	w.Header().Set("Content-Type", "application/json")
	if e != nil {
		w.WriteHeader(400)
		v = Fields{"error": e.Error()}
	}
	json.NewEncoder(w).Encode(v)
}
func (a *app) readRequest(path string, r *http.Request) (any, error) {
	switch {
	case path == "connection-status":
		a.Lock()
		configured, endpoint := len(a.tokens) > 0, str(a.settings["ingest_url"])
		a.Unlock()
		return probeConnection(r.Context(), configured, endpoint), nil
	case path == "docker-status", path == "history", strings.HasPrefix(path, "history/"):
		return a.get(path, r)
	}
	a.Lock()
	defer a.Unlock()
	return a.get(path, r)
}
func probeConnection(ctx context.Context, configured bool, endpoint string) Fields {
	if !configured {
		return Fields{"connected": false}
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	x, err := jsonCall(ctx, endpoint+"/readyz", "", nil)
	return Fields{"connected": err == nil && x["kafka"] == true}
}
func (a *app) get(p string, r *http.Request) (any, error) {
	switch p {
	case "catalog":
		return a.data.catalog(), nil
	case "state":
		v := Fields{}
		for k, x := range a.state {
			v[k] = x
		}
		if a.cancel != nil {
			sec := time.Since(a.start).Seconds()
			v["elapsed_seconds"] = sec
			if n, ok := v["sent"].(int); ok && sec > 0 {
				v["events_per_second"] = float64(n) / sec
			}
		}
		return v, nil
	case "original-events":
		q := r.URL.Query()
		events, e := a.data.selectEvents(q.Get("stage"))
		if e != nil {
			return nil, e
		}
		counts := map[string]int{}
		page := []Event{}
		i, total := 0, 0
		offset, _ := strconv.Atoi(q.Get("offset"))
		term := strings.ToLower(q.Get("q"))
		for _, v := range events {
			if term != "" && !strings.Contains(strings.ToLower(v.Raw), term) {
				continue
			}
			counts[v.Source]++
			total++
			if k := q.Get("source"); k != "" && k != v.Source {
				continue
			}
			if i >= offset && len(page) < 30 {
				page = append(page, v)
			}
			i++
		}
		return Fields{"records": page, "source_counts": counts, "stage_total": total, "total": i}, nil
	case "config-status":
		v := Fields{}
		for k, x := range a.settings {
			v[k] = x
		}
		v["tokens_ready"] = len(a.tokens) == 2
		return v, nil
	case "connection-status":
		return probeConnection(r.Context(), len(a.tokens) > 0, str(a.settings["ingest_url"])), nil
	case "docker-status":
		ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
		defer cancel()
		cmd := exec.CommandContext(ctx, dockerExe(), "info", "--format", "{{.OSType}}")
		cmd.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
		e := cmd.Run()
		return Fields{"active": e == nil, "running": e == nil}, nil
	case "history":
		runs := []Fields{}
		tot := Fields{}
		rpl, acc, preview := 0, 0, 0
		paths, _ := filepath.Glob(filepath.Join(a.runs(), "*", "history.json"))
		sort.Sort(sort.Reverse(sort.StringSlice(paths)))
		for _, path := range paths {
			var h Fields
			if readJSON(path, &h) == nil {
				runs = append(runs, h)
				n, _ := h["sent"].(float64)
				rpl += int(n)
				if h["mode"] == "live" {
					acc += int(n)
				} else {
					preview += int(n)
				}
			}
		}
		tot = Fields{"runs": len(runs), "replayed": rpl, "aisoc_accepted": acc, "preview_replayed": preview}
		return Fields{"runs": runs, "totals": tot}, nil
	case "cases":
		return a.listCases()
	case "aisoc-reset/status":
		if a.resetState != nil {
			return a.resetState, nil
		}
		return Fields{"status": "idle", "busy": false}, nil
	}
	if strings.HasPrefix(p, "history/") {
		return a.historyRows(strings.TrimPrefix(p, "history/"), r)
	}
	return nil, fmt.Errorf("지원되지 않는 경로 %s", p)
}
func (a *app) post(p string, b Fields, r *http.Request) (any, error) {
	if a.resetting != nil {
		return nil, errors.New("초기화 진행 중입니다")
	}
	switch p {
	case "docker/discover":
		return discoverDocker(str(b["docker_context"]))
	case "aisoc-reset/preview", "aisoc-reset/start":
		return a.resetRequest(p, b)
	case "config":
		if a.cancel != nil {
			return nil, errors.New("재생 중입니다")
		}
		for _, k := range []string{"ingest_url", "api_url"} {
			if v, ok := b[k].(string); ok {
				u, e := url.Parse(v)
				if e != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil {
					return nil, errors.New("잘못된 주소")
				}
			}
		}
		changed := false
		for _, k := range []string{"ingest_url", "api_url", "docker_context", "docker_project"} {
			if v, ok := b[k].(string); ok {
				if str(a.settings[k]) != strings.TrimRight(v, "/") {
					changed = true
				}
				a.settings[k] = strings.TrimRight(v, "/")
			}
		}
		if changed {
			a.admin = ""
			a.resetTicket = nil
			a.tokens = map[string]string{}
		}
		return Fields{"saved": true}, nil
	case "history/delete", "history/clear":
		return a.removeHistory(str(b["session"]), p == "history/clear")
	case "reset":
		if a.cancel != nil {
			a.cancel()
		} else {
			a.state = Fields{"status": "idle", "sent": 0, "total": 0}
		}
		return a.state, nil
	case "login":
		if _, e := a.post("config", b, r); e != nil {
			return nil, e
		}
		base := str(a.settings["api_url"])
		x, e := jsonCall(r.Context(), base+"/auth/login", "", Fields{"email": b["email"], "password": b["password"]})
		if e != nil {
			return nil, e
		}
		auth := str(x["access_token"])
		if auth == "" {
			return nil, errors.New("로그인 실패")
		}
		tokens := map[string]string{}
		for _, k := range []string{"syslog", "leef-syslog"} {
			if a.tokens[k] != "" {
				tokens[k] = a.tokens[k]
				continue
			}
			x, e = jsonCall(r.Context(), base+"/inbox/tokens", auth, Fields{"template_id": k, "label": "증적 수집 " + k})
			if e != nil {
				return nil, e
			}
			tokens[k] = str(x["token"])
			if tokens[k] == "" {
				return nil, errors.New("수집 토큰이 없습니다")
			}
		}
		a.admin = auth
		a.tokens = tokens
		return Fields{"ready": true}, nil
	case "start":
		return a.play(b)
	case "stop":
		if a.cancel != nil {
			a.cancel()
		}
		return a.state, nil
	}
	return a.casePost(p, b)
}
