package profiles

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"mihomo-tui/internal/domain"
)

type journal struct {
	Version         int                      `json:"version"`
	Apply           bool                     `json:"apply"`
	Files           map[string]*fileSnapshot `json:"files"`
	Config          *fileSnapshot            `json:"config"`
	Runtime         domain.Object            `json:"runtime"`
	ProviderTouched bool                     `json:"provider_touched"`
	Provider        *fileSnapshot            `json:"provider"`
}
type changes struct {
	index           domain.Object
	archives        map[string][]byte
	candidate       []byte
	provider        []byte
	settings        []byte
	stats           map[string][]byte
	selections      domain.Object
	runtimeSettings domain.Object
}

func (m *Manager) request(ctx context.Context, method, path string, payload any) (domain.Object, error) {
	if m.o.Controller == nil {
		return nil, errors.New("无法确认核心运行状态")
	}
	var out domain.Object
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	if e := m.o.Controller.Request(ctx, method, path, payload, &out); e != nil {
		return nil, errors.New("核心接口操作失败，请检查核心状态和认证")
	}
	return out, nil
}
func (m *Manager) runtime(ctx context.Context) (domain.Object, error) {
	c, e := m.request(ctx, "GET", "/configs", nil)
	if e != nil {
		return nil, e
	}
	p, e := m.request(ctx, "GET", "/proxies", nil)
	if e != nil {
		return nil, e
	}
	all, ok := p["proxies"].(map[string]any)
	if c == nil || !ok {
		return nil, errors.New("无法确认核心运行状态，未替换配置")
	}
	selection := domain.Object{}
	for k, v := range all {
		item := domain.Obj(v)
		typ := strings.ToLower(domain.Str(item["type"]))
		if typ == "select" || typ == "selector" {
			if s, ok := item["now"].(string); ok {
				selection[k] = s
			}
		}
	}
	configs := domain.Object{}
	for _, k := range runtimeKeys {
		if v, ok := c[k]; ok {
			configs[k] = v
		}
	}
	return domain.Object{"configs": configs, "selections": selection, "tun": c["tun"]}, nil
}
func (m *Manager) tunFilesOff() error {
	for _, name := range []string{"pending.json", "confirmed.json"} {
		p := filepath.Join(m.o.TunStateDir, name)
		if _, e := os.Lstat(p); e == nil || !errors.Is(e, os.ErrNotExist) {
			return errors.New("TUN 存在开启或恢复记录，请先关闭 TUN 再替换配置")
		}
	}
	_, cur, e := m.current()
	if e != nil {
		return e
	}
	if value, present := domain.Obj(cur["tun"])["enable"]; present {
		enabled, known := value.(bool)
		if !known || enabled {
			return errors.New("TUN 已开启，请先关闭 TUN 再替换配置")
		}
	}
	return nil
}
func (m *Manager) tunOff(runtime domain.Object) error {
	if e := m.tunFilesOff(); e != nil {
		return e
	}
	tun, ok := runtime["tun"].(map[string]any)
	enabled, known := tun["enable"].(bool)
	if !ok || !known || enabled {
		return errors.New("TUN 已开启或状态无法确认，请先关闭 TUN 再替换配置")
	}
	return nil
}
func same(a, b any) bool {
	aa, _ := json.Marshal(a)
	bb, _ := json.Marshal(b)
	return string(aa) == string(bb)
}
func (m *Manager) verify(ctx context.Context, b []byte) error {
	d, e := parseDocument(b)
	if e != nil {
		return e
	}
	exp := d.object
	c, e := m.request(ctx, "GET", "/configs", nil)
	if e != nil {
		return e
	}
	mode := domain.Str(exp["mode"])
	if mode == "" {
		mode = "rule"
	}
	if !strings.EqualFold(domain.Str(c["mode"]), mode) {
		return errors.New("核心模式回读与候选配置不一致")
	}
	for _, k := range []string{"mixed-port", "port", "socks-port", "redir-port", "tproxy-port", "allow-lan", "bind-address", "ipv6", "log-level"} {
		if v, ok := exp[k]; ok && !same(v, c[k]) {
			return errors.New("核心监听或基础设置回读与候选配置不一致")
		}
	}
	tun, ok := c["tun"].(map[string]any)
	enabled, known := tun["enable"].(bool)
	if !ok || !known || enabled {
		return errors.New("核心 TUN 状态回读不符合关闭要求")
	}
	if groups := domain.Rows(exp["proxy-groups"]); len(groups) > 0 {
		p, e := m.request(ctx, "GET", "/proxies", nil)
		if e != nil {
			return e
		}
		actual, ok := p["proxies"].(map[string]any)
		if !ok {
			return errors.New("核心策略组回读无效")
		}
		for _, g := range groups {
			if _, ok := actual[domain.Str(g["name"])]; !ok {
				return errors.New("核心策略组回读不完整")
			}
		}
	}
	if rules, ok := exp["rules"]; ok && rules != nil {
		p, e := m.request(ctx, "GET", "/rules", nil)
		if e != nil {
			return e
		}
		actual, ok := p["rules"].([]any)
		if !ok || len(actual) != len(anyRows(rules)) {
			return errors.New("核心规则数量回读与候选配置不一致")
		}
	}
	return nil
}
func (m *Manager) load(ctx context.Context, b []byte) error {
	if _, e := m.request(ctx, "PUT", "/configs?force=true", domain.Object{"payload": string(b)}); e != nil {
		return e
	}
	return m.verify(ctx, b)
}
func (m *Manager) selections(ctx context.Context, selected domain.Object) error {
	if selected == nil {
		return nil
	}
	if _, e := validateSelections(selected); e != nil {
		return e
	}
	if len(selected) == 0 {
		return nil
	}
	p, e := m.request(ctx, "GET", "/proxies", nil)
	if e != nil {
		return e
	}
	all, ok := p["proxies"].(map[string]any)
	if !ok {
		return errors.New("无法确认策略组选择")
	}
	applied := domain.Object{}
	for k, v := range selected {
		item := domain.Obj(all[k])
		typ := strings.ToLower(domain.Str(item["type"]))
		if typ != "select" && typ != "selector" {
			continue
		}
		available := false
		for _, n := range anyRows(item["all"]) {
			if n == v {
				available = true
				break
			}
		}
		if !available {
			continue
		}
		if _, e := m.request(ctx, "PUT", "/proxies/"+url.PathEscape(k), domain.Object{"name": v}); e != nil {
			return e
		}
		applied[k] = v
	}
	if len(applied) > 0 {
		p, e = m.request(ctx, "GET", "/proxies", nil)
		if e != nil {
			return e
		}
		all, ok = p["proxies"].(map[string]any)
		if !ok {
			return errors.New("恢复节点选择回读失败")
		}
		for k, v := range applied {
			if domain.Obj(all[k])["now"] != v {
				return errors.New("恢复节点选择回读失败")
			}
		}
	}
	return nil
}
func (m *Manager) restoreRuntime(ctx context.Context, b []byte, r domain.Object) error {
	if e := m.load(ctx, b); e != nil {
		return e
	}
	patch := domain.Obj(r["configs"])
	if len(patch) > 0 {
		if _, e := m.request(ctx, "PATCH", "/configs", patch); e != nil {
			return e
		}
		out, e := m.request(ctx, "GET", "/configs", nil)
		if e != nil {
			return e
		}
		for k, v := range patch {
			if !same(v, out[k]) {
				return errors.New("恢复核心运行设置回读失败")
			}
		}
	}
	return m.selections(ctx, domain.Obj(r["selections"]))
}
func validSnapshot(s *fileSnapshot, private bool) error {
	if s == nil {
		return nil
	}
	mask := uint32(022)
	if private {
		mask = 077
	}
	if s.UID != os.Geteuid() || s.GID < 0 || s.Mode > 0777 || s.Mode&mask != 0 || int64(len(s.Data)) > maxBackup {
		return errors.New("配置恢复记录的权限或内容无效")
	}
	return nil
}
func (m *Manager) restoreJournal(ctx context.Context, j *journal) error {
	if j.Version != 1 || j.Files == nil || len(j.Files) > maxProfiles*2+8 {
		return errors.New("配置事务恢复记录无效")
	}
	if e := validSnapshot(j.Config, false); e != nil {
		return e
	}
	if e := validSnapshot(j.Provider, false); e != nil {
		return e
	}
	if j.Apply && (j.Config == nil || j.Runtime == nil) {
		return errors.New("核心恢复记录不完整")
	}
	if j.Apply {
		if _, e := parseDocument(j.Config.Data); e != nil {
			return e
		}
		if _, e := validateSelections(j.Runtime["selections"]); e != nil {
			return e
		}
	}
	paths := map[string]string{}
	for rel, s := range j.Files {
		p, e := m.statePath(rel)
		if e != nil {
			return e
		}
		if e = validSnapshot(s, true); e != nil {
			return e
		}
		paths[rel] = p
	}
	failed := false
	// Restore disk state even when the runtime cannot be reached.
	if j.ProviderTouched {
		if e := restoreFile(m.o.ProviderFile, j.Provider); e != nil {
			failed = true
		}
	}
	if j.Apply {
		if e := restoreFile(m.o.ConfigFile, j.Config); e != nil {
			failed = true
		}
	}
	for rel, p := range paths {
		if strings.HasPrefix(rel, "profiles/") {
			if e := domain.PrivateDir(filepath.Dir(p)); e != nil {
				failed = true
				continue
			}
		}
		var e error
		if isStats(rel) {
			if j.Files[rel] == nil {
				e = m.clearStats(ctx, p)
			} else {
				e = m.installStats(ctx, p, j.Files[rel].Data)
			}
		} else {
			e = restoreFile(p, j.Files[rel])
		}
		if e != nil {
			failed = true
		}
	}
	if j.Apply {
		if e := m.restoreRuntime(ctx, j.Config.Data, j.Runtime); e != nil {
			failed = true
		}
	}
	if failed {
		return errors.New("配置恢复未完成，恢复记录已保留")
	}
	return nil
}
func (m *Manager) recoverLocked(ctx context.Context) error {
	p := filepath.Join(m.o.Root, "transaction.json")
	if missing(p) {
		return nil
	}
	b, e := safeRead(p, maxBackup*2, true, os.Geteuid())
	if e != nil {
		return e
	}
	var j journal
	if json.Unmarshal(b, &j) != nil {
		return errors.New("存在无效的未完成配置事务记录")
	}
	if _, touched := j.Files["settings.json"]; touched {
		unlock, e := domain.Lock(filepath.Join(m.o.Root, "settings.lock"))
		if e != nil {
			return e
		}
		defer unlock()
	}
	if j.Apply {
		if e = m.tunFilesOff(); e != nil {
			return e
		}
		if r, e := m.runtime(ctx); e == nil {
			if e = m.tunOff(r); e != nil {
				return e
			}
		}
	}
	if e = m.restoreJournal(ctx, &j); e != nil {
		return errors.New("存在未完成的配置事务；恢复未完成，请检查核心、TUN 和私有恢复文件")
	}
	if os.Remove(p) != nil {
		return errors.New("恢复已完成，但无法清理恢复记录")
	}
	return nil
}
func (m *Manager) transaction(ctx context.Context, c changes) error {
	if c.settings != nil {
		unlock, e := domain.Lock(filepath.Join(m.o.Root, "settings.lock"))
		if e != nil {
			return e
		}
		defer unlock()
	}
	if _, e := m.validateIndex(c.index); e != nil {
		return e
	}
	if c.archives == nil {
		c.archives = map[string][]byte{}
	}
	if c.stats == nil {
		c.stats = map[string][]byte{}
	}
	j := journal{Version: 1, Apply: c.candidate != nil, Files: map[string]*fileSnapshot{}, ProviderTouched: c.provider != nil}
	var e error
	if j.Apply {
		persistent := domain.Object{}
		for _, k := range []string{"mode", "log-level", "ipv6"} {
			if v, ok := c.runtimeSettings[k]; ok {
				persistent[k] = v
			}
		}
		if v, ok := persistent["mode"]; ok {
			s, ok := v.(string)
			if !ok || (s != "rule" && s != "global" && s != "direct") {
				return errors.New("备份中的核心模式无效")
			}
		}
		if v, ok := persistent["log-level"]; ok {
			if v != "debug" && v != "info" && v != "warning" && v != "error" && v != "silent" {
				return errors.New("备份中的日志级别无效")
			}
		}
		if v, ok := persistent["ipv6"]; ok {
			if _, ok = v.(bool); !ok {
				return errors.New("备份中的 IPv6 设置无效")
			}
		}
		if len(persistent) > 0 {
			c.candidate, e = replaceTop(c.candidate, persistent)
			if e != nil {
				return e
			}
		}
		j.Config, _, e = m.current()
		if e != nil {
			return e
		}
		j.Runtime, e = m.runtime(ctx)
		if e != nil {
			return e
		}
		if e = m.tunOff(j.Runtime); e != nil {
			return e
		}
		if e = m.validate(ctx, c.candidate, c.provider); e != nil {
			return e
		}
		if c.provider != nil {
			j.Provider, e = snapshot(m.o.ProviderFile, true, os.Geteuid(), maxConfig)
			if e != nil {
				return e
			}
			if j.Provider == nil {
				return errors.New("原始文件订阅资源不存在，未替换配置")
			}
		}
	}
	targets := map[string][]byte{}
	for k, v := range c.archives {
		targets[k] = v
	}
	if c.settings != nil {
		targets["settings.json"] = c.settings
	}
	targets["profiles.json"], e = marshal(c.index)
	if e != nil {
		return errors.New("索引编码失败")
	}
	for rel := range targets {
		p, e := m.statePath(rel)
		if e != nil {
			return e
		}
		if strings.HasPrefix(rel, "profiles/") {
			if e = domain.PrivateDir(filepath.Dir(p)); e != nil {
				return e
			}
		}
		j.Files[rel], e = snapshot(p, true, os.Geteuid(), maxBackup)
		if e != nil {
			return e
		}
	}
	for rel := range c.stats {
		if !isStats(rel) {
			return errors.New("统计恢复路径无效")
		}
		p := filepath.Join(m.o.Root, rel)
		if !missing(p) {
			b, e := m.sqliteSnapshot(ctx, p)
			if e != nil {
				return e
			}
			s, e := snapshot(p, true, os.Geteuid(), maxBackup)
			if e != nil {
				return e
			}
			s.Data = b
			j.Files[rel] = s
		} else {
			j.Files[rel] = nil
		}
	}
	encoded, e := marshal(j)
	if e != nil || int64(len(encoded)) > maxBackup*2 {
		return errors.New("恢复记录超过大小限制")
	}
	jp := filepath.Join(m.o.Root, "transaction.json")
	if e = m.privateWrite(jp, encoded); e != nil {
		return e
	}
	commit := func() error {
		if j.Apply {
			if c.provider != nil {
				s := *j.Provider
				s.Data = c.provider
				if e := restoreFile(m.o.ProviderFile, &s); e != nil {
					return e
				}
			}
			s := *j.Config
			s.Data = c.candidate
			if e := restoreFile(m.o.ConfigFile, &s); e != nil {
				return e
			}
			if e := m.load(ctx, c.candidate); e != nil {
				return e
			}
			if e := m.selections(ctx, c.selections); e != nil {
				return e
			}
		}
		for rel, b := range targets {
			if rel == "profiles.json" {
				continue
			}
			p, _ := m.statePath(rel)
			if e := m.privateWrite(p, b); e != nil {
				return e
			}
		}
		for rel, b := range c.stats {
			if e := m.installStats(ctx, filepath.Join(m.o.Root, rel), b); e != nil {
				return e
			}
		}
		if e := m.saveIndex(c.index); e != nil {
			return e
		}
		if e := os.Remove(jp); e != nil {
			return errors.New("无法清理事务记录")
		}
		return nil
	}
	if e = commit(); e == nil {
		return nil
	}
	// Cancellation never interrupts the best effort rollback.
	rctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	if m.rollbackHook != nil {
		if e = m.rollbackHook(); e != nil {
			return errors.New("配置操作失败且恢复未完成；原始恢复记录已保留")
		}
	}
	if e = m.restoreJournal(rctx, &j); e != nil {
		return errors.New("配置操作失败且恢复未完成；原始恢复记录已保留，请检查核心状态")
	}
	if e = os.Remove(jp); e != nil {
		return errors.New("原状态已恢复，但恢复记录未能清理")
	}
	return errors.New("配置操作失败，已恢复之前的文件、运行设置与活动配置")
}
