package backend

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mihomo-tui/internal/domain"
	"net"
	"net/http"
	"net/url"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"
)

func (b *Backend) Perform(ctx context.Context, action string, p domain.Object, progress func(domain.Object)) (domain.Object, error) {
	b.operation.Lock()
	defer b.operation.Unlock()
	if p == nil {
		p = domain.Object{}
	}
	result, e := b.perform(ctx, action, p, progress)
	if e != nil {
		b.log("error", b.Safe(e))
		return nil, errors.New(b.Safe(e))
	}
	b.invalidate()
	return result, nil
}
func (b *Backend) perform(ctx context.Context, action string, p domain.Object, progress func(domain.Object)) (domain.Object, error) {
	switch action {
	case "core.start", "core.restart", "core.stop", "core.enable":
		if e := b.NeedLocal(); e != nil {
			return nil, e
		}
		verb := strings.TrimPrefix(action, "core.")
		if action == "core.stop" {
			tun, e := b.TunStatus(ctx)
			if e != nil {
				return nil, e
			}
			if domain.Bool(tun["pending"]) || domain.Bool(tun["enabled"]) {
				if _, e = b.TunSet(ctx, false); e != nil {
					return nil, errors.New("TUN恢复未完成，保留核心运行")
				}
			}
			port, e := b.currentPort(ctx)
			if e != nil {
				return nil, e
			}
			proxy := b.proxyStatus(ctx, port)
			if proxy["managed"] == nil {
				return nil, errors.New("系统代理恢复状态未确认，保留核心运行")
			}
			if domain.Bool(proxy["managed"]) {
				if _, e = b.proxySet(ctx, false, port); e != nil {
					return nil, errors.New("系统代理恢复未完成，保留核心运行")
				}
			}
		}
		if action == "core.enable" {
			if domain.Bool(p["enabled"]) {
				verb = "enable"
			} else {
				verb = "disable"
			}
		}
		if _, e := b.run(ctx, "systemctl", verb, "mihomo.service"); e != nil {
			return nil, errors.New("核心服务操作失败")
		}
		b.invalidate()
		s := b.core(ctx)
		if action == "core.stop" && s["active"] != false {
			return nil, errors.New("核心停止未能确认")
		}
		if (action == "core.start" || action == "core.restart") && s["active"] != true {
			return nil, errors.New("核心启动未能确认")
		}
		if action == "core.enable" {
			if s["enabled"] != domain.Bool(p["enabled"]) {
				return nil, errors.New("开机启动未能确认")
			}
			if e := b.setSetting("core_autostart", p["enabled"]); e != nil {
				return nil, e
			}
		}
		return domain.Object{"message": "核心服务状态已更新"}, nil
	case "mode.set":
		mode := domain.Str(p["mode"])
		if mode != "rule" && mode != "global" && mode != "direct" {
			return nil, errors.New("网络模式无效")
		}
		if e := b.configChange(ctx, domain.Object{"mode": mode}); e != nil {
			return nil, e
		}
		return domain.Object{"mode": mode, "message": "网络模式已更新"}, nil
	case "lan.set":
		if _, ok := p["enabled"].(bool); !ok {
			return nil, errors.New("开关参数无效")
		}
		if e := b.networkOff(ctx); e != nil {
			return nil, e
		}
		address := "127.0.0.1"
		if domain.Bool(p["enabled"]) {
			address = "*"
		}
		if e := b.configChange(ctx, domain.Object{"allow-lan": p["enabled"], "bind-address": address}); e != nil {
			return nil, e
		}
		return domain.Object{"message": "代理监听已更新；控制接口保持原地址"}, nil
	case "proxy.set":
		if e := b.NeedLocal(); e != nil {
			return nil, e
		}
		enabled, ok := p["enabled"].(bool)
		if !ok {
			return nil, errors.New("系统代理参数无效")
		}
		unlock, e := domain.Lock(b.opts.LockFile)
		if e != nil {
			return nil, e
		}
		defer unlock()
		port, e := b.currentPort(ctx)
		if e != nil {
			return nil, e
		}
		return b.proxySet(ctx, enabled, port)
	case "tun.set":
		enabled, ok := p["enabled"].(bool)
		if !ok {
			return nil, errors.New("TUN开关参数无效")
		}
		return b.TunSet(ctx, enabled)
	case "tun.confirm":
		if e := b.NeedLocal(); e != nil {
			return nil, e
		}
		return b.TunConfirm(ctx)
	case "tun.rollback":
		if e := b.NeedLocal(); e != nil {
			return nil, e
		}
		return b.TunRollback(ctx, domain.Bool(p["pending_only"]))
	case "node.select":
		return b.selectNode(ctx, p)
	case "node.test", "nodes.test":
		if action == "node.test" {
			p = domain.Clone(p)
			p["scope"] = "node"
		}
		return b.tests(ctx, p, progress)
	case "settings.port":
		if e := b.NeedLocal(); e != nil {
			return nil, e
		}
		port := domain.Int(p["port"])
		if port < 1 || port > 65535 || domain.Num(p["port"]) != float64(port) {
			return nil, errors.New("混合端口须为1–65535整数")
		}
		if e := b.networkOff(ctx); e != nil {
			return nil, e
		}
		s := b.proxyStatus(ctx, port)
		if domain.Bool(s["enabled"]) || domain.Bool(s["managed"]) || s["managed"] == nil {
			return nil, errors.New("请先恢复系统代理再修改端口")
		}
		if e := b.configChange(ctx, domain.Object{"mixed-port": port}); e != nil {
			return nil, e
		}
		return domain.Object{"message": "混合代理端口已更新"}, nil
	case "settings.set":
		key := domain.Str(p["key"])
		if e := validateSetting(key, p["value"]); e != nil {
			return nil, e
		}
		if key == "core_autostart" {
			return b.perform(ctx, "core.enable", domain.Object{"enabled": p["value"]}, progress)
		}
		if key == "control_url" || key == "control_token" {
			tun, e := b.TunStatus(ctx)
			if e != nil || domain.Bool(tun["pending"]) {
				return nil, errors.New("请先确认或恢复TUN")
			}
		}
		if e := b.setSetting(key, p["value"]); e != nil {
			return nil, e
		}
		if key == "control_url" || key == "control_token" {
			if b.api != b.local {
				b.api.Close()
			}
			if e := b.configureAPI(); e != nil {
				return nil, e
			}
		}
		if key == "stats_timezone" {
			if b.stats != nil {
				_ = b.stats.Close()
				b.stats = nil
			}
			if _, e := b.run(ctx, "systemctl", "try-restart", "mihomo-tui-collector.service"); e != nil {
				return nil, errors.New("时区已保存，后台采集器重启失败")
			}
		}
		cfg, e := b.settings(false)
		return domain.Object{"settings": cfg, "message": "设置已保存"}, e
	case "settings.reset":
		cfg, e := b.settings(true)
		if e != nil {
			return nil, e
		}
		previous := domain.Clone(cfg)
		for _, key := range []string{"language", "theme", "color_mode", "glyph_mode", "accent", "refresh_seconds", "log_follow", "show_trend", "test_timeout_ms", "core_autostart", "stats_sample_seconds", "stats_minute_days", "stats_daily_days", "stats_timezone"} {
			cfg[key] = defaults()[key]
		}
		oldEnabled := domain.Bool(b.core(ctx)["enabled"])
		desired := domain.Bool(cfg["core_autostart"])
		if desired != oldEnabled {
			verb := "disable"
			if desired {
				verb = "enable"
			}
			if _, e = b.run(ctx, "systemctl", verb, "mihomo.service"); e != nil {
				return nil, e
			}
		}
		if e = domain.WriteJSON(filepath.Join(b.opts.StateDir, "settings.json"), cfg); e != nil {
			return nil, e
		}
		if cfg["stats_timezone"] != previous["stats_timezone"] {
			if _, e = b.run(ctx, "systemctl", "try-restart", "mihomo-tui-collector.service"); e != nil {
				_ = domain.WriteJSON(filepath.Join(b.opts.StateDir, "settings.json"), previous)
				return nil, errors.New("恢复默认失败，之前设置已恢复")
			}
		}
		return domain.Object{"message": "基础设置已恢复，订阅和历史保留"}, nil
	case "stats.clear":
		s, e := b.traffic()
		if e != nil {
			return nil, e
		}
		if e = s.Clear(); e != nil {
			return nil, e
		}
		return domain.Object{"message": "流量历史已清理，采样基线重新建立"}, nil
	case "stats.export":
		s, e := b.traffic()
		if e != nil {
			return nil, e
		}
		period := domain.Str(p["period"])
		if period == "" {
			period = "day"
		}
		rank := domain.Str(p["rank"])
		if rank == "" {
			rank = "app"
		}
		data, e := s.Export(period, domain.Str(p["date"]), rank)
		if e != nil {
			return nil, e
		}
		path, e := b.exportPath(domain.Str(p["path"]), fmt.Sprintf("traffic-%d.csv", time.Now().UnixNano()))
		if e != nil {
			return nil, e
		}
		if e = domain.AtomicWrite(path, data, 0600); e != nil {
			return nil, e
		}
		return domain.Object{"path": path, "message": "流量CSV已导出"}, nil
	case "provider.update":
		kind := domain.Str(p["kind"])
		collection := "/providers/proxies"
		if kind == "rule" {
			collection = "/providers/rules"
		} else if kind != "proxy" && kind != "" {
			return nil, errors.New("资源类型无效")
		}
		var resources domain.Object
		if e := b.api.Request(ctx, "GET", collection, nil, &resources); e != nil {
			return nil, e
		}
		name := domain.Str(p["name"])
		if domain.Obj(resources["providers"])[name] == nil {
			return nil, errors.New("资源不存在")
		}
		if e := b.api.Request(ctx, "PUT", collection+"/"+pathName(name), nil, nil); e != nil {
			return nil, e
		}
		return domain.Object{"message": "资源更新已请求，请刷新查看时间"}, nil
	case "diagnostic.export", "logs.export":
		snapshot, e := b.Snapshot(ctx, 5, p)
		if e != nil {
			return nil, e
		}
		public := domain.Object{"version": domain.Version, "core": snapshot["core"], "api": snapshot["api"], "network": domain.Object{"tun": snapshot["tun"], "system_proxy": snapshot["system_proxy"]}, "diagnostics": snapshot["diagnostics"]}
		if action == "logs.export" || p["kind"] == "logs" {
			public = domain.Object{"version": domain.Version, "logs": domain.Obj(snapshot["diagnostics"])["logs"]}
		}
		data, e := json.MarshalIndent(public, "", "  ")
		if e != nil {
			return nil, e
		}
		for _, secret := range []string{b.local.Secret, b.api.Secret} {
			if secret != "" {
				data = []byte(strings.ReplaceAll(string(data), secret, "[已隐藏]"))
			}
		}
		path, e := b.exportPath(domain.Str(p["path"]), fmt.Sprintf("diagnostics-%d.json", time.Now().UnixNano()))
		if e != nil {
			return nil, e
		}
		if e = domain.AtomicWrite(path, data, 0600); e != nil {
			return nil, e
		}
		return domain.Object{"path": path, "message": "脱敏诊断已导出"}, nil
	case "exit.detect":
		if e := b.NeedLocal(); e != nil {
			return nil, e
		}
		port, e := b.currentPort(ctx)
		if e != nil {
			return nil, e
		}
		proxy, _ := url.Parse(fmt.Sprintf("http://127.0.0.1:%d", port))
		t := http.DefaultTransport.(*http.Transport).Clone()
		t.Proxy = http.ProxyURL(proxy)
		defer t.CloseIdleConnections()
		c := &http.Client{Transport: t, Timeout: 8 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return errors.New("redirect") }}
		req, e := http.NewRequestWithContext(ctx, "GET", "https://api.ipify.org?format=json", nil)
		if e != nil {
			return nil, e
		}
		r, e := c.Do(req)
		if e != nil {
			return nil, errors.New("出口检测失败")
		}
		defer r.Body.Close()
		raw, e := io.ReadAll(io.LimitReader(r.Body, 4097))
		var result domain.Object
		if e != nil || len(raw) > 4096 || json.Unmarshal(raw, &result) != nil || net.ParseIP(domain.Str(result["ip"])) == nil {
			return nil, errors.New("出口检测失败")
		}
		b.exit = domain.Object{"ip": result["ip"], "status": "available", "tested_at": time.Now().UTC().Format(time.RFC3339)}
		return domain.Object{"exit": b.exit, "message": "出口检测完成"}, nil
	}
	if strings.HasPrefix(action, "profile.") {
		p = domain.Clone(p)
		if p["id"] == nil {
			p["id"] = p["profile_id"]
		}
		if strings.Contains(action, "switch") || action == "profile.update" || action == "profile.edit" || action == "profile.delete" {
			if e := b.NeedLocal(); e != nil {
				return nil, e
			}
		}
		if action == "profile.update" && (p["scope"] == "all" || p["scope"] == "current") {
			rows, e := b.manager.List()
			if e != nil {
				return nil, e
			}
			results := []domain.Object{}
			for _, row := range rows {
				if ctx.Err() != nil {
					break
				}
				if p["scope"] == "current" && !domain.Bool(row["active"]) {
					continue
				}
				if domain.Str(row["url_masked"]) == "" {
					continue
				}
				result, e := b.manager.Perform(ctx, "profile.update", domain.Object{"id": row["id"]})
				item := domain.Object{"id": row["id"], "ok": e == nil, "result": result}
				if e != nil {
					item["message"] = b.Safe(e)
				}
				results = append(results, item)
			}
			return domain.Object{"results": results, "message": fmt.Sprintf("已处理%d个订阅，请查看各项结果", len(results))}, nil
		}
		return b.manager.Perform(ctx, action, p)
	}
	if action == "backup.create" {
		return b.manager.Perform(ctx, action, p)
	}
	if action == "backup.restore" {
		return b.restoreBackup(ctx, p)
	}
	return nil, errors.New("操作不存在")
}
func (b *Backend) selectNode(ctx context.Context, p domain.Object) (domain.Object, error) {
	unlock, e := domain.Lock(b.opts.LockFile)
	if e != nil {
		return nil, e
	}
	defer func() { unlock() }()
	group, name := domain.Str(p["group"]), domain.Str(p["name"])
	groups, _, _, _, e := b.groupNodes(ctx, domain.Object{"group": group})
	if e != nil {
		return nil, e
	}
	var selected domain.Object
	for _, g := range groups {
		if domain.Str(g["name"]) == group {
			selected = g
		}
	}
	if selected == nil || !domain.Bool(selected["manual"]) {
		return nil, errors.New("该策略组由核心自动选择，不能手动切换")
	}
	valid := false
	all, ok := selected["all"].([]any)
	if !ok {
		return nil, errors.New("策略组成员格式无效")
	}
	for _, v := range all {
		if domain.Str(v) == name {
			valid = true
		}
	}
	if !valid {
		return nil, errors.New("节点不属于此策略组")
	}
	before := domain.Str(selected["now"])
	expectedID := ""
	if b.Local() {
		rows, err := b.manager.List()
		if err != nil {
			return nil, err
		}
		for _, row := range rows {
			if domain.Bool(row["active"]) {
				expectedID = domain.Str(row["id"])
			}
		}
	}
	path := "/proxies/" + pathName(group)
	if e = b.api.Request(ctx, "PUT", path, domain.Object{"name": name}, nil); e != nil {
		return nil, e
	}
	var current domain.Object
	e = b.api.Request(ctx, "GET", path, nil, &current)
	if e == nil && domain.Str(current["now"]) != name {
		e = errors.New("节点切换读回不一致")
	}
	if e == nil && b.Local() { // The shared mutation lock is already held; record the selection after release.
		unlock()
		unlock = func() {}
		e = b.manager.RecordSelectionFor(ctx, group, name, expectedID)
	}
	if e != nil {
		rollback, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		if re := b.api.Request(rollback, "PUT", path, domain.Object{"name": before}, nil); re != nil {
			return nil, errors.New("节点切换失败，恢复未完成")
		}
		var verify domain.Object
		if re := b.api.Request(rollback, "GET", path, nil, &verify); re != nil || domain.Str(verify["now"]) != before {
			return nil, errors.New("节点切换失败，原节点恢复未能确认")
		}
		return nil, errors.New("节点切换失败，原节点已恢复")
	}
	return domain.Object{"selected": name, "message": "节点已切换"}, nil
}
func testableNode(name string, info domain.Object) bool {
	if metadataName.MatchString(name) || strings.Contains(name, "://") || info["group"] == true {
		return false
	}
	if _, group := info["all"]; group {
		return false
	}
	switch normalized(domain.Str(info["type"])) {
	case "direct", "reject", "rejectdrop", "pass", "passrule", "compatible", "selector", "select", "urltest", "fallback", "loadbalance", "relay":
		return false
	}
	return name != ""
}

// Static proxies and provider proxies have separate controller namespaces.
// Prefer a static proxy when its name also occurs in a provider; resolve other
// duplicate names by provider order so a test always uses the same source.
func (b *Backend) testNodes(ctx context.Context) (map[string]domain.Object, error) {
	var data, providers domain.Object
	if err := b.api.Request(ctx, "GET", "/proxies", nil, &data); err != nil {
		return nil, err
	}
	if err := b.api.Request(ctx, "GET", "/providers/proxies", nil, &providers); err != nil {
		return nil, err
	}
	nodes := map[string]domain.Object{}
	for name, value := range domain.Obj(data["proxies"]) {
		info := domain.Obj(value)
		if testableNode(name, info) {
			row := domain.Clone(info)
			row["name"], row["provider"], row["testable"] = name, "", true
			nodes[name] = row
		}
	}
	providerMap := domain.Obj(providers["providers"])
	providerNames := make([]string, 0, len(providerMap))
	for name := range providerMap {
		providerNames = append(providerNames, name)
	}
	sort.Strings(providerNames)
	for _, provider := range providerNames {
		for _, info := range domain.Rows(domain.Obj(providerMap[provider])["proxies"]) {
			name := domain.Str(info["name"])
			if _, exists := nodes[name]; !exists && testableNode(name, info) {
				row := domain.Clone(info)
				row["name"], row["provider"], row["testable"] = name, provider, true
				nodes[name] = row
			}
		}
	}
	return nodes, nil
}

func (b *Backend) tests(ctx context.Context, p domain.Object, progress func(domain.Object)) (domain.Object, error) {
	cfg, e := b.settings(false)
	if e != nil {
		return nil, e
	}
	registry, e := b.testNodes(ctx)
	if e != nil {
		return nil, e
	}
	scope := domain.Str(p["scope"])
	items := []domain.Object{}
	if scope == "all" {
		for _, row := range registry {
			items = append(items, row)
		}
		sort.Slice(items, func(i, j int) bool { return domain.Str(items[i]["name"]) < domain.Str(items[j]["name"]) })
	} else {
		_, nodes, _, _, err := b.groupNodes(ctx, domain.Object{"group": p["group"]})
		if err != nil {
			return nil, err
		}
		seen := map[string]bool{}
		for _, row := range nodes {
			name := domain.Str(row["name"])
			if scope == "node" && name != domain.Str(p["name"]) {
				continue
			}
			if candidate, exists := registry[name]; exists && !seen[name] && testableNode(name, row) {
				items = append(items, candidate)
				seen[name] = true
			}
		}
	}
	if len(items) == 0 {
		return nil, errors.New("没有可测试的节点")
	}
	limit := domain.Int(cfg["test_concurrency"])
	if limit < 1 {
		limit = 4
	}
	timeout := domain.Int(cfg["test_timeout_ms"])
	if timeout < 100 {
		timeout = 5000
	}
	clientCopy := *b.api.Client
	clientCopy.Timeout = time.Duration(timeout+1000) * time.Millisecond
	apiCopy := *b.api
	apiCopy.Client = &clientCopy
	var mu sync.Mutex
	completed := 0
	results := []domain.Object{}
	jobs := make(chan domain.Object)
	var workers sync.WaitGroup
	for i := 0; i < limit; i++ {
		workers.Add(1)
		go func() {
			defer workers.Done()
			for row := range jobs {
				if ctx.Err() != nil {
					return
				}
				name := domain.Str(row["name"])
				target := "/proxies/" + pathName(name) + "/delay"
				if provider := domain.Str(row["provider"]); provider != "" {
					target = "/providers/proxies/" + pathName(provider) + "/" + pathName(name) + "/healthcheck"
				}
				target += "?timeout=" + fmt.Sprint(timeout) + "&url=" + url.QueryEscape(domain.Str(cfg["test_url"]))
				requestCtx, cancel := context.WithTimeout(ctx, time.Duration(timeout+1000)*time.Millisecond)
				var response domain.Object
				e := apiCopy.Request(requestCtx, "GET", target, nil, &response)
				cancel()
				if ctx.Err() != nil {
					return
				}
				result := domain.Object{"name": name, "status": "error", "delay": nil, "tested_at": time.Now().UTC().Format(time.RFC3339Nano)}
				delayNumber, numeric := response["delay"].(json.Number)
				measuredDelay, delayError := delayNumber.Int64()
				if e == nil && numeric && delayError == nil && measuredDelay >= 0 {
					result["delay"] = response["delay"]
					result["status"] = "available"
					result["last_success_at"] = result["tested_at"]
				} else {
					result["error"] = "测试未返回有效延迟"
					var apiErr *APIError
					switch {
					case errors.Is(e, context.DeadlineExceeded):
						result["status"], result["error"] = "timeout", "测试地址响应超时"
					case errors.As(e, &apiErr):
						switch apiErr.Kind {
						case "timeout":
							result["status"], result["error"] = "timeout", "测试地址响应超时"
						case "probe_failed":
							result["status"], result["error"] = "failed", "测试地址访问失败"
						default:
							result["status"], result["error"] = "error", apiErr.Message
						}
					case e != nil:
						result["status"], result["error"] = "error", "测速请求未完成"
					}
				}
				b.mu.Lock()
				b.delays[name] = domain.Clone(result)
				b.mu.Unlock()
				mu.Lock()
				results = append(results, result)
				completed++
				if progress != nil {
					progress(domain.Object{"done": completed, "total": len(items)})
				}
				mu.Unlock()
			}
		}()
	}
loop:
	for _, row := range items {
		select {
		case jobs <- row:
		case <-ctx.Done():
			break loop
		}
	}
	close(jobs)
	workers.Wait()
	successful, failed, timedOut, failures := 0, 0, 0, 0
	for _, result := range results {
		switch result["status"] {
		case "available":
			successful++
		case "timeout":
			timedOut++
		case "error":
			failures++
		default:
			failed++
		}
	}
	message := fmt.Sprintf("测速完成%d/%d项：成功%d · 失败%d · 超时%d · 异常%d", len(results), len(items), successful, failed, timedOut, failures)
	if ctx.Err() != nil {
		message = fmt.Sprintf("已取消测速，完成%d/%d项", len(results), len(items))
	}
	return domain.Object{"results": results, "message": message, "successful": successful, "failed": failed, "timed_out": timedOut, "errors": failures}, nil
}
