package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
)

type docker struct{ exe, ctx string }
type containerInfo struct {
	ID, Name string
	Config   struct {
		Labels map[string]string
		Env    []string
	}
	State           struct{ Running bool }
	NetworkSettings struct {
		Ports map[string][]struct {
			HostIP   string
			HostPort string
		}
	}
}

func dockerExe() string {
	if p, e := exec.LookPath("docker.exe"); e == nil {
		return p
	}
	for _, p := range []string{filepath.Join(os.Getenv("ProgramFiles"), "Docker/Docker/resources/bin/docker.exe"), filepath.Join(os.Getenv("LOCALAPPDATA"), "Programs/DockerDesktop/resources/bin/docker.exe")} {
		if _, e := os.Stat(p); e == nil {
			return p
		}
	}
	return "docker.exe"
}
func (d docker) cmd(stdin io.Reader, out io.Writer, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	if d.ctx != "" {
		args = append([]string{"--context", d.ctx}, args...)
	}
	c := exec.CommandContext(ctx, d.exe, args...)
	c.SysProcAttr = &syscall.SysProcAttr{HideWindow: true}
	c.Stdin = stdin
	var buf strings.Builder
	if out != nil {
		c.Stdout = out
	} else {
		c.Stdout = &buf
	}
	e := c.Run()
	if e != nil {
		return "", fmt.Errorf("Docker %s 실패 (%v)", args[0], e)
	}
	return strings.TrimSpace(buf.String()), nil
}
func localDocker(c string) (docker, error) {
	d := docker{dockerExe(), c}
	if strings.HasPrefix(c, "-") {
		return d, errors.New("invalid context")
	}
	s, e := d.cmd(nil, nil, "context", "inspect", "--format", "{{(index .Endpoints \"docker\").Host}}")
	if e != nil {
		return d, e
	}
	local := func(s string) bool { return strings.HasPrefix(s, "npipe://") || strings.HasPrefix(s, "unix://") }
	if !local(s) || (c == "" && os.Getenv("DOCKER_HOST") != "" && !local(os.Getenv("DOCKER_HOST"))) {
		return d, errors.New("로컬 Docker 환경이 필요합니다")
	}
	return d, nil
}
func (d docker) groups() (map[string]map[string][]containerInfo, error) {
	g := map[string]map[string][]containerInfo{}
	ids, e := d.cmd(nil, nil, "ps", "-aq", "--filter", "label=com.docker.compose.project")
	if e != nil || ids == "" {
		return g, e
	}
	s, e := d.cmd(nil, nil, append([]string{"inspect"}, strings.Fields(ids)...)...)
	if e != nil {
		return nil, e
	}
	var items []containerInfo
	if e = json.Unmarshal([]byte(s), &items); e != nil {
		return nil, e
	}
	for _, it := range items {
		k := it.Config.Labels["com.docker.compose.project"]
		service := it.Config.Labels["com.docker.compose.service"]
		if service == "ingest-worker" {
			service = "ingest"
		}
		if g[k] == nil {
			g[k] = map[string][]containerInfo{}
		}
		g[k][service] = append(g[k][service], it)
	}
	return g, nil
}
func endpoint(items []containerInfo, port string) string {
	if len(items) != 1 {
		return ""
	}
	ports := items[0].NetworkSettings.Ports
	bindings := ports[port+"/tcp"]
	if len(bindings) == 0 && len(ports) == 1 {
		for _, b := range ports {
			bindings = b
		}
	}
	for _, b := range bindings {
		h := b.HostIP
		if h == "" || h == "0.0.0.0" {
			h = "127.0.0.1"
		}
		if h == "::" {
			h = "::1"
		}
		return "http://" + net.JoinHostPort(h, b.HostPort)
	}
	return ""
}
func discoverDocker(requested string) (Fields, error) {
	d := docker{dockerExe(), ""}
	list, e := d.cmd(nil, nil, "context", "ls", "--format", "{{json .}}")
	if e != nil {
		return nil, e
	}
	cs := []Fields{}
	choices := []string{}
	for _, line := range strings.Split(list, "\n") {
		var m Fields
		if json.Unmarshal([]byte(line), &m) != nil {
			continue
		}
		host := str(m["DockerEndpoint"])
		if !strings.HasPrefix(host, "npipe://") && !strings.HasPrefix(host, "unix://") {
			continue
		}
		c := str(m["Name"])
		cs = append(cs, Fields{"name": c, "current": m["Current"], "endpoint": "local"})
		if requested == "" || requested == c {
			choices = append(choices, c)
		}
	}
	var fallback Fields
	for _, c := range choices {
		ld, e := localDocker(c)
		if e != nil {
			continue
		}
		g, e := ld.groups()
		if e != nil {
			continue
		}
		env := []Fields{}
		for p, s := range g {
			if len(s["api"])*len(s["ingest"])*len(s["fusion"]) == 0 {
				continue
			}
			api := endpoint(s["web"], "3000")
			if api == "" {
				api = endpoint(s["api"], "8000")
			}
			services := []Fields{}
			for name, items := range s {
				for _, it := range items {
					services = append(services, Fields{"service": name, "name": strings.TrimPrefix(it.Name, "/"), "running": it.State.Running})
				}
			}
			resetSupported := true
			for _, svc := range strings.Fields("postgres clickhouse kafka redis fusion ingest api") {
				if len(s[svc]) != 1 {
					resetSupported = false
				}
			}
			env = append(env, Fields{"reset_supported": resetSupported, "project": p, "api_url": api + "/api/v1", "ingest_url": endpoint(s["ingest"], "8080"), "services": services})
		}
		res := Fields{"docker_path": d.exe, "contexts": cs, "selected_context": c, "environments": env}
		if len(env) > 0 {
			return res, nil
		}
		fallback = res
	}
	if fallback != nil {
		return fallback, nil
	}
	return nil, errors.New("로컬 Docker에 연결할 수 없습니다")
}

type resetPlan struct {
	d                                                            docker
	ids                                                          map[string]string
	env                                                          map[string]map[string]string
	running                                                      []string
	project, ticket, broker, chdb, redisport, redisuser, redispw string
	expires                                                      time.Time
}

func (a *app) adminOK() error {
	if a.admin == "" {
		return errors.New("관리자 로그인이 필요합니다")
	}
	u, e := jsonCall(context.Background(), str(a.settings["api_url"])+"/auth/me", a.admin, nil)
	if e != nil {
		return e
	}
	if r := str(u["role"]); r != "admin" && r != "superadmin" && r != "super_admin" {
		return errors.New("관리자 권한이 필요합니다")
	}
	return nil
}
func (a *app) planReset() (*resetPlan, error) {
	if e := a.adminOK(); e != nil {
		return nil, e
	}
	d, e := localDocker(str(a.settings["docker_context"]))
	if e != nil {
		return nil, e
	}
	g, e := d.groups()
	if e != nil {
		return nil, e
	}
	project := str(a.settings["docker_project"])
	var plan *resetPlan
	for k, s := range g {
		if project != "" && k != project {
			continue
		}
		match := func(config, key string, port string) bool {
			u, er := url.Parse(str(a.settings[config]))
			p, ep := url.Parse(endpoint(s[key], port))
			if er != nil || ep != nil || u.Host == "" || p.Host == "" || len(s[key]) != 1 || !s[key][0].State.Running {
				return false
			}
			h := func(v string) string {
				if v == "localhost" {
					return "127.0.0.1"
				}
				return v
			}
			return u.Port() == p.Port() && h(u.Hostname()) == h(p.Hostname())
		}
		if !match("ingest_url", "ingest", "8080") || (!match("api_url", "api", "8000") && !match("api_url", "web", "3000")) {
			continue
		}
		if plan != nil {
			return nil, errors.New("대상이 여러 개입니다")
		}
		p := &resetPlan{d: d, project: k, ids: map[string]string{}, env: map[string]map[string]string{}, ticket: id(), expires: time.Now().Add(2 * time.Minute), broker: "localhost:9092", redisport: "6379"}
		for _, req := range strings.Fields("postgres clickhouse kafka redis fusion ingest api") {
			if len(s[req]) != 1 {
				return nil, errors.New("필수 서비스가 없습니다")
			}
		}
		for name, items := range s {
			if len(items) != 1 {
				return nil, errors.New("대상 복제본이 여러 개입니다")
			}
			it := items[0]
			p.ids[name] = it.ID
			p.env[name] = map[string]string{}
			for _, v := range it.Config.Env {
				a, b, ok := strings.Cut(v, "=")
				if ok {
					p.env[name][a] = b
				}
			}
			if it.State.Running && strings.Contains(" connectors ingest fusion agents ueba threatintel actions enrichment realtime ", " "+name+" ") {
				p.running = append(p.running, name)
			}
		}
		sort.Strings(p.running)
		p.chdb = p.env["clickhouse"]["CLICKHOUSE_DB"]
		if p.chdb == "" {
			p.chdb = "aisoc"
		}
		if !identifier.MatchString(p.chdb) {
			return nil, errors.New("invalid database")
		}
		u, er := url.Parse(p.env["fusion"]["REDIS_URL"])
		if er != nil || u.Path != "/3" {
			return nil, errors.New("전용 캐시 DB 3을 확인할 수 없습니다")
		}
		if u.User != nil {
			p.redisuser = u.User.Username()
			p.redispw, _ = u.User.Password()
		}
		if strings.ContainsAny(p.redispw, "\r\n") {
			return nil, errors.New("unsupported credentials")
		}
		if u.Port() != "" {
			p.redisport = u.Port()
		}
		if _, port, er := net.SplitHostPort(strings.Split(p.env["fusion"]["KAFKA_BOOTSTRAP_SERVERS"], ",")[0]); er == nil {
			if _, e := strconv.Atoi(port); e == nil {
				p.broker = "localhost:" + port
			}
		}
		plan = p
	}
	if plan == nil {
		return nil, errors.New("로컬 컨테이너와 수신 주소가 일치하지 않습니다")
	}
	return plan, nil
}
