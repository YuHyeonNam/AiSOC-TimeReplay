package main

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

var keyRE = regexp.MustCompile("^[0-9a-f]{32}$")

type Project struct {
	Name     string           `json:"name"`
	Timezone string           `json:"timezone"`
	Files    []map[string]any `json:"files"`
	Stages   []Stage          `json:"stages"`
}

func (a *app) imports() string  { return filepath.Join(a.root, "imports") }
func (a *app) projects() string { return filepath.Join(a.imports(), "projects") }
func (a *app) listCases() (Fields, error) {
	rows := []Fields{}
	matches, _ := filepath.Glob(filepath.Join(a.projects(), "*", "saved-case"))
	for _, m := range matches {
		var p Project
		if readJSON(filepath.Join(filepath.Dir(m), "project.json"), &p) == nil {
			rows = append(rows, Fields{"id": filepath.Base(filepath.Dir(m)), "name": p.Name})
		}
	}
	return Fields{"cases": rows, "selected": a.selected}, nil
}
func (a *app) uploadPath(k string) (string, error) {
	if !keyRE.MatchString(k) {
		return "", errors.New("업로드 ID 오류")
	}
	return filepath.Join(a.imports(), "uploads", k), nil
}
func (a *app) chunk(r *http.Request) (any, error) {
	p, e := a.uploadPath(r.Header.Get("X-Upload-Id"))
	if e != nil {
		return nil, e
	}
	var m struct{ Size int64 }
	if e = readJSON(p+".json", &m); e != nil {
		return nil, e
	}
	off, e := strconv.ParseInt(r.Header.Get("X-Upload-Offset"), 10, 64)
	if e != nil || off < 0 || r.ContentLength <= 0 || r.ContentLength > 16<<20 || off+r.ContentLength > m.Size {
		return nil, errors.New("잘못된 조각")
	}
	f, e := os.OpenFile(p+".bin", os.O_WRONLY|os.O_CREATE, 0600)
	if e != nil {
		return nil, e
	}
	defer f.Close()
	pos, e := f.Seek(0, io.SeekEnd)
	if e != nil || pos != off {
		return nil, errors.New("파일 위치 불일치")
	}
	n, e := io.CopyN(f, r.Body, r.ContentLength)
	if e != nil {
		f.Truncate(off)
		return nil, e
	}
	return Fields{"received": pos + n}, nil
}
func detect(s string) string {
	switch {
	case accessRE.MatchString(s):
		return "access"
	case auditRE.MatchString(s):
		return "audit"
	case strings.HasPrefix(s, "[") && strings.Contains(s, "] ["):
		return "error"
	case strings.HasPrefix(s, "{") && strings.Contains(s, "\"agent\"") && strings.Contains(s, "\"rule\""):
		return "wazuh"
	case strings.HasPrefix(s, "{"):
		return "json"
	case len(s) > 17 && s[8] == ' ' && s[17] == ',':
		return "database"
	case strings.Contains(s, ","):
		return "csv"
	default:
		return "text"
	}
}
func (a *app) readCase(k string) (*Dataset, Project, error) {
	var p Project
	if !keyRE.MatchString(k) {
		return nil, p, errors.New("케이스 ID 오류")
	}
	dir := filepath.Join(a.projects(), k)
	e := readJSON(filepath.Join(dir, "project.json"), &p)
	if e != nil {
		return nil, p, e
	}
	tz, e := time.Parse("-07:00", p.Timezone)
	if e != nil {
		return nil, p, e
	}
	d := &Dataset{Name: p.Name}
	for _, m := range p.Files {
		rel := str(m["path"])
		if !filepath.IsLocal(filepath.FromSlash(rel)) {
			return nil, p, errors.New("invalid path")
		}
		f, e := os.Open(filepath.Join(dir, rel))
		if e != nil {
			return nil, p, e
		}
		rd, err := decoded(f, str(m["encoding"]))
		if err != nil {
			f.Close()
			return nil, p, err
		}
		kind := str(m["format"])
		if kind == "auto" || kind == "" {
			first, _ := rd.Peek(4096)
			kind = detect(strings.TrimSpace(strings.SplitN(strings.TrimPrefix(string(first), "\ufeff"), "\n", 2)[0]))
		}
		ev, issues, e := parseInput(rd, str(m["id"]), str(m["name"]), kind, tz.Location(), m)
		f.Close()
		if e != nil {
			return nil, p, e
		}
		d.Issues += issues
		d.Files = append(d.Files, Fields{"id": m["id"], "name": m["name"], "count": len(ev), "format": kind})
		d.Events = append(d.Events, ev...)
	}
	sort.SliceStable(d.Events, func(i, j int) bool { return d.Events[i].Stamp.Before(d.Events[j].Stamp) })
	if len(d.Events) == 0 {
		return nil, p, errors.New("읽을 수 있는 이벤트가 없습니다")
	}
	st := p.Stages
	if len(st) == 0 {
		st = []Stage{{Name: "불러온 로그", Start: d.Events[0].Stamp.Format(time.RFC3339Nano), End: d.Events[len(d.Events)-1].Stamp.Add(time.Microsecond).Format(time.RFC3339Nano)}}
	}
	for i, s := range st {
		s.ID = fmt.Sprintf("imported_%d", i+1)
		s.From, e = timestamp(s.Start, tz.Location())
		if e != nil {
			return nil, p, e
		}
		s.Until, e = timestamp(s.End, tz.Location())
		if e != nil || !s.From.Before(s.Until) {
			return nil, p, errors.New("잘못된 구간")
		}
		s.Count = 0
		for _, v := range d.Events {
			if !v.Stamp.Before(s.From) && v.Stamp.Before(s.Until) {
				s.Count++
			}
		}
		d.Stages = append(d.Stages, s)
	}
	return d, p, nil
}
func caseCatalog(d *Dataset, p Project, k string) Fields {
	v := d.catalog()
	v["imported"] = true
	v["project_id"] = k
	v["timezone"] = p.Timezone
	v["editable_stages"] = p.Stages
	v["first_time"] = d.Events[0].Stamp
	v["last_time"] = d.Events[len(d.Events)-1].Stamp
	v["issue_samples"] = []Fields{}
	samples := []Fields{}
	for _, ev := range d.Events[:min(5, len(d.Events))] {
		samples = append(samples, Fields{"time": ev.Stamp, "original": ev.Raw, "fields": ev.Fields})
	}
	v["samples"] = samples
	return v
}
func density(d *Dataset, lo, hi int64) Fields {
	if lo == 0 {
		lo = d.Events[0].Stamp.Unix()
	}
	if hi <= lo {
		hi = d.Events[len(d.Events)-1].Stamp.Unix() + 1
	}
	step := (hi - lo + 179) / 180
	if step < 1 {
		step = 1
	}
	n := (hi - lo + step - 1) / step
	counts := make([]int, n)
	by := map[string][]int{}
	for _, file := range d.Files {
		by[str(file["id"])] = make([]int, n)
	}
	for _, v := range d.Events {
		s := v.Stamp.Unix()
		if s < lo || s >= hi {
			continue
		}
		i := (s - lo) / step
		counts[i]++
		if by[v.Source] == nil {
			by[v.Source] = make([]int, n)
		}
		by[v.Source][i]++
	}
	return Fields{"start": lo, "end": hi, "bucket_seconds": step, "counts": counts, "by_source": by}
}
func (a *app) casePost(path string, b Fields) (any, error) {
	if path == "cases/select" && str(b["id"]) == "example" && a.data == a.home {
		return a.home.catalog(), nil
	}
	if a.cancel != nil {
		return nil, errors.New("재생 완료 후 다시 시도하세요")
	}
	k := str(b["id"])
	if k == "" {
		k = str(b["project_id"])
	}
	dir := filepath.Join(a.projects(), k)
	switch path {
	case "import/upload/begin":
		name := str(b["name"])
		size, _ := b["size"].(float64)
		if !filepath.IsLocal(name) || filepath.Base(name) != name || strings.ContainsAny(name, "/:\\") || size <= 0 || size > 20<<30 {
			return nil, errors.New("잘못된 파일")
		}
		tok := id()
		p, _ := a.uploadPath(tok)
		if e := os.MkdirAll(filepath.Dir(p), 0700); e != nil {
			return nil, e
		}
		return Fields{"upload_id": tok}, writeJSON(p+".json", Fields{"size": size, "name": name})
	case "import/upload/progress", "import/upload/cancel":
		p, e := a.uploadPath(str(b["upload_id"]))
		if e != nil {
			return nil, e
		}
		if strings.HasSuffix(path, "cancel") {
			os.Remove(p + ".bin")
			os.Remove(p + ".json")
			return Fields{"cancelled": true}, nil
		}
		st, e := os.Stat(p + ".bin")
		if os.IsNotExist(e) {
			return Fields{"received": 0}, nil
		}
		if e != nil {
			return nil, e
		}
		return Fields{"received": st.Size()}, nil
	case "import/preview", "import/preview/start":
		return a.preview(b, strings.HasSuffix(path, "start"))
	case "import/preview/status":
		if str(b["job_id"]) != a.pending || a.candidate == nil {
			return nil, errors.New("파일 확인이 필요합니다")
		}
		v := caseCatalog(a.candidate, a.project, a.pending)
		v["density"] = density(a.candidate, 0, 0)
		return Fields{"status": "completed", "result": v}, nil
	case "import/density":
		if k != a.pending || a.candidate == nil {
			return nil, errors.New("파일 확인이 필요합니다")
		}
		lo, _ := b["start"].(float64)
		hi, _ := b["end"].(float64)
		return density(a.candidate, int64(lo), int64(hi)), nil
	case "cases/open-folder":
		if e := os.MkdirAll(a.projects(), 0700); e != nil {
			return nil, e
		}
		return Fields{"opened": true}, exec.Command("explorer.exe", a.projects()).Start()
	case "cases/select":
		if k == "example" {
			a.data = a.home
			return a.home.catalog(), nil
		}
	}
	if !keyRE.MatchString(k) {
		return nil, errors.New("케이스 ID를 확인하세요")
	}
	conf := filepath.Join(dir, "project.json")
	var p Project
	if e := readJSON(conf, &p); e != nil {
		return nil, e
	}
	marker := filepath.Join(dir, "saved-case")
	if path != "import/apply" {
		if _, e := os.Stat(marker); e != nil {
			return nil, e
		}
	}
	switch path {
	case "cases/select":
		d, p, e := a.readCase(k)
		if e != nil {
			return nil, e
		}
		if e := writeJSON(filepath.Join(a.imports(), "active-project.json"), Fields{"project": "projects/" + k + "/project.json"}); e != nil {
			return nil, e
		}
		a.data = d
		a.selected = k
		return caseCatalog(d, p, k), nil
	case "cases/delete":
		if e := os.Rename(marker, filepath.Join(dir, "deleted-case")); e != nil {
			return nil, e
		}
		if a.selected == k {
			a.selected = ""
			a.data = a.home
		}
		return Fields{"id": k}, nil
	case "cases/rename":
		p.Name = strings.TrimSpace(str(b["name"]))
		if p.Name == "" {
			return nil, errors.New("이름을 입력하세요")
		}
		if e := writeJSON(conf, p); e != nil {
			return nil, e
		}
		if a.selected == k && a.data != a.home {
			a.data.Name = p.Name
		}
		return Fields{"id": k, "name": p.Name}, nil
	case "import/apply", "cases/stages":
		if path == "import/apply" && (a.pending != k || a.candidate == nil) {
			return nil, errors.New("파일 확인이 필요합니다")
		}
		if v := str(b["name"]); v != "" {
			p.Name = v
		}
		if raw, ok := b["stages"].([]any); ok {
			p.Stages = nil
			for _, x := range raw {
				m, _ := x.(map[string]any)
				st := Stage{Name: str(m["name"]), Start: str(m["start"]), End: str(m["end"])}
				start, er := timestamp(st.Start, kst)
				end, ee := timestamp(st.End, kst)
				if er != nil || ee != nil || !start.Before(end) {
					return nil, errors.New("구간 시각을 확인하세요")
				}
				p.Stages = append(p.Stages, st)
			}
		}
		if e := writeJSON(conf, p); e != nil {
			return nil, e
		}
		d, p, e := a.readCase(k)
		if e != nil {
			return nil, e
		}
		if e = os.WriteFile(marker, nil, 0600); e != nil {
			return nil, e
		}
		if e := writeJSON(filepath.Join(a.imports(), "active-project.json"), Fields{"project": "projects/" + k + "/project.json"}); e != nil {
			return nil, e
		}
		a.data = d
		a.selected = k
		return caseCatalog(d, p, k), nil
	}
	return nil, fmt.Errorf("지원되지 않는 경로 %s", path)
}
func (a *app) preview(b Fields, job bool) (any, error) {
	key := id()
	dir := filepath.Join(a.projects(), key)
	if e := os.MkdirAll(filepath.Join(dir, "files"), 0700); e != nil {
		return nil, e
	}
	p := Project{Name: str(b["name"]), Timezone: str(b["timezone"])}
	if p.Timezone == "" {
		p.Timezone = "+09:00"
	}
	if p.Name == "" {
		p.Name = "불러온 로그"
	}
	arr, _ := b["files"].([]any)
	var total int64
	for i, item := range arr {
		m, ok := item.(map[string]any)
		if !ok {
			return nil, errors.New("invalid file")
		}
		f, e := a.uploadPath(str(m["upload_id"]))
		if e != nil {
			return nil, e
		}
		var meta struct {
			Name string
			Size int64
		}
		if e = readJSON(f+".json", &meta); e != nil {
			return nil, e
		}
		st, e := os.Stat(f + ".bin")
		if e != nil || st.Size() != meta.Size {
			return nil, errors.New("불완전한 파일")
		}
		total += st.Size()
		if total > 20<<30 {
			return nil, errors.New("20GB 초과")
		}
		m["name"] = meta.Name
		m["id"] = fmt.Sprintf("file_%d", i+1)
		rel := fmt.Sprintf("files/%d-%s", i+1, meta.Name)
		m["path"] = rel
		if e = os.Link(f+".bin", filepath.Join(dir, rel)); e != nil {
			return nil, e
		}
		p.Files = append(p.Files, m)
	}
	if e := writeJSON(filepath.Join(dir, "project.json"), p); e != nil {
		return nil, e
	}
	d, p, e := a.readCase(key)
	if e != nil {
		return nil, e
	}
	a.pending = key
	a.project = p
	a.candidate = d
	if job {
		return Fields{"job_id": key}, nil
	}
	v := caseCatalog(d, p, key)
	v["density"] = density(d, 0, 0)
	return v, nil
}
