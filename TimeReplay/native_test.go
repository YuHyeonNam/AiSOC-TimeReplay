package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestCaseAndDelivery(t *testing.T) {
	a, e := newApp(t.TempDir(), "localhost", "scenario.json")
	if e != nil {
		t.Fatal(e)
	}
	r := httptest.NewRequest("GET", "http://localhost/api/connection-status", nil)
	initial, e := a.get("connection-status", r)
	if e != nil || initial.(Fields)["connected"] != false {
		t.Fatalf("expected startup without AiSOC: %v %v", initial, e)
	}
	call := func(route string, b Fields) Fields {
		t.Helper()
		body, _ := json.Marshal(b)
		req := httptest.NewRequest("POST", "http://localhost/api/"+route, strings.NewReader(string(body)))
		req.Header.Set("X-Replay-Key", a.nonce)
		rec := httptest.NewRecorder()
		a.ServeHTTP(rec, req)
		if rec.Code != 200 {
			t.Fatalf("%s: %s", route, rec.Body)
		}
		var res Fields
		json.Unmarshal(rec.Body.Bytes(), &res)
		return res
	}
	line := "2026-11-18T08:00:00Z test sshd[11]: Failed password for alice from 192.0.2.1 port 2244\n"
	upload := call("import/upload/begin", Fields{"name": "auth.log", "size": len(line)})["upload_id"].(string)
	req := httptest.NewRequest("POST", "http://localhost/api/import/upload/chunk", strings.NewReader(line))
	req.Header.Set("X-Replay-Key", a.nonce)
	req.Header.Set("X-Upload-Id", upload)
	req.Header.Set("X-Upload-Offset", "0")
	rec := httptest.NewRecorder()
	a.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatal(rec.Body)
	}
	job := call("import/preview/start", Fields{"files": []Fields{{"upload_id": upload, "format": "auto"}}})
	result := call("import/preview/status", job)["result"].(Fields)
	if result["total"] != 1. {
		t.Fatal(result)
	}
	call("import/apply", Fields{"project_id": result["project_id"], "name": "test"})
	call("cases/rename", Fields{"id": result["project_id"], "name": "renamed"})
	call("cases/select", Fields{"id": result["project_id"]})
	received := make(chan Fields, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/auth/login":
			io.WriteString(w, `{"access_token":"test"}`)
		case "/inbox/tokens":
			io.WriteString(w, `{"token":"token"}`)
		case "/readyz":
			io.WriteString(w, `{"kafka":true}`)
		case "/v1/inbox/token":
			var m Fields
			json.NewDecoder(r.Body).Decode(&m)
			received <- m
			io.WriteString(w, `{"accepted":1}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	call("login", Fields{"api_url": srv.URL, "ingest_url": srv.URL})
	linked, e := a.get("connection-status", r)
	if e != nil || linked.(Fields)["connected"] != true {
		t.Fatalf("expected connection after starting AiSOC: %v %v", linked, e)
	}
	run := call("start", Fields{"mode": "live", "speed": 1000, "stage": "all"})
	select {
	case <-a.done:
	case <-time.After(4 * time.Second):
		t.Fatal("play timed out")
	}
	select {
	case m := <-received:
		if m["src_ip"] != "192.0.2.1" || m["app_name"] != "sshd" {
			t.Fatal(m)
		}
	default:
		t.Fatal("no delivery")
	}
	h, e := a.historyRows(str(run["session"]), httptest.NewRequest("GET", "/", nil))
	if e != nil {
		t.Fatal(e)
	}
	rows := h["records"].([]Fields)
	if len(rows) != 1 || rows[0]["receipt"].(Fields)["aisoc"] != "accepted" {
		t.Fatal(rows)
	}
	call("cases/delete", Fields{"id": result["project_id"]})
}
func TestKoreanEncoding(t *testing.T) {
	for enc, source := range map[string]string{"cp949": "\xb0\xa1", "utf-16": "\xff\xfe\x00\xac"} {
		r, e := decoded(strings.NewReader(source), enc)
		if e != nil {
			t.Fatal(e)
		}
		b, e := io.ReadAll(r)
		if e != nil || string(b) != "가" {
			t.Fatalf("%s: %s %v", enc, b, e)
		}
	}
}
func TestLocalDiscovery(t *testing.T) {
	if os.Getenv("TIMEREPLAY_CHECK_LOCAL") != "1" {
		t.Skip("requires running Docker Desktop")
	}
	v, e := discoverDocker("")
	if e != nil {
		t.Fatal(e)
	}
	for _, d := range v["environments"].([]Fields) {
		if d["project"] == "aisoc" && str(d["ingest_url"]) != "" {
			t.Log(d["project"], d["ingest_url"])
			return
		}
	}
	t.Fatal("AiSOC missing")
}
func TestResetWithoutLogin(t *testing.T) {
	a, e := newApp(t.TempDir(), "localhost", "scenario.json")
	if e != nil {
		t.Fatal(e)
	}
	if _, e = a.resetRequest("aisoc-reset/start", Fields{"confirmation": "INITIALIZE_AISOC"}); e == nil {
		t.Fatal("reset allowed")
	}
	if _, e = os.Stat(filepath.Join(a.root, "app-data", "backups")); !os.IsNotExist(e) {
		t.Fatal("unexpected backup")
	}
}
