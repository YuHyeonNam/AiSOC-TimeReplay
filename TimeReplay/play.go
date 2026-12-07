package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var shellSafe = regexp.MustCompile("^[a-zA-Z0-9_@%+=:,./-]+$")
var sshAuth = regexp.MustCompile(`(?:^|\s)(\S+) sshd(?:\[\d+\])?:\s+(Accepted|Failed) ([\w-]+) for (?:invalid user )?(\S+) from (\S+) port (\d+)\b`)

func shellJoin(args []string) string {
	v := make([]string, len(args))
	for i, s := range args {
		if !shellSafe.MatchString(s) {
			s = "'" + strings.ReplaceAll(s, "'", "'\"'\"'") + "'"
		}
		v[i] = s
	}
	return strings.Join(v, " ")
}
func wire(e Event, at time.Time, session string) (string, Fields) {
	f := e.Fields
	k := e.Format
	if k == "" {
		k = e.Source
	}
	msg := str(f["message"])
	if msg == "" {
		msg = e.Raw
	}
	raw := Fields{"original": e.Raw, "message": msg, "source_file": e.File, "original_time": e.Stamp, "line_start": e.First, "line_end": e.Last, "parsed": f, "evidence_id": e.ID, "log_format": k, "replay_session": session, "record_location": "line", "continuation_time_inferred": k == "error" && e.Last > e.First}
	if k == "text" {
		if m := sshAuth.FindStringSubmatch(e.Raw); m != nil {
			port, _ := strconv.Atoi(m[6])
			if ip := net.ParseIP(m[5]); ip != nil && port > 0 && port <= 65535 {
				result := "failure"
				if m[2] == "Accepted" {
					result = "success"
				}
				for k, v := range (Fields{"event_type": "authentication", "outcome": result, "authentication_method": m[3], "hostname": m[1], "process_name": "sshd", "user": m[4], "src_ip": ip.String(), "src_port": port}) {
					raw[k] = v
				}
			}
		}
	}
	for _, key := range strings.Fields("hostname src_ip dst_ip src_port dst_port user user_agent command_line process_name image parent_image") {
		if v := f[key]; v != nil && str(v) != "" {
			raw[key] = v
		}
	}
	for a, b := range map[string]string{"src_ip": "source_ip", "dst_ip": "destination_ip"} {
		if raw[a] != nil {
			raw[b] = raw[a]
		}
	}
	app := "external-log"
	switch k {
	case "access":
		app = "apache-access"
		raw["event_type"] = "http_request"
		raw["method"] = f["method"]
		raw["http_method"] = f["method"]
		raw["status_code"] = f["status"]
		uri := str(f["uri"])
		raw["request_uri_original"] = uri
		raw["request_uri"], _ = url.PathUnescape(uri)
		if u, er := url.Parse(uri); er == nil {
			raw["url_path"] = u.Path
			raw["query_string"], _ = url.PathUnescape(u.RawQuery)
		}
		raw["referer"] = f["referer"]
	case "audit":
		app = "auditd"
		for _, key := range strings.Fields("cwd paths exe syscall") {
			if f[key] != nil {
				raw[key] = f[key]
			}
		}
		for a, b := range map[string]string{"pid": "process_id", "ppid": "parent_process_id", "uid": "user_id", "auid": "audit_user_id", "syscall": "syscall_id", "command_line": "process_command_line", "exe": "image"} {
			if f[a] != nil {
				raw[b] = f[a]
			}
		}
		if exe := str(f["exe"]); exe != "" {
			raw["process_name"] = path.Base(exe)
		}
		if args, ok := f["argv"].([]string); ok {
			raw["argv_tokens"] = args
			raw["argv"] = shellJoin(args)
		}
		if f["arch"] == "c000003e" && (f["syscall"] == "59" || f["syscall"] == "322") {
			raw["event_type"] = "process_creation"
			raw["syscall"] = "execve"
			if f["syscall"] == "322" {
				raw["syscall"] = "execveat"
			}
		}
		if f["success"] != nil {
			raw["success"] = f["success"] == "yes"
		}
	case "error":
		app = "apache-error"
	case "database":
		app = "mariadb-audit"
		raw["event_type"] = "database_audit"
		for _, key := range strings.Fields("action database query result connection_id query_id") {
			raw[key] = f[key]
		}
	case "wazuh":
		raw["event_type"] = "security_finding"
		for _, key := range []string{"rule_id", "rule_level", "title"} {
			raw[key] = f[key]
		}
	case "json":
		doc := f
		if vendor, ok := f["vendor_event"].(Fields); ok {
			doc = vendor
		}
		for _, v := range []struct{ block, key, name string }{{"capture", "zip_signature_present", "evidence_zip_signature"}, {"capture", "elementor_pro_path_present", "evidence_plugin_path_observed"}, {"file", "sha256_matches_kali", "evidence_file_hash_matches_kali"}, {"file", "sha256", "evidence_file_sha256"}, {"database", "connection_id", "evidence_database_session"}, {"database", "schema_queries", "evidence_schema_queries"}, {"database", "successful_unfiltered_selects", "evidence_unfiltered_selects"}, {"correlation", "kali_mysql_to_local_chisel_socket", "evidence_client_tunnel_socket"}} {
			if m, ok := doc[v.block].(map[string]any); ok && m[v.key] != nil {
				raw[v.name] = m[v.key]
			}
		}
		if doc["evidence_type"] != nil {
			raw["evidence_type"] = doc["evidence_type"]
		}
	}
	if im := str(raw["image"]); im != "" {
		raw["image_basename"] = path.Base(strings.ReplaceAll(im, "\\", "/"))
	}
	if raw["event_type"] == "authentication" {
		app = str(raw["process_name"])
	}
	if e.Background != "" {
		delete(raw, "event_type")
		app = e.Background
		msg = str(f["full_log"])
		if app == "auditd" {
			raw["event_type"] = "process_creation"
		}
	}
	var mitre any
	if v, ok := f["vendor_event"].(Fields); ok {
		mitre = v["mitre_techniques"]
		if rule, ok := v["rule"].(Fields); ok {
			if m, ok := rule["mitre"].(Fields); ok {
				mitre = m["id"]
			}
		}
	}
	blob, _ := json.Marshal(raw)
	if k == "wazuh" && e.Background == "" {
		level, _ := f["rule_level"].(float64)
		sev := "1"
		switch {
		case level >= 15:
			sev = "9"
		case level >= 12:
			sev = "8"
		case level >= 7:
			sev = "5"
		case level >= 4:
			sev = "3"
		}
		obj := Fields{"DeviceVendor": "Wazuh", "DeviceProduct": "Wazuh", "EventID": session + ":" + e.ID, "policy": f["title"], "msg": f["full_log"], "devTime": at, "sev": sev, "identHostName": f["hostname"], "src": f["src_ip"], "dst": f["dst_ip"], "usrName": f["user"], "raw": string(blob)}
		if mitre != nil {
			obj["mitre_techniques"] = mitre
		}
		if f["hostname"] != nil {
			obj["identSrc"] = f["hostname"]
		}
		for k, v := range obj {
			if v == nil {
				delete(obj, k)
			}
		}
		return "leef-syslog", obj
	}
	host := str(raw["hostname"])
	if host == "" {
		host = "unknown"
		if e.Format == "" {
			host = "web-srv"
		}
	}
	obj := Fields{"timestamp": at, "app_name": app, "hostname": host, "severity": "info", "message": msg, "raw": string(blob)}
	for _, k := range strings.Fields("src_ip dst_ip process_name user") {
		if raw[k] != nil {
			obj[k] = raw[k]
		}
	}
	if mitre != nil {
		obj["mitre_techniques"] = mitre
	}
	if raw["hostname"] != nil {
		obj["source_host"] = raw["hostname"]
	}
	return "syslog", obj
}
func (a *app) play(b Fields) (any, error) {
	if a.cancel != nil {
		return nil, errors.New("재생 중입니다")
	}
	stage := str(b["stage"])
	mode := str(b["mode"])
	speed, _ := b["speed"].(float64)
	if speed <= 0 || speed > 1000 || (mode != "preview" && mode != "live") {
		return nil, errors.New("재생 옵션을 확인하세요")
	}
	events, e := a.data.selectEvents(stage)
	if e != nil {
		return nil, e
	}
	if len(events) == 0 {
		return nil, errors.New("이 구간에 이벤트가 없습니다")
	}
	if mode == "live" && len(a.tokens) != 2 {
		return nil, errors.New("AiSOC에 로그인하세요")
	}
	session := "replay-" + time.Now().UTC().Format("20060102T150405") + "-" + id()[:8]
	dir := filepath.Join(a.runs(), session)
	if e = os.Mkdir(dir, 0700); e != nil {
		return nil, e
	}
	ctx, cancel := context.WithCancel(context.Background())
	a.cancel = cancel
	a.done = make(chan struct{})
	start := time.Now()
	a.start = start
	origin := events[0].Stamp
	a.state = Fields{"status": "running", "stage": stage, "session": session, "mode": mode, "sent": 0, "total": len(events), "speed": speed, "original_start": origin, "original_end": events[len(events)-1].Stamp, "duration_seconds": events[len(events)-1].Stamp.Sub(origin).Seconds() / speed}
	h := Fields{"session": session, "stage": stage, "stage_name": stage, "mode": mode, "speed": speed, "started_at": start.UTC(), "sent": 0, "total": len(events), "status": "running", "aisoc_accepted": 0}
	tokens := a.tokens
	base := str(a.settings["ingest_url"])
	go func() {
		sent := 0
		var failure error
		defer func() {
			a.Lock()
			defer a.Unlock()
			status := "completed"
			if ctx.Err() != nil {
				status = "stopped"
			} else if failure != nil {
				status = "failed"
				a.state["error"] = failure.Error()
			}
			a.state["elapsed_seconds"] = time.Since(start).Seconds()
			a.state["status"] = status
			h["status"] = status
			h["ended_at"] = time.Now().UTC()
			h["sent"] = sent
			if mode == "live" {
				h["aisoc_accepted"] = sent
			}
			if er := writeJSON(filepath.Join(dir, "history.json"), h); er != nil {
				a.state["error"] = er.Error()
			}
			a.cancel = nil
			cancel()
			close(a.done)
		}()
		log, er := os.Create(filepath.Join(dir, "native-events.ndjson"))
		if er != nil {
			failure = er
			return
		}
		defer log.Close()
		enc := json.NewEncoder(log)
		for sent < len(events) {
			offset := func(i int) time.Duration { return time.Duration(float64(events[i].Stamp.Sub(origin)) / speed) }
			due := start.Add(offset(sent))
			if wait := time.Until(due); wait > 0 {
				a.Lock()
				a.state["next_original_time"] = events[sent].Stamp
				a.Unlock()
				select {
				case <-ctx.Done():
					return
				case <-time.After(wait):
				}
			}
			if ctx.Err() != nil {
				return
			}
			batch := []Fields{}
			route := ""
			bytes := 0
			for i := sent; i < len(events) && len(batch) < 200; i++ {
				if i > sent && time.Since(start) < offset(i) {
					break
				}
				r, obj := wire(events[i], start.Add(offset(i)).UTC(), session)
				sz := len(str(obj["raw"])) + len(str(obj["message"]))
				if len(batch) > 0 && (r != route || bytes+sz > 2<<20) {
					break
				}
				route = r
				batch = append(batch, obj)
				bytes += sz
			}
			if mode == "live" {
				var body any = batch
				if len(batch) == 1 {
					body = batch[0]
				}
				resp, err := jsonCall(ctx, base+"/v1/inbox/"+tokens[route], "", body)
				if err != nil {
					failure = err
					return
				}
				if resp["accepted"] != float64(len(batch)) {
					failure = fmt.Errorf("수신 건수 불일치")
					return
				}
			}
			for i := range batch {
				receipt := "preview"
				if mode == "live" {
					receipt = "accepted"
				}
				entry := struct {
					Event
					Replay  time.Time `json:"replay_time"`
					Receipt Fields    `json:"receipt"`
				}{events[sent+i], start.Add(offset(sent + i)).UTC(), Fields{"aisoc": receipt}}
				if er := enc.Encode(entry); er != nil {
					failure = er
					return
				}
			}
			sent += len(batch)
			last := events[sent-1]
			a.Lock()
			a.state["sent"] = sent
			a.state["last_original_time"] = last.Stamp
			a.state["processed_seconds"] = offset(sent - 1).Seconds()
			a.Unlock()
		}
	}()
	return Fields{"session": session, "status": "running"}, nil
}
