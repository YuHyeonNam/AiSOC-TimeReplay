package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var identifier = regexp.MustCompile("^[A-Za-z_][A-Za-z0-9_]*$")

func (p *resetPlan) pg(out io.Writer, dump bool, sql string) (string, error) {
	env := p.env["postgres"]
	user := env["POSTGRES_USER"]
	if user == "" {
		user = "postgres"
	}
	db := env["POSTGRES_DB"]
	if db == "" {
		db = user
	}
	args := []string{"exec", p.ids["postgres"]}
	if dump {
		args = append(args, "pg_dump", "-Fc")
	} else {
		args = append(args, "psql", "-X", "-v", "ON_ERROR_STOP=1", "-tA", "-c", sql)
	}
	return p.d.cmd(nil, out, append(args, "-U", user, "-d", db)...)
}
func (p *resetPlan) ch(out io.Writer, sql string) (string, error) {
	return p.d.cmd(nil, out, "exec", p.ids["clickhouse"], "sh", "-c", `exec clickhouse-client --user "${CLICKHOUSE_USER:-default}" --password "$CLICKHOUSE_PASSWORD" --query "$1"`, "sh", sql)
}
func (p *resetPlan) redis(op string) (string, error) {
	args := []string{"exec", "-i", p.ids["redis"], "sh", "-c", `IFS= read -r REDISCLI_AUTH; export REDISCLI_AUTH; exec redis-cli "$@"`, "sh", "--no-auth-warning", "-p", p.redisport, "-n", "3"}
	if p.redisuser != "" {
		args = append(args, "--user", p.redisuser)
	}
	return p.d.cmd(strings.NewReader(p.redispw+"\n"), nil, append(args, op)...)
}
func (p *resetPlan) offsets() (string, error) {
	return p.d.cmd(nil, nil, "exec", p.ids["kafka"], "kafka-get-offsets", "--bootstrap-server", p.broker, "--time", "-1")
}
func (p *resetPlan) counts() (Fields, error) {
	result := Fields{}
	for key, t := range map[string]string{"events": "raw_events", "alerts": "alerts", "cases": "aisoc_cases", "reports": "report_artefacts", "protected_audit": "investigation_runs"} {
		var s string
		var e error
		if key == "events" {
			s, e = p.ch(nil, "SELECT count() FROM "+p.chdb+"."+t)
		} else {
			s, e = p.pg(nil, false, "SELECT count(*) FROM "+t)
		}
		if e != nil {
			return nil, e
		}
		n, e := strconv.Atoi(s)
		if e != nil {
			return nil, e
		}
		result[key] = n
	}
	return result, nil
}
func (a *app) resetRequest(route string, b Fields) (any, error) {
	if a.cancel != nil {
		return nil, errors.New("재생 중입니다")
	}
	p, e := a.planReset()
	if e != nil {
		return nil, e
	}
	if route == "aisoc-reset/preview" {
		counts, e := p.counts()
		if e != nil {
			return nil, e
		}
		if _, e = p.offsets(); e != nil {
			return nil, e
		}
		if s, e := p.redis("PING"); e != nil || s != "PONG" {
			return nil, errors.New("캐시 확인 실패")
		}
		a.resetTicket = p
		return Fields{"ticket": p.ticket, "counts": counts, "target": Fields{"context": p.d.ctx, "project": p.project}}, nil
	}
	t := a.resetTicket
	if t == nil || time.Now().After(t.expires) || t.ticket != str(b["ticket"]) || str(b["confirmation"]) != "INITIALIZE_AISOC" || !reflect.DeepEqual(t.ids, p.ids) || t.project != p.project || t.d != p.d {
		return nil, errors.New("삭제 대상을 다시 확인하세요")
	}
	a.resetTicket = nil
	a.resetting = make(chan struct{})
	a.resetState = Fields{"busy": true, "status": "running", "progress": 0}
	go a.doReset(p, str(a.settings["ingest_url"]))
	return Fields{"started": true}, nil
}
func (a *app) doReset(p *resetPlan, ingest string) {
	dir := filepath.Join(a.root, "app-data", "backups", "aisoc-reset-"+id())
	state := Fields{"busy": true, "backup_path": dir, "status": "running", "progress": 0}
	report := func(n int, s string) {
		state["progress"] = n
		state["message"] = s
		a.Lock()
		copy := Fields{}
		for k, v := range state {
			copy[k] = v
		}
		a.resetState = copy
		a.Unlock()
	}
	stopped := []string{}
	err := func() error {
		if e := os.MkdirAll(dir, 0700); e != nil {
			return e
		}
		report(10, "수집·처리 서비스 중지 중")
		for _, s := range p.running {
			if _, e := p.d.cmd(nil, nil, "stop", p.ids[s]); e != nil {
				return e
			}
			stopped = append(stopped, s)
		}
		report(25, "데이터베이스 및 이벤트 백업 중")
		before, e := p.counts()
		if e != nil {
			return e
		}
		state["before"] = before
		backup := func(name string, write func(io.Writer) (string, error)) error {
			f, e := os.OpenFile(filepath.Join(dir, name), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
			if e != nil {
				return e
			}
			_, e = write(f)
			if e == nil {
				e = f.Sync()
			}
			ce := f.Close()
			if e != nil {
				return e
			}
			return ce
		}
		if e = backup("postgres.dump", func(w io.Writer) (string, error) { return p.pg(w, true, "") }); e != nil {
			return e
		}
		if st, e := os.Stat(filepath.Join(dir, "postgres.dump")); e != nil || st.Size() == 0 {
			return errors.New("빈 백업 파일")
		}
		tables, e := p.ch(nil, "SHOW TABLES FROM "+p.chdb)
		if e != nil {
			return e
		}
		contains := func(list, key string) bool {
			for _, v := range strings.Fields(list) {
				if v == key {
					return true
				}
			}
			return false
		}
		if !contains(tables, "raw_events") {
			return errors.New("이벤트 테이블 확인 실패")
		}
		chTables := []string{}
		for _, t := range strings.Fields("raw_events alert_metrics ioc_enrichments") {
			if contains(tables, t) {
				chTables = append(chTables, t)
				if e = backup(t+".ndjson", func(w io.Writer) (string, error) { return p.ch(w, "SELECT * FROM "+p.chdb+"."+t+" FORMAT JSONEachRow") }); e != nil {
					return e
				}
			}
		}
		pgTables, e := p.pg(nil, false, "SELECT tablename FROM pg_tables WHERE schemaname='public'")
		if e != nil {
			return e
		}
		sql := "BEGIN;"
		for _, t := range strings.Fields("report_artefacts aisoc_run_costs hunt_findings hunt_runs hunt_hypotheses aisoc_hunt_reports aisoc_hunt_runs fusion_alert_outbox alert_asset_correlations alert_identity_links alert_sla_events alerts aisoc_cases cases_pre_consolidation") {
			if contains(pgTables, t) {
				sql += "DELETE FROM " + t + ";"
			}
		}
		report(50, "이벤트·경보·Cases 삭제 중")
		if _, e = p.pg(nil, false, sql+"COMMIT;"); e != nil {
			return e
		}
		for _, t := range chTables {
			if _, e = p.ch(nil, "TRUNCATE TABLE "+p.chdb+"."+t); e != nil {
				return e
			}
		}
		report(70, "대기 이벤트 및 중복 판정 캐시 정리 중")
		offsets, e := p.offsets()
		if e != nil {
			return e
		}
		parts := []Fields{}
		for _, l := range strings.Fields(offsets) {
			v := strings.Split(l, ":")
			if len(v) != 3 {
				return errors.New("Kafka offset 형식 오류")
			}
			if !contains("aisoc.raw_events aisoc.alerts.raw aisoc.alerts.fused security.graph_updates ueba.anomalies", v[0]) {
				continue
			}
			part, pe := strconv.Atoi(v[1])
			offset, oe := strconv.ParseInt(v[2], 10, 64)
			if pe != nil || oe != nil || part < 0 || offset < 0 {
				return errors.New("Kafka offset 값 오류")
			}
			parts = append(parts, Fields{"topic": v[0], "partition": part, "offset": offset})
		}
		if len(parts) > 0 {
			payload, _ := json.Marshal(Fields{"partitions": parts, "version": 1})
			if _, e = p.d.cmd(strings.NewReader(string(payload)), nil, "exec", "-i", p.ids["kafka"], "sh", "-c", `set -e; f=$(mktemp); trap 'rm -f "$f"' EXIT; cat > "$f"; kafka-delete-records --bootstrap-server "$1" --offset-json-file "$f"`, "sh", p.broker); e != nil {
				return e
			}
		}
		if v, e := p.redis("FLUSHDB"); e != nil || v != "OK" {
			return errors.New("캐시 초기화 실패")
		}
		after, e := p.counts()
		if e != nil {
			return e
		}
		state["after"] = after
		for _, k := range strings.Fields("events alerts cases reports") {
			if after[k] != 0 {
				return fmt.Errorf("%s 데이터가 남았습니다", k)
			}
		}
		return nil
	}()
	report(90, "서비스 복구 중")
	success := err == nil
	for _, s := range stopped {
		if s == "connectors" && success {
			state["connectors_paused"] = true
			continue
		}
		if _, e := p.d.cmd(nil, nil, "start", p.ids[s]); e != nil {
			err = errors.Join(err, e)
		}
	}
	if err == nil {
		report(95, "수신 서비스 확인 중")
		for i := 0; i < 40; i++ {
			ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			v, e := jsonCall(ctx, ingest+"/readyz", "", nil)
			cancel()
			if e == nil && v["kafka"] == true {
				state["receiver_ready"] = true
				break
			}
			time.Sleep(2 * time.Second)
		}
		state["progress"] = 100
		state["status"] = "completed"
	} else {
		state["status"] = "failed"
		state["error"] = err.Error()
	}
	state["busy"] = false
	writeJSON(filepath.Join(dir, "result.json"), state)
	a.Lock()
	a.resetState = state
	close(a.resetting)
	a.resetting = nil
	a.Unlock()
}
