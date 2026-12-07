package main

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var isoRE = regexp.MustCompile(`\d{4}-\d\d-\d\d[T ]\d\d:\d\d:\d\d(?:\.\d+)?(?:Z|[+-]\d\d:?\d\d)?`)
var sysRE = regexp.MustCompile(`[A-Z][a-z]{2}\s+\d{1,2} \d\d:\d\d:\d\d`)

func lookup(d Fields, k string) any {
	if v := d[k]; v != nil {
		return v
	}
	var v any = d
	for _, part := range strings.Split(k, ".") {
		m, _ := v.(map[string]any)
		v = m[part]
	}
	return v
}
func parseInput(r io.Reader, kind, name, format string, loc *time.Location, options Fields) ([]Event, int, error) {
	if format != "json" && format != "csv" && format != "text" {
		return parseEvents(r, kind, name, format, loc)
	}
	var events []Event
	issues := 0
	add := func(i, j int, s string, d Fields) {
		var t time.Time
		var err error
		if format == "text" {
			if v := isoRE.FindString(s); v != "" {
				t, err = timestamp(v, loc)
			} else {
				t, err = time.ParseInLocation("2006 Jan _2 15:04:05", str(options["year"])+" "+sysRE.FindString(s), loc)
			}
		} else {
			keys := []string{"@timestamp", "timestamp", "time", "event_time", "datetime", "date", "LogData.DetectionTimestamp"}
			if k := str(options["time_field"]); k != "" {
				keys = []string{k}
			}
			for _, k := range keys {
				v := lookup(d, k)
				if v == nil {
					continue
				}
				if f, e := strconv.ParseFloat(str(v), 64); e == nil {
					if f > 1e11 {
						f /= 1000
					}
					t = time.UnixMicro(int64(f * 1e6))
				} else {
					t, err = timestamp(str(v), loc)
				}
				break
			}
		}
		if err != nil || t.IsZero() {
			issues++
			return
		}
		f := Fields{"vendor_event": d, "log_format": format}
		for k, aliases := range map[string][]string{"hostname": {"host.name", "hostname", "host", "agent.name"}, "src_ip": {"source.ip", "src_ip", "source_ip", "srcip", "clientip"}, "dst_ip": {"destination.ip", "dst_ip", "dest_ip", "dstip"}, "user": {"user.name", "username", "user"}, "message": {"message", "msg", "full_log", "event.original", "AnalysisComponent.Message"}} {
			if k == "message" && str(options["message_field"]) != "" {
				aliases = []string{str(options["message_field"])}
			}
			for _, alias := range aliases {
				if val, ok := lookup(d, alias).(string); ok {
					f[k] = val
					break
				}
			}
		}
		if host := str(options["host"]); host != "" {
			f["hostname"] = host
		}
		h := sha256.Sum256([]byte(fmt.Sprintf("%s\n%d\n%d\n%s", name, i, j, s)))
		events = append(events, Event{"", kind, name, i, j, s, t.UTC(), f, fmt.Sprintf("%x", h[:16]), format})
	}
	br := bufio.NewReader(r)
	if b, _ := br.Peek(3); bytes.Equal(b, []byte{239, 187, 191}) {
		br.Discard(3)
	}
	if format == "csv" {
		var pending bytes.Buffer
		cr := csv.NewReader(io.TeeReader(br, &pending))
		var last int64
		consume := func() string {
			n := cr.InputOffset()
			raw := pending.Next(int(n - last))
			last = n
			return strings.TrimSuffix(strings.TrimSuffix(string(raw), "\n"), "\r")
		}
		keys, e := cr.Read()
		if e != nil {
			return nil, 0, e
		}
		consume()
		for {
			v, e := cr.Read()
			raw := consume()
			if e == io.EOF {
				break
			}
			if e != nil {
				issues++
				continue
			}
			m := Fields{}
			for j, k := range keys {
				m[k] = v[j]
			}
			first, _ := cr.FieldPos(0)
			add(first, first+strings.Count(raw, "\n"), raw, m)
		}
		return events, issues, nil
	}
	if format == "json" {
		b, _ := br.Peek(1)
		if string(b) == "[" {
			dec := json.NewDecoder(br)
			if _, e := dec.Token(); e != nil {
				return nil, 0, e
			}
			for i := 1; dec.More(); i++ {
				var raw json.RawMessage
				if e := dec.Decode(&raw); e != nil {
					return nil, issues, e
				}
				var d Fields
				if json.Unmarshal(raw, &d) != nil {
					issues++
					continue
				}
				add(i, i, string(raw), d)
			}
			_, e := dec.Token()
			return events, issues, e
		}
	}
	sc := bufio.NewScanner(br)
	sc.Buffer(make([]byte, 65536), 64<<20)
	for i := 1; sc.Scan(); i++ {
		s := sc.Text()
		if s == "" {
			continue
		}
		d := Fields{}
		if format == "json" && json.Unmarshal([]byte(s), &d) != nil {
			issues++
			continue
		}
		add(i, i, s, d)
	}
	return events, issues, sc.Err()
}
