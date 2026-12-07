package main

import (
	"bufio"
	"encoding/json"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
)

var sessionKey = regexp.MustCompile("^replay-[0-9]{8}T[0-9]{6}-[0-9a-f]{8}$")

func (a *app) historyRows(k string, r *http.Request) (Fields, error) {
	if !sessionKey.MatchString(k) {
		return nil, errors.New("기록 ID 오류")
	}
	folder := filepath.Join(a.runs(), k)
	f, e := os.Open(filepath.Join(folder, "native-events.ndjson"))
	native := e == nil
	if !native {
		f, e = os.Open(filepath.Join(folder, "events.ndjson"))
	}
	if e != nil {
		return nil, e
	}
	defer f.Close()
	offset, _ := strconv.Atoi(r.URL.Query().Get("offset"))
	source := r.URL.Query().Get("source")
	rows := []Fields{}
	counts := map[string]int{}
	index, match := 0, 0
	scan := bufio.NewScanner(f)
	scan.Buffer(make([]byte, 65536), 64<<20)
	for scan.Scan() {
		index++
		var m Fields
		if json.Unmarshal(scan.Bytes(), &m) != nil {
			continue
		}
		if !native {
			doc, _ := m["record"].(map[string]any)
			if doc == nil {
				doc, _ = m["elastic"].(map[string]any)
			}
			event, _ := doc["event"].(map[string]any)
			meta, _ := doc["replay"].(map[string]any)
			receipt := m["receipt"]
			m = Fields{"receipt": receipt, "source": event["dataset"], "original": event["original"], "source_file": meta["source_file"], "original_time": doc["original_timestamp"], "replay_time": doc["@timestamp"], "fields": doc["fields"], "line_start": meta["line_start"], "line_end": meta["line_end"]}
		}
		if m["receipt"] == nil {
			m["receipt"] = Fields{}
		}
		key := str(m["source"])
		counts[key]++
		if source != "" && key != source {
			continue
		}
		if match >= offset && len(rows) < 50 {
			m["sequence"] = index
			rows = append(rows, m)
		}
		match++
	}
	files := []Fields{}
	for k := range counts {
		files = append(files, Fields{"id": k, "name": k})
	}
	return Fields{"records": rows, "source_counts": counts, "has_more": match > offset+50, "files": files, "offset": offset, "source": source, "session": k}, scan.Err()
}
func (a *app) removeHistory(k string, all bool) (Fields, error) {
	if a.cancel != nil {
		return nil, errors.New("재생 중입니다")
	}
	entries, e := os.ReadDir(a.runs())
	if e != nil {
		return nil, e
	}
	deleted := 0
	for _, item := range entries {
		n := item.Name()
		if !item.IsDir() || !sessionKey.MatchString(n) || (!all && n != k) {
			continue
		}
		p := filepath.Join(a.runs(), n)
		if e = os.RemoveAll(p); e != nil {
			return nil, e
		}
		deleted++
	}
	if !all && deleted == 0 {
		return nil, errors.New("기록이 없습니다")
	}
	return Fields{"deleted": deleted}, nil
}
func background(e Event, stages []Stage) string {
	if e.Source != "wazuh" {
		return ""
	}
	for _, s := range stages {
		if !e.Stamp.Before(s.From) && e.Stamp.Before(s.Until) {
			return ""
		}
	}
	f := e.Fields
	log := str(f["full_log"])
	rid := str(f["rule_id"])
	lv := str(f["rule_level"])
	switch {
	case rid == "100110" && lv == "8" && strings.HasPrefix(log, "type=SYSCALL msg=audit("):
		head := strings.SplitN(log, " type=", 2)[0]
		if strings.Contains(head, " auid=4294967295 ") {
			return "auditd"
		}
		if strings.Contains(head, " auid=0 ") && strings.Contains(head, " tty=(none) ") {
			records := strings.ReplaceAll(log, " type=", "\ntype=")
			ev, _, _ := parseEvents(strings.NewReader(records), "audit", "alerts.json", "audit", kst)
			if len(ev) > 0 {
				f := ev[0].Fields
				cmd := str(f["command_line"])
				if f["exe"] == "/usr/bin/run-parts" && cmd == "run-parts --report /etc/cron.hourly" || f["exe"] == "/usr/bin/dash" && (cmd == "/bin/sh -c cd / && run-parts --report /etc/cron.hourly" || cmd == "/bin/sh -c [ -x /usr/lib/php/sessionclean ] && if [ ! -d /run/systemd/system ]; then /usr/lib/php/sessionclean; fi") {
					return "auditd"
				}
			}
		}
	case rid == "100120" && lv == "3" && strings.HasPrefix(log, "type=SYSCALL msg=audit(") && strings.Contains(log, " exe=\"/usr/bin/fwupdmgr\" ") && strings.Contains(log, " a0=\"/usr/bin/fwupdmgr\" a1=\"refresh\" "):
		return "auditd"
	case rid == "40704" && lv == "5" && strings.Contains(log, "fwupd-refresh.service: Main process exited, "):
		return "systemd"
	case rid == "504" && lv == "3" && strings.HasPrefix(log, "ossec: Agent disconnected: "):
		return "wazuh"
	}
	return ""
}
