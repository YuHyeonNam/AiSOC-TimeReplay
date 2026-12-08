package main

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

type Fields = map[string]any
type Event struct {
	Background string    `json:"-"`
	Source     string    `json:"source"`
	File       string    `json:"source_file"`
	First      int       `json:"line_start"`
	Last       int       `json:"line_end"`
	Raw        string    `json:"original"`
	Stamp      time.Time `json:"original_time"`
	Fields     Fields    `json:"fields"`
	ID         string    `json:"id"`
	Format     string    `json:"log_format,omitempty"`
}
type Stage struct {
	ID    string    `json:"id"`
	Name  string    `json:"name"`
	Start string    `json:"start"`
	End   string    `json:"end"`
	From  time.Time `json:"from"`
	Until time.Time `json:"until"`
	Count int       `json:"count"`
	Note  string    `json:"note,omitempty"`
}
type Config struct {
	Name       string
	SourceRoot string `json:"source_root"`
	Files      map[string]string
	Formats    map[string]string
	Start      string
	End        string
	Timezone   string
	Stages     []Stage
}
type Dataset struct {
	Name   string
	Events []Event
	Stages []Stage
	Files  []Fields
	Issues int
}

var accessRE = regexp.MustCompile(`^(\S+) \S+ \S+ \[([^]]+)\] "(\S+) (.*?) HTTP/[^ ]+" (\d+) (\S+) "([^"]*)" "(.*)"$`)
var auditRE = regexp.MustCompile(`type=(\S+) msg=audit\(([\d.]+):(\d+)\): (.*)`)
var kvRE = regexp.MustCompile(`(?:^|\s)(\w+)=("[^"]*"|'[^']*'|[^\s]+)`)
var clientRE = regexp.MustCompile(`\[client ([\d.]+):(\d+)\]`)
var kst = time.FixedZone("KST", 9*3600)

func str(v any) string {
	if v == nil {
		return ""
	}
	return fmt.Sprint(v)
}
func timestamp(s string, loc *time.Location) (time.Time, error) {
	for _, layout := range []string{time.RFC3339Nano, "2006-01-02T15:04:05-0700", "2006-01-02T15:04:05", "2006-01-02 15:04:05"} {
		if t, e := time.ParseInLocation(layout, s, loc); e == nil {
			return t, nil
		}
	}
	return time.Time{}, fmt.Errorf("invalid timestamp %q", s)
}
func unhex(s string) string {
	if b, e := hex.DecodeString(s); e == nil && utf8.Valid(b) {
		return string(b)
	}
	return s
}
func parseEvents(r io.Reader, kind, name, format string, loc *time.Location) ([]Event, int, error) {
	var events []Event
	issues := 0
	add := func(a, b int, raw string, t time.Time, f Fields) {
		hash := sha256.Sum256([]byte(fmt.Sprintf("%s\n%d\n%d\n%s", name, a, b, raw)))
		ev := Event{"", kind, name, a, b, raw, t.UTC(), f, hex.EncodeToString(hash[:16]), ""}
		if format != kind {
			ev.Format = format
		}
		events = append(events, ev)
	}
	type group struct {
		first, last int
		lines       []string
		t           time.Time
		fields      Fields
		args        map[int]string
		records     []Fields
	}
	groups := map[string]*group{}
	var current *group
	flush := func() {
		if current != nil {
			add(current.first, current.last, strings.Join(current.lines, "\n"), current.t, current.fields)
			current = nil
		}
	}
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 65536), 64<<20)
	for line := 1; sc.Scan(); line++ {
		s := sc.Text()
		if line == 1 {
			s = strings.TrimPrefix(s, "\ufeff")
		}
		switch format {
		case "audit":
			m := auditRE.FindStringSubmatch(s)
			if m == nil {
				issues++
				continue
			}
			key := m[2] + ":" + m[3]
			g := groups[key]
			if g == nil {
				secs, e := strconv.ParseFloat(m[2], 64)
				if e != nil {
					issues++
					continue
				}
				g = &group{first: line, t: time.UnixMicro(int64(secs*1e6 + 0.5)), fields: Fields{"audit_serial": m[3]}, args: map[int]string{}}
				groups[key] = g
			}
			g.last = line
			g.lines = append(g.lines, s)
			g.records = append(g.records, Fields{"type": m[1], "line": line, "text": s})
			for _, kv := range kvRE.FindAllStringSubmatch(m[4], -1) {
				k, v := kv[1], strings.Trim(kv[2], "\"'")
				switch m[1] {
				case "SYSCALL":
					g.fields[k] = v
				case "CWD":
					if k == "cwd" {
						g.fields[k] = v
					}
				case "PATH":
					if k == "name" {
						p, _ := g.fields["paths"].([]string)
						g.fields["paths"] = append(p, v)
					}
				case "EXECVE":
					if strings.HasPrefix(k, "a") {
						if n, e := strconv.Atoi(k[1:]); e == nil {
							if kv[2] == v {
								v = unhex(v)
							}
							g.args[n] = v
						}
					}
				case "PROCTITLE":
					if k == "proctitle" && len(g.args) == 0 {
						u := unhex(v)
						if u != v {
							for n, arg := range strings.Split(strings.TrimRight(u, "\x00"), "\x00") {
								g.args[n] = arg
							}
						}
					}
				}
			}
		case "error":
			idx := strings.IndexByte(s, ']')
			var t time.Time
			if strings.HasPrefix(s, "[") && idx > 0 {
				t, _ = time.ParseInLocation("Mon Jan _2 15:04:05 2006", s[1:idx], loc)
			}
			if !t.IsZero() {
				flush()
				current = &group{first: line, t: t, fields: Fields{"hostname": "web-srv"}}
				if m := clientRE.FindStringSubmatch(s); m != nil {
					current.fields["src_ip"] = m[1]
					current.fields["src_port"], _ = strconv.Atoi(m[2])
				}
			}
			if current != nil {
				current.lines = append(current.lines, s)
				current.last = line
			} else if s != "" {
				issues++
			}
		case "access":
			if s == "" {
				continue
			}
			m := accessRE.FindStringSubmatch(s)
			if m == nil {
				issues++
				continue
			}
			t, e := time.Parse("02/Jan/2006:15:04:05 -0700", m[2])
			if e != nil {
				issues++
				continue
			}
			status, _ := strconv.Atoi(m[5])
			add(line, line, s, t, Fields{"hostname": "web-srv", "src_ip": m[1], "method": m[3], "uri": m[4], "status": status, "referer": m[7], "user_agent": m[8]})
		case "database":
			if s == "" {
				continue
			}
			m := strings.SplitN(s, ",", 9)
			if len(m) != 9 {
				issues++
				continue
			}
			t, e := time.ParseInLocation("20060102 15:04:05", m[0], loc)
			i := strings.LastIndexByte(m[8], ',')
			if e != nil || i < 0 {
				issues++
				continue
			}
			var result any
			if v := m[8][i+1:]; v != "" {
				n, e := strconv.Atoi(v)
				if e != nil {
					issues++
					continue
				}
				result = n
			}
			add(line, line, s, t, Fields{"hostname": m[1], "user": m[2], "src_ip": m[3], "connection_id": m[4], "query_id": m[5], "action": m[6], "database": m[7], "query": m[8][:i], "result": result})
		default:
			if s == "" {
				continue
			}
			var d Fields
			if json.Unmarshal([]byte(s), &d) != nil {
				issues++
				continue
			}
			stamp := ""
			for _, k := range []string{"timestamp", "@timestamp", "original_time", "time", "event_time", "datetime", "date"} {
				if stamp = str(d[k]); stamp != "" {
					break
				}
			}
			t, e := timestamp(stamp, loc)
			if e != nil {
				issues++
				continue
			}
			f := d
			if format == "wazuh" {
				rule, _ := d["rule"].(map[string]any)
				agent, _ := d["agent"].(map[string]any)
				data, _ := d["data"].(map[string]any)
				f = Fields{"hostname": agent["name"], "agent_ip": agent["ip"], "rule_id": rule["id"], "rule_level": rule["level"], "title": rule["description"], "full_log": d["full_log"], "vendor_event": d, "src_ip": data["srcip"], "dst_ip": data["dstip"], "user": data["dstuser"]}
			}
			add(line, line, s, t, f)
		}
	}
	flush()
	for _, g := range groups {
		keys := []int{}
		for k := range g.args {
			keys = append(keys, k)
		}
		sort.Ints(keys)
		args := []string{}
		for _, k := range keys {
			args = append(args, g.args[k])
		}
		if len(args) > 0 {
			g.fields["argv"] = args
			g.fields["command_line"] = strings.Join(args, " ")
		}
		g.fields["records"] = g.records
		add(g.first, g.last, strings.Join(g.lines, "\n"), g.t, g.fields)
	}
	return events, issues, sc.Err()
}
func loadDataset(path string) (*Dataset, error) {
	root := os.DirFS(filepath.Dir(path))
	name := filepath.Base(path)
	raw, e := fs.ReadFile(root, name)
	if e != nil {
		return nil, e
	}
	var cfg Config
	if e = json.Unmarshal(raw, &cfg); e != nil {
		return nil, e
	}
	start, e := timestamp(cfg.Start, kst)
	if e != nil {
		return nil, e
	}
	end, e := timestamp(cfg.End, kst)
	if e != nil {
		return nil, e
	}
	d := &Dataset{Name: cfg.Name, Stages: cfg.Stages}
	keys := []string{}
	for k := range cfg.Files {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		n := cfg.Files[k]
		if !filepath.IsLocal(filepath.FromSlash(n)) {
			return nil, fmt.Errorf("invalid evidence path")
		}
		f, e := root.Open(filepath.ToSlash(filepath.Join(cfg.SourceRoot, n)))
		if e != nil {
			return nil, e
		}
		fmtName := cfg.Formats[k]
		if fmtName == "" {
			fmtName = k
		}
		ev, issues, e := parseEvents(f, k, n, fmtName, start.Location())
		f.Close()
		if e != nil {
			return nil, e
		}
		d.Issues += issues
		count := 0
		for _, v := range ev {
			if !v.Stamp.Before(start) && v.Stamp.Before(end) {
				d.Events = append(d.Events, v)
				count++
			}
		}
		d.Files = append(d.Files, Fields{"id": k, "name": filepath.Base(n), "format": fmtName, "count": count})
	}
	sort.SliceStable(d.Events, func(i, j int) bool {
		a, b := d.Events[i], d.Events[j]
		if !a.Stamp.Equal(b.Stamp) {
			return a.Stamp.Before(b.Stamp)
		}
		if a.File != b.File {
			return a.File < b.File
		}
		return a.First < b.First
	})
	for i := range d.Stages {
		s := &d.Stages[i]
		s.From, e = timestamp(cfg.Start[:10]+"T"+s.Start+cfg.Timezone, kst)
		if e != nil {
			return nil, e
		}
		s.Until, e = timestamp(cfg.Start[:10]+"T"+s.End+cfg.Timezone, kst)
		if e != nil {
			return nil, e
		}
		for _, v := range d.Events {
			if !v.Stamp.Before(s.From) && v.Stamp.Before(s.Until) {
				s.Count++
			}
		}
	}
	for i := range d.Events {
		d.Events[i].Background = background(d.Events[i], d.Stages)
	}
	return d, nil
}
