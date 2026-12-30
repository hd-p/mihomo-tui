package backend

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"gopkg.in/yaml.v3"
	"mihomo-tui/internal/domain"
	"mihomo-tui/internal/profiles"
	"mihomo-tui/internal/statistics"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

type Runner func(context.Context, string, ...string) (string, error)
type Options struct {
	StateDir, ConfigFile, SecretFile, CoreBinary, LockFile, TunStateDir, DropIn, RollbackProgram, TunDevice, TunInterfaceDir string
	GeoDBFile, GeoHostsFile, GeoProviderRoot                                                                                 string
	TunExpectedUID, TunExpectedGID                                                                                           *int
	Runner                                                                                                                   Runner
	API                                                                                                                      *API
}
type Backend struct {
	opts                            Options
	api, local                      *API
	manager                         *profiles.Manager
	stats                           *statistics.Store
	mu                              sync.Mutex
	operation                       sync.Mutex
	secretMu                        sync.Mutex
	credentialsAt                   time.Time
	credentials                     []string
	cache, service, proxyCache      domain.Object
	serviceAt, proxyAt, lastJournal time.Time
	logs, journal                   []domain.Object
	delays                          map[string]domain.Object
	previous                        domain.Object
	trend                           []domain.Object
	exit                            domain.Object
}

func stringTrim(s string) string { return strings.TrimSpace(s) }
func options(o Options) Options {
	if o.GeoDBFile == "" {
		o.GeoDBFile = "/var/lib/mihomo-tui/geo/dbip-city-lite.mmdb"
	}
	if o.GeoHostsFile == "" {
		o.GeoHostsFile = "/etc/hosts"
	}
	if o.GeoProviderRoot == "" {
		o.GeoProviderRoot = "/var/lib/mihomo"
	}
	if o.StateDir == "" {
		o.StateDir = "/var/lib/mihomo-tui"
	}
	if o.ConfigFile == "" {
		o.ConfigFile = "/etc/mihomo/config.yaml"
	}
	if o.SecretFile == "" {
		o.SecretFile = "/etc/mihomo/controller.secret"
	}
	if o.CoreBinary == "" {
		o.CoreBinary = "/usr/local/bin/mihomo"
	}
	if o.LockFile == "" {
		o.LockFile = "/run/lock/mihomo-apply-subscription.lock"
	}
	if o.TunStateDir == "" {
		o.TunStateDir = "/var/lib/mihomo-menu/tun"
	}
	if o.DropIn == "" {
		o.DropIn = "/etc/systemd/system/mihomo.service.d/30-mihomo-menu-tun.conf"
	}
	if o.TunDevice == "" {
		o.TunDevice = "/dev/net/tun"
	}
	if o.TunInterfaceDir == "" {
		o.TunInterfaceDir = "/sys/class/net"
	}
	if o.RollbackProgram == "" {
		o.RollbackProgram, _ = os.Executable()
	}
	if o.Runner == nil {
		o.Runner = func(ctx context.Context, name string, args ...string) (string, error) {
			ctx, cancel := context.WithTimeout(ctx, 35*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, name, args...)
			cmd.Env = []string{"PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin", "LC_ALL=C.UTF-8"}
			out, e := cmd.Output()
			if e != nil {
				return "", errors.New("本地操作未完成")
			}
			return string(out), nil
		}
	}
	return o
}
func New(o Options) (*Backend, error) {
	o = options(o)
	if e := domain.PrivateDir(o.StateDir); e != nil {
		return nil, e
	}
	b := &Backend{opts: o, delays: map[string]domain.Object{}, cache: domain.Object{}}
	if o.API != nil {
		b.local = o.API
	} else {
		raw, e := domain.PrivateRead(o.SecretFile, 16384, false)
		if e != nil {
			return nil, e
		}
		info, err := os.Lstat(o.SecretFile)
		if err != nil || info.Mode().Perm()&027 != 0 {
			return nil, errors.New("控制接口密钥权限不符合要求")
		}
		secret := stringTrim(string(raw))
		if secret == "" || strings.ContainsAny(secret, "\r\n\t ") {
			return nil, errors.New("控制接口密钥格式无效")
		}
		b.local, e = NewAPI("http://127.0.0.1:9090", secret)
		if e != nil {
			return nil, e
		}
	}
	if e := b.configureAPI(); e != nil {
		return nil, e
	}
	var e error
	b.manager, e = profiles.New(profiles.Options{Root: o.StateDir, ConfigFile: o.ConfigFile, ProviderFile: "/var/lib/mihomo/providers/subscription.yaml", LockFile: o.LockFile, TunStateDir: o.TunStateDir, CoreBinary: o.CoreBinary, Controller: b.local, ValidationSecret: b.local.Secret, SubscriptionFile: domain.SubscriptionPath()})
	if e != nil {
		return nil, e
	}
	return b, nil
}
func (b *Backend) configureAPI() error {
	cfg, e := b.settings(true)
	if e != nil {
		return e
	}
	base, secret := domain.Str(cfg["control_url"]), domain.Str(cfg["control_token"])
	if secret == "" && (base == b.local.Base || b.opts.API != nil && base == "http://127.0.0.1:9090") {
		b.api = b.local
	} else {
		b.api, e = NewAPI(base, secret)
	}
	return e
}
func (b *Backend) Local() bool { return b.api.Base == b.local.Base }
func (b *Backend) Close() error {
	if b.stats != nil {
		_ = b.stats.Close()
	}
	b.api.Close()
	if b.api != b.local {
		b.local.Close()
	}
	return nil
}
func (b *Backend) Safe(v any) string {
	s := domain.Redact(v)
	b.secretMu.Lock()
	if time.Since(b.credentialsAt) > 5*time.Second {
		found := []string{}
		for _, path := range []string{b.opts.ConfigFile, "/var/lib/mihomo/providers/subscription.yaml"} {
			raw, e := domain.PrivateRead(path, 10*1024*1024, false)
			if e != nil {
				continue
			}
			var doc domain.Object
			if yaml.Unmarshal(raw, &doc) != nil {
				continue
			}
			count := 0
			var walk func(any)
			walk = func(v any) {
				count++
				if count > 10000 {
					return
				}
				switch v := v.(type) {
				case map[string]any:
					for k, val := range v {
						key := normalized(k)
						if key == "password" || key == "uuid" || key == "privatekey" || key == "secret" || key == "token" || key == "apikey" || key == "presharedkey" || key == "clientkey" {
							if text, ok := val.(string); ok && text != "" {
								found = append(found, text)
							}
						}
						walk(val)
					}
				case []any:
					for _, val := range v {
						walk(val)
					}
				}
			}
			walk(doc)
		}
		b.credentials = found
		b.credentialsAt = time.Now()
	}
	secrets := append([]string{b.local.Secret, b.api.Secret}, b.credentials...)
	b.secretMu.Unlock()
	for _, secret := range secrets {
		if secret != "" {
			s = strings.ReplaceAll(s, secret, "[已隐藏]")
		}
	}
	return credentialURLs.ReplaceAllStringFunc(s, func(link string) string { return domain.URLMask(link) })
}

var credentialURLs = regexp.MustCompile(`[a-zA-Z][a-zA-Z0-9+.-]*://[^\s\x22\x27<>]+`)

func (b *Backend) run(ctx context.Context, name string, args ...string) (string, error) {
	return b.opts.Runner(ctx, name, args...)
}
func (b *Backend) log(level, message string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.logs = append(b.logs, domain.Object{"time": time.Now().UTC().Format(time.RFC3339), "level": level, "source": "mihomo-tui", "message": b.Safe(message)})
	if len(b.logs) > 200 {
		b.logs = b.logs[len(b.logs)-200:]
	}
}
func (b *Backend) core(ctx context.Context) domain.Object {
	if !b.Local() {
		return domain.Object{"active": nil, "enabled": nil, "scope": "remote", "pid": 0}
	}
	b.mu.Lock()
	if time.Since(b.serviceAt) < 2*time.Second && b.service != nil {
		v := domain.Clone(b.service)
		b.mu.Unlock()
		return v
	}
	b.mu.Unlock()
	raw, e := b.run(ctx, "systemctl", "show", "mihomo.service", "-p", "ActiveState", "-p", "UnitFileState", "-p", "MainPID", "-p", "MemoryCurrent", "-p", "ActiveEnterTimestampMonotonic")
	v := domain.Object{"active": nil, "enabled": nil, "scope": "local"}
	if e == nil {
		fields := map[string]string{}
		for _, line := range strings.Split(raw, "\n") {
			key, value, ok := strings.Cut(line, "=")
			if ok {
				fields[key] = value
			}
		}
		pid, _ := strconv.Atoi(fields["MainPID"])
		mem, _ := strconv.ParseInt(fields["MemoryCurrent"], 10, 64)
		v = domain.Object{"active": fields["ActiveState"] == "active", "enabled": fields["UnitFileState"] == "enabled", "state": fields["ActiveState"], "pid": pid, "memory": mem, "scope": "local"}
		if proc, e := os.ReadFile("/proc/uptime"); e == nil {
			parts := strings.Fields(string(proc))
			start, _ := strconv.ParseFloat(fields["ActiveEnterTimestampMonotonic"], 64)
			if len(parts) > 0 && start > 0 {
				up, _ := strconv.ParseFloat(parts[0], 64)
				v["uptime"] = up - start/1e6
			}
		}
	}
	b.mu.Lock()
	b.service = domain.Clone(v)
	b.serviceAt = time.Now()
	b.mu.Unlock()
	return v
}
func (b *Backend) CoreID(ctx context.Context) string {
	s := b.core(ctx)
	if !domain.Bool(s["active"]) || domain.Int(s["pid"]) == 0 {
		return ""
	}
	return strconv.Itoa(domain.Int(s["pid"]))
}
func (b *Backend) invalidate() {
	b.mu.Lock()
	b.serviceAt = time.Time{}
	b.proxyAt = time.Time{}
	b.mu.Unlock()
	b.secretMu.Lock()
	b.credentialsAt = time.Time{}
	b.secretMu.Unlock()
}
func (b *Backend) traffic() (*statistics.Store, error) {
	if b.stats != nil {
		return b.stats, nil
	}
	cfg, e := b.settings(false)
	if e != nil {
		return nil, e
	}
	s, e := statistics.New(filepath.Join(b.opts.StateDir, "traffic.sqlite3"), domain.Str(cfg["stats_timezone"]))
	if e == nil {
		b.stats = s
	}
	return s, e
}

var metadataName = regexp.MustCompile(`(?i)^(剩余流量|距离下次重置|套餐到期|建议[:：]|[放防]丢失官网|(?:流量|到期|订阅|官网|客服)[:：]|(?:traffic|expire|expiry|quota|reset|website|account|remaining)\s*[:：])`)

func normalized(s string) string {
	return strings.ToLower(strings.NewReplacer("-", "", "_", "", " ", "").Replace(s))
}
func (b *Backend) groupNodes(ctx context.Context, context domain.Object) ([]domain.Object, []domain.Object, string, string, error) {
	var data, providers domain.Object
	if e := b.api.Request(ctx, "GET", "/proxies", nil, &data); e != nil {
		return nil, nil, "", "", e
	}
	raw := domain.Obj(data["proxies"])
	if len(raw) == 0 {
		return nil, nil, "", "", errors.New("核心未返回代理列表")
	}
	_ = b.api.Request(ctx, "GET", "/providers/proxies", nil, &providers)
	merged := domain.Clone(raw)
	sources := map[string]string{}
	for provider, v := range domain.Obj(providers["providers"]) {
		for _, n := range domain.Rows(domain.Obj(v)["proxies"]) {
			name := domain.Str(n["name"])
			if _, exists := merged[name]; !exists {
				merged[name] = n
			}
			sources[name] = provider
		}
	}
	groups := []domain.Object{}
	for name, v := range raw {
		info := domain.Obj(v)
		if _, ok := info["all"]; ok {
			typ := normalized(domain.Str(info["type"]))
			groups = append(groups, domain.Object{"name": name, "type": info["type"], "now": info["now"], "all": info["all"], "manual": typ == "selector" || typ == "select"})
		}
	}
	sort.Slice(groups, func(i, j int) bool { return domain.Str(groups[i]["name"]) < domain.Str(groups[j]["name"]) })
	chosen := domain.Object{}
	for _, g := range groups {
		if g["name"] == context["group"] {
			chosen = g
			break
		}
	}
	if len(chosen) == 0 {
		for _, g := range groups {
			if g["name"] == "PROXY" {
				chosen = g
				break
			}
		}
	}
	if len(chosen) == 0 && len(groups) > 0 {
		chosen = groups[0]
		for _, g := range groups {
			if g["name"] != "GLOBAL" {
				chosen = g
				break
			}
		}
	}
	nodes := []domain.Object{}
	all, _ := chosen["all"].([]any)
	for _, v := range all {
		name := domain.Str(v)
		info := domain.Obj(merged[name])
		typ := normalized(domain.Str(info["type"]))
		if metadataName.MatchString(name) || strings.Contains(name, "://") || typ == "reject" || typ == "rejectdrop" || typ == "compatible" || typ == "pass" {
			continue
		}
		row := b.measuredNode(name, info, sources[name])
		row["index"] = len(nodes) + 1
		nodes = append(nodes, row)
	}
	return groups, nodes, domain.Str(chosen["now"]), domain.Str(chosen["name"]), nil
}
func (b *Backend) Snapshot(ctx context.Context, page int, context domain.Object) (domain.Object, error) {
	if context == nil {
		context = domain.Object{}
	}
	cfg, e := b.settings(false)
	if e != nil {
		return nil, e
	}
	core := b.core(ctx)
	out := domain.Object{"core": core, "settings": cfg, "api": domain.Object{"status": "connected"}, "updated_at": time.Now().UTC().Format(time.RFC3339), "cached": false}
	var config domain.Object
	e = b.api.Request(ctx, "GET", "/configs", nil, &config)
	if e == nil {
		groups, nodes, selected, group, gerr := b.groupNodes(ctx, context)
		e = gerr
		if e == nil {
			out["mode"] = config["mode"]
			out["groups"] = groups
			out["nodes"] = nodes
			out["selected"] = selected
			out["group"] = group
			cfg["mixed_port"] = config["mixed-port"]
			out["lan"] = domain.Object{"enabled": domain.Bool(config["allow-lan"]), "address": config["bind-address"], "port": config["mixed-port"]}
			out["local_proxy"] = fmt.Sprint("127.0.0.1:", config["mixed-port"])
			var version, conn domain.Object
			_ = b.api.Request(ctx, "GET", "/version", nil, &version)
			core["version"] = version["version"]
			if b.api.Request(ctx, "GET", "/connections", nil, &conn) == nil {
				core["connections"] = len(domain.Rows(conn["connections"]))
				core["upload"] = conn["uploadTotal"]
				core["download"] = conn["downloadTotal"]
				core["upload_total"] = conn["uploadTotal"]
				core["download_total"] = conn["downloadTotal"]
				now := time.Now()
				rates := domain.Object{"upload": nil, "download": nil}
				if b.previous != nil && b.previous["pid"] == core["pid"] {
					dt := now.Sub(b.previous["at"].(time.Time)).Seconds()
					if dt > 0 && domain.Num(conn["uploadTotal"]) >= domain.Num(b.previous["up"]) && domain.Num(conn["downloadTotal"]) >= domain.Num(b.previous["down"]) {
						rates["upload"] = (domain.Num(conn["uploadTotal"]) - domain.Num(b.previous["up"])) / dt
						rates["download"] = (domain.Num(conn["downloadTotal"]) - domain.Num(b.previous["down"])) / dt
					}
				}
				b.previous = domain.Object{"at": now, "up": conn["uploadTotal"], "down": conn["downloadTotal"], "pid": core["pid"]}
				b.trend = append(b.trend, rates)
				if len(b.trend) > 30 {
					b.trend = b.trend[len(b.trend)-30:]
				}
				out["realtime"] = domain.Object{"upload": rates["upload"], "download": rates["download"], "trend": append([]domain.Object{}, b.trend...)}
			}
			b.addMapNodes(ctx, out, page)
			b.mu.Lock()
			b.cache = domain.Clone(out)
			b.mu.Unlock()
		}
	}
	if e != nil {
		kind := "unreachable"
		var ae *APIError
		if errors.As(e, &ae) {
			kind = ae.Kind
		}
		if core["active"] == false && b.Local() {
			kind = "stopped"
		}
		b.mu.Lock()
		previous := domain.Clone(b.cache)
		b.mu.Unlock()
		for _, key := range []string{"groups", "nodes", "selected", "group", "mode", "realtime", "lan", "all_nodes"} {
			if v, ok := previous[key]; ok {
				out[key] = v
			}
		}
		out["cached"] = len(previous) > 0
		out["last_success_at"] = previous["updated_at"]
		out["api"] = domain.Object{"status": kind, "message": b.Safe(e)}
		if page == 0 {
			out["all_nodes_error"] = b.Safe(e)
		}
		if out["all_nodes"] != nil {
			out["all_nodes_cached"] = true
		}
	}
	if b.Local() {
		port := domain.Int(cfg["mixed_port"])
		if port == 0 {
			port = 7890
		}
		out["system_proxy"] = b.proxyStatus(ctx, port)
		tun, te := b.TunStatus(ctx)
		if te != nil {
			tun = domain.Object{"enabled": nil, "available": false, "pending": nil, "message": b.Safe(te)}
		}
		out["tun"] = tun
	} else {
		out["system_proxy"] = domain.Object{"available": false}
		out["tun"] = domain.Object{"available": false}
	}
	profiles, e := b.manager.List()
	if e != nil {
		out["profiles"] = []domain.Object{}
		out["message"] = b.Safe(e)
	} else {
		out["profiles"] = profiles
	}
	if page == 0 || page == 3 {
		store, se := b.traffic()
		if se == nil {
			period, date, rank := domain.Str(context["period"]), domain.Str(context["date"]), domain.Str(context["rank"])
			if page == 0 || period == "" {
				period = "day"
			}
			if page == 0 {
				date = ""
			}
			if rank == "" {
				rank = "app"
			}
			stats, se := store.Query(period, date, rank)
			if se == nil {
				if page == 3 {
					rankings := domain.Object{}
					for _, kind := range []string{"app", "domain", "node"} {
						r, qe := store.Query(period, domain.Str(stats["date"]), kind)
						if qe == nil {
							rankings[kind] = r["rankings"]
						}
					}
					stats["rankings_by"] = rankings
				}
				out["stats"] = stats
			}
		}
		if out["stats"] == nil {
			out["stats"] = domain.Object{"status": "unavailable", "empty_reason": "流量采样尚未开始或数据库暂时不可用"}
		}
	}
	out["diagnostics"] = b.diagnostics(ctx, page, context, core, domain.Obj(out["api"]))
	out["exit"] = domain.Clone(b.exit)
	return out, nil
}
func (b *Backend) diagnostics(ctx context.Context, page int, context, core, api domain.Object) domain.Object {
	out := domain.Object{"about": domain.Object{"version": domain.Version, "config_path": b.opts.ConfigFile, "state_path": b.opts.StateDir, "database": filepath.Join(b.opts.StateDir, "traffic.sqlite3"), "control_url": b.api.Base}}
	b.mu.Lock()
	logs := append([]domain.Object{}, b.logs...)
	b.mu.Unlock()
	if page == 5 {
		if time.Since(b.lastJournal) > 5*time.Second {
			raw, e := b.run(ctx, "journalctl", "-u", "mihomo.service", "-u", "mihomo-tui-collector.service", "-n", "160", "--no-pager", "-o", "json")
			if e == nil {
				b.journal = nil
				for _, line := range strings.Split(raw, "\n") {
					var row domain.Object
					if json.Unmarshal([]byte(line), &row) != nil {
						continue
					}
					when, _ := strconv.ParseInt(domain.Str(row["__REALTIME_TIMESTAMP"]), 10, 64)
					level := "info"
					p := domain.Int(row["PRIORITY"])
					if p <= 3 {
						level = "error"
					} else if p == 4 {
						level = "warning"
					} else if p == 7 {
						level = "debug"
					}
					b.journal = append(b.journal, domain.Object{"time": time.UnixMicro(when).UTC().Format(time.RFC3339), "level": level, "source": domain.Str(row["_SYSTEMD_UNIT"]), "message": b.Safe(row["MESSAGE"])})
				}
			}
			b.lastJournal = time.Now()
		}
		logs = append(append([]domain.Object{}, b.journal...), logs...)
		providers := []domain.Object{}
		for _, kind := range []string{"proxy", "rule"} {
			collection := "/providers/proxies"
			if kind == "rule" {
				collection = "/providers/rules"
			}
			var data domain.Object
			if b.api.Request(ctx, "GET", collection, nil, &data) == nil {
				for name, v := range domain.Obj(data["providers"]) {
					row := domain.Obj(v)
					providers = append(providers, domain.Object{"name": name, "kind": kind, "updated_at": row["updatedAt"], "status": "available", "count": len(domain.Rows(row["proxies"]))})
				}
			}
		}
		out["providers"] = providers
	}
	counts := domain.Object{"all": len(logs)}
	visible := []domain.Object{}
	for _, row := range logs {
		level := domain.Str(row["level"])
		counts[level] = domain.Int(counts[level]) + 1
		filter := domain.Str(context["log_level"])
		search := strings.ToLower(domain.Str(context["log_search"]))
		if (filter == "" || filter == "all" || filter == level) && (search == "" || strings.Contains(strings.ToLower(domain.Str(row["message"])), search)) {
			visible = append(visible, row)
		}
	}
	out["logs"] = visible
	out["log_counts"] = counts
	out["status"] = domain.Object{"core": core, "api": api}
	return out
}
func (b *Backend) exportPath(path, name string) (string, error) {
	dir := filepath.Join(b.opts.StateDir, "exports")
	if e := domain.PrivateDir(dir); e != nil {
		return "", e
	}
	if path == "" {
		return filepath.Join(dir, name), nil
	}
	p, e := filepath.Abs(path)
	if e != nil {
		return "", e
	}
	resolved, e := filepath.EvalSymlinks(filepath.Dir(p))
	if e != nil {
		return "", errors.New("导出目录不存在")
	}
	p = filepath.Join(resolved, filepath.Base(p))
	for _, root := range []string{"/etc", "/usr", "/run", "/var/lib/mihomo", "/var/lib/mihomo-menu"} {
		if p == root || strings.HasPrefix(p, root+"/") {
			return "", errors.New("导出不能覆盖系统文件")
		}
	}
	if strings.HasPrefix(p, b.opts.StateDir+"/") && !strings.HasPrefix(p, dir+"/") {
		return "", errors.New("导出不能覆盖状态文件")
	}
	return p, nil
}
func (b *Backend) NeedLocal() error {
	if !b.Local() {
		return errors.New("此操作管理运行机器的服务与配置，请切回本地接口")
	}
	return nil
}
func pathName(s string) string { return url.PathEscape(s) }
