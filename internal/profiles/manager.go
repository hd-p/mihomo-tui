// Package profiles maintains private Mihomo archives and recoverable apply transactions.
package profiles

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"mihomo-tui/internal/domain"
)

type Controller interface {
	Request(context.Context, string, string, any, any) error
}
type Options struct {
	Root, ConfigFile, ProviderFile, LockFile, TunStateDir, CoreBinary string
	Controller                                                        Controller
	ValidationSecret                                                  string
	SubscriptionFile                                                  string
}
type Manager struct {
	o            Options
	validator    func(context.Context, string) error
	httpClient   *http.Client
	rollbackHook func() error
}

func New(o Options) (*Manager, error) {
	if o.Root == "" {
		o.Root = "/var/lib/mihomo-tui"
	}
	if o.ConfigFile == "" {
		o.ConfigFile = "/etc/mihomo/config.yaml"
	}
	if o.ProviderFile == "" {
		o.ProviderFile = "/var/lib/mihomo/providers/subscription.yaml"
	}
	if o.LockFile == "" {
		o.LockFile = "/run/lock/mihomo-apply-subscription.lock"
	}
	if o.TunStateDir == "" {
		o.TunStateDir = "/var/lib/mihomo-menu/tun"
	}
	if o.CoreBinary == "" {
		o.CoreBinary = "/usr/local/bin/mihomo"
	}
	if o.SubscriptionFile == "" {
		o.SubscriptionFile = domain.SubscriptionPath()
	}
	for _, p := range []*string{&o.Root, &o.ConfigFile, &o.ProviderFile, &o.LockFile, &o.TunStateDir, &o.CoreBinary, &o.SubscriptionFile} {
		abs, e := filepath.Abs(*p)
		if e != nil {
			return nil, errors.New("本地配置路径无效")
		}
		*p = filepath.Clean(abs)
	}
	m := &Manager{o: o}
	if e := m.ensure(); e != nil {
		return nil, e
	}
	return m, nil
}
func (m *Manager) metadata(name, source, u string) (domain.Object, error) {
	name, e := validName(name)
	if e != nil {
		return nil, e
	}
	id := newID()
	if id == "" {
		return nil, errors.New("无法建立配置编号")
	}
	return domain.Object{"id": id, "name": name, "source": source, "url": u, "created_at": now(), "updated_at": now(), "last_attempt": nil, "last_error": nil, "interval_seconds": 0, "selections": domain.Object{}}, nil
}
func (m *Manager) public(item, index domain.Object) (domain.Object, error) {
	b, e := m.raw(domain.Str(item["id"]), "config.yaml")
	if e != nil {
		return nil, e
	}
	d, e := parseDocument(b)
	if e != nil {
		return nil, e
	}
	o := d.object
	groups := []domain.Object{}
	rules := []string{}
	defaults := []string{}
	providers := []domain.Object{}
	if nodeOnly(o) {
		groups = append(groups, domain.Object{"name": "PROXY", "type": "select"})
		rules = append(rules, "MATCH,PROXY")
		defaults = []string{"proxy-groups", "rules"}
	} else {
		for _, g := range domain.Rows(o["proxy-groups"]) {
			groups = append(groups, domain.Object{"name": publicText(g["name"]), "type": publicText(g["type"])})
		}
		for _, r := range anyRows(o["rules"]) {
			rules = append(rules, publicText(r))
		}
	}
	for _, pair := range [][2]string{{"proxy-providers", "proxy"}, {"rule-providers", "rule"}} {
		for k, v := range domain.Obj(o[pair[0]]) {
			p, ok := v.(map[string]any)
			if ok {
				providers = append(providers, domain.Object{"name": publicText(k), "kind": pair[1], "type": publicText(p["type"])})
			}
		}
	}
	nodes := len(anyRows(o["proxies"]))
	if domain.Bool(item["wrapper_provider"]) {
		if b, e := m.raw(domain.Str(item["id"]), "subscription.yaml"); e == nil {
			if d, e := parseDocument(b); e == nil {
				nodes += len(anyRows(d.object["proxies"]))
			}
		}
	}
	var masked any
	if u := domain.Str(item["url"]); u != "" {
		masked = domain.URLMask(u)
	}
	managed := []string{}
	for _, k := range managedKeys {
		_, exists := o[k]
		if k == "external-controller" || k == "secret" || k == "mixed-port" || k == "allow-lan" || k == "bind-address" || k == "tun" || exists {
			managed = append(managed, k)
		}
	}
	selection := domain.Object{}
	for k, v := range domain.Obj(item["selections"]) {
		selection[publicText(k)] = publicText(v)
	}
	var lastError any
	if domain.Str(item["last_error"]) != "" {
		lastError = publicText(item["last_error"])
	}
	return domain.Object{"id": item["id"], "name": publicText(item["name"]), "source": item["source"], "active": index["active"] == item["id"], "created_at": item["created_at"], "updated_at": item["updated_at"], "last_attempt": item["last_attempt"], "last_error": lastError, "interval_seconds": domain.Num(item["interval_seconds"]), "url_masked": masked, "node_count": nodes, "group_count": len(groups), "rule_count": len(rules), "provider_count": len(domain.Obj(o["proxy-providers"])) + len(domain.Obj(o["rule-providers"])), "groups": groups, "rules": rules, "providers": providers, "managed_overrides": managed, "defaults_added": defaults, "subscription_info": cleanQuota(item["subscription_info"]), "selections": selection}, nil
}
func (m *Manager) Bootstrap(ctx context.Context) error {
	un, e := m.lock()
	if e != nil {
		return e
	}
	defer un()
	if e = m.recoverLocked(ctx); e != nil {
		return e
	}
	index, e := m.readIndex()
	if e != nil {
		return e
	}
	if domain.Str(index["active"]) != "" {
		return nil
	}
	if len(domain.Rows(index["profiles"])) > 0 {
		return errors.New("已有配置档案但未指定活动配置，请选择一个配置")
	}
	s, o, e := m.current()
	if e != nil {
		return e
	}
	item, e := m.metadata("当前配置", "local", "")
	if e != nil {
		return e
	}
	rel := "profiles/" + domain.Str(item["id"]) + "/"
	archives := map[string][]byte{rel + "config.yaml": s.Data}
	p := domain.Obj(domain.Obj(o["proxy-providers"])["subscription"])
	if p["type"] == "file" && p["path"] == m.o.ProviderFile {
		provider, e := snapshot(m.o.ProviderFile, true, os.Geteuid(), maxConfig)
		if e != nil {
			return e
		}
		if provider != nil {
			if _, e = parseDocument(provider.Data); e != nil {
				return e
			}
			archives[rel+"subscription.yaml"] = provider.Data
			item["wrapper_provider"] = true
			if !missing(m.o.SubscriptionFile) {
				uid := os.Geteuid()
				if m.o.SubscriptionFile == domain.SubscriptionPath() {
					if u, err := domain.SessionUser(); err == nil {
						uid = domain.Int(u.Uid)
					}
				}
				b, e := safeRead(m.o.SubscriptionFile, 16384, true, uid)
				if e != nil {
					return e
				}
				u, e := validateURL(strings.TrimSpace(string(b)))
				if e != nil {
					return e
				}
				item["url"] = u
				item["source"] = "url"
			}
		}
	}
	if r, e := m.runtime(ctx); e == nil {
		item["selections"] = r["selections"]
	}
	index["active"] = item["id"]
	index["profiles"] = []domain.Object{item}
	return m.transaction(ctx, changes{index: index, archives: archives})
}
func (m *Manager) List() ([]domain.Object, error) {
	if e := m.ensure(); e != nil {
		return nil, e
	}
	if !missing(filepath.Join(m.o.Root, "transaction.json")) {
		un, e := m.lock()
		if e != nil {
			return nil, e
		}
		defer un()
		if e = m.recoverLocked(context.Background()); e != nil {
			return nil, e
		}
	}
	index, e := m.readIndex()
	if e != nil {
		return nil, e
	}
	out := []domain.Object{}
	for _, p := range domain.Rows(index["profiles"]) {
		v, e := m.public(p, index)
		if e != nil {
			return nil, e
		}
		out = append(out, v)
	}
	return out, nil
}
func (m *Manager) Summary(id string) (domain.Object, error) {
	rows, e := m.List()
	if e != nil {
		return nil, e
	}
	if e = validID(id); e != nil {
		return nil, e
	}
	for _, p := range rows {
		if p["id"] == id {
			return p, nil
		}
	}
	return nil, errors.New("配置不存在")
}
func profileID(p domain.Object) string {
	if s := domain.Str(p["profile_id"]); s != "" {
		return s
	}
	return domain.Str(p["id"])
}
func (m *Manager) Perform(ctx context.Context, action string, p domain.Object) (domain.Object, error) {
	if p == nil {
		p = domain.Object{}
	}
	un, e := m.lock()
	if e != nil {
		return nil, e
	}
	defer un()
	if e = m.recoverLocked(ctx); e != nil {
		return nil, e
	}
	if e = ctx.Err(); e != nil {
		return nil, errors.New("操作已取消")
	}
	index, e := m.readIndex()
	if e != nil {
		return nil, e
	}
	id := profileID(p)
	var result domain.Object
	switch action {
	case "profile.add_local", "profile.add_url":
		name, e := validName(domain.Str(p["name"]))
		if e != nil {
			return nil, e
		}
		var b []byte
		var q domain.Object
		source, u := "local", ""
		if action == "profile.add_url" {
			source = "url"
			u, e = validateURL(domain.Str(p["url"]))
			if e == nil {
				b, q, e = m.download(ctx, u)
			}
		} else {
			b, e = safeRead(domain.Str(p["path"]), maxConfig, false, -1)
		}
		if e != nil {
			return nil, e
		}
		result, e = m.add(ctx, index, name, b, source, u, q)
	case "profile.switch":
		result, e = m.switchProfile(ctx, index, id)
	case "profile.rename":
		item, err := find(index, id)
		if err != nil {
			return nil, err
		}
		name, err := validName(domain.Str(p["name"]))
		if err != nil {
			return nil, err
		}
		item["name"] = name
		e = m.saveIndex(index)
		if e == nil {
			result, e = m.public(item, index)
		}
	case "profile.metadata":
		item, err := find(index, id)
		if err != nil {
			return nil, err
		}
		if u, ok := p["url"]; ok && u != nil {
			s, err := validateURL(domain.Str(u))
			if err != nil {
				return nil, err
			}
			item["url"] = s
			item["source"] = "url"
		}
		if iv, ok := p["interval_seconds"]; ok && iv != nil {
			n, err := validInterval(iv)
			if err != nil {
				return nil, err
			}
			item["interval_seconds"] = n
		}
		e = m.saveIndex(index)
		if e == nil {
			result, e = m.public(item, index)
		}
	case "profile.update":
		result, e = m.update(ctx, index, id)
	case "profile.update_all":
		results := []domain.Object{}
		failed := 0
		for _, item := range domain.Rows(index["profiles"]) {
			if domain.Str(item["url"]) == "" {
				continue
			}
			current, err := m.readIndex()
			if err != nil {
				return nil, err
			}
			v, err := m.update(ctx, current, domain.Str(item["id"]))
			if err != nil {
				failed++
				results = append(results, domain.Object{"id": item["id"], "error": publicText(err.Error())})
				if !missing(filepath.Join(m.o.Root, "transaction.json")) {
					return nil, err
				}
			} else {
				results = append(results, v)
			}
			if ctx.Err() != nil {
				return nil, errors.New("订阅批量更新已取消；已完成项已保存")
			}
		}
		result = domain.Object{"results": results, "updated": len(results) - failed, "failed": failed, "message": "远程配置更新已结束"}
		if failed > 0 {
			result["message"] = "部分远程配置更新失败，请查看各项状态"
		}
	case "profile.delete":
		result, e = m.delete(ctx, index, id, domain.Str(p["replacement"]))
	case "profile.editor_path":
		if _, e = find(index, id); e != nil {
			return nil, e
		}
		b, err := m.raw(id, "config.yaml")
		if err != nil {
			return nil, err
		}
		path, err := m.archive(id, "edit.yaml")
		if err != nil {
			return nil, err
		}
		e = m.privateWrite(path, b)
		if e == nil {
			result = domain.Object{"id": id, "path": path, "message": "私有编辑副本已创建"}
		}
	case "profile.edit":
		if text, ok := p["text"]; ok {
			s, ok := text.(string)
			if !ok {
				return nil, errors.New("编辑内容必须为文本")
			}
			apply := false
			if a, ok := p["apply"]; ok {
				var good bool
				apply, good = a.(bool)
				if !good {
					return nil, errors.New("应用选项无效")
				}
			}
			result, e = m.edit(ctx, index, id, []byte(s), apply)
		} else {
			return nil, errors.New("编辑内容缺失，请通过私有编辑副本提交文本")
		}
	case "profile.export":
		result, e = m.export(index, id, domain.Str(p["path"]))
	case "backup.create":
		include := false
		if v, ok := p["include_stats"]; ok {
			var good bool
			include, good = v.(bool)
			if !good {
				return nil, errors.New("统计备份选项无效")
			}
		}
		result, e = m.backup(ctx, index, domain.Str(p["path"]), include)
	case "backup.restore":
		result, e = m.restore(ctx, index, p)
	default:
		return nil, errors.New("配置操作无效")
	}
	if e != nil {
		return nil, e
	}
	if result == nil {
		return nil, errors.New("配置操作没有返回结果")
	}
	if _, ok := result["message"]; !ok {
		result["message"] = "配置操作已完成并核对"
	}
	return result, nil
}
func (m *Manager) add(ctx context.Context, index domain.Object, name string, b []byte, source, u string, q domain.Object) (domain.Object, error) {
	if len(domain.Rows(index["profiles"])) >= maxProfiles {
		return nil, errors.New("配置数量已达上限，请先删除不用的配置")
	}
	current, e := m.archiveCurrent()
	if e != nil {
		return nil, e
	}
	rendered, e := m.render(b, current)
	if e != nil {
		return nil, e
	}
	if e = m.validate(ctx, rendered, nil); e != nil {
		return nil, e
	}
	item, e := m.metadata(name, source, u)
	if e != nil {
		return nil, e
	}
	item["subscription_info"] = q
	index["profiles"] = append(domain.Rows(index["profiles"]), item)
	if e = m.transaction(ctx, changes{index: index, archives: map[string][]byte{"profiles/" + domain.Str(item["id"]) + "/config.yaml": b}}); e != nil {
		return nil, e
	}
	return m.public(item, index)
}
func (m *Manager) switchProfile(ctx context.Context, index domain.Object, id string) (domain.Object, error) {
	item, e := find(index, id)
	if e != nil {
		return nil, e
	}
	b, p, e := m.prepared(item, nil, nil, nil)
	if e != nil {
		return nil, e
	}
	r, e := m.runtime(ctx)
	if e != nil {
		return nil, e
	}
	if active := domain.Str(index["active"]); active != "" {
		old, e := find(index, active)
		if e != nil {
			return nil, e
		}
		old["selections"] = r["selections"]
	}
	index["active"] = id
	if e = m.transaction(ctx, changes{index: index, candidate: b, provider: p, selections: domain.Obj(item["selections"])}); e != nil {
		return nil, e
	}
	return m.public(item, index)
}
func (m *Manager) update(ctx context.Context, index domain.Object, id string) (domain.Object, error) {
	item, e := find(index, id)
	if e != nil {
		return nil, e
	}
	if domain.Str(item["url"]) == "" {
		return nil, errors.New("本地配置未设置订阅链接，请编辑或重新导入")
	}
	work := func() (domain.Object, error) {
		b, q, e := m.download(ctx, domain.Str(item["url"]))
		if e != nil {
			return nil, e
		}
		d, e := parseDocument(b)
		if e != nil {
			return nil, e
		}
		archives := map[string][]byte{}
		raw, provider := b, []byte(nil)
		if domain.Bool(item["wrapper_provider"]) && nodeOnly(d.object) {
			raw, e = m.raw(id, "config.yaml")
			if e != nil {
				return nil, e
			}
			provider = b
			archives["profiles/"+id+"/subscription.yaml"] = b
		} else {
			delete(item, "wrapper_provider")
			archives["profiles/"+id+"/config.yaml"] = b
		}
		var current domain.Object
		if index["active"] != id {
			current, e = m.archiveCurrent()
			if e != nil {
				return nil, e
			}
		}
		rendered, provider, e := m.prepared(item, raw, provider, current)
		if e != nil {
			return nil, e
		}
		item["updated_at"] = now()
		item["last_attempt"] = now()
		item["last_error"] = nil
		item["subscription_info"] = q
		c := changes{index: index, archives: archives}
		if index["active"] == id {
			r, e := m.runtime(ctx)
			if e != nil {
				return nil, e
			}
			item["selections"] = r["selections"]
			c.candidate = rendered
			c.provider = provider
			c.selections = domain.Obj(item["selections"])
		} else {
			if e = m.validate(ctx, rendered, provider); e != nil {
				return nil, e
			}
		}
		if e = m.transaction(ctx, c); e != nil {
			return nil, e
		}
		return m.public(item, index)
	}
	result, e := work()
	if e == nil {
		return result, nil
	}
	if !missing(filepath.Join(m.o.Root, "transaction.json")) {
		return nil, errors.New("订阅更新失败且恢复未完成；恢复记录已保留")
	}
	old, err := m.readIndex()
	if err != nil {
		return nil, err
	}
	oldItem, err := find(old, id)
	if err != nil {
		return nil, err
	}
	oldItem["last_attempt"] = now()
	oldItem["last_error"] = "订阅更新失败；原配置保持不变"
	if err = m.saveIndex(old); err != nil {
		return nil, err
	}
	return nil, e
}
func (m *Manager) edit(ctx context.Context, index domain.Object, id string, b []byte, apply bool) (domain.Object, error) {
	d, e := parseDocument(b)
	if e != nil {
		return nil, e
	}
	item, e := find(index, id)
	if e != nil {
		return nil, e
	}
	if index["active"] == id && !apply {
		return nil, errors.New("活动配置编辑必须确认应用；可先保留私有编辑副本")
	}
	if domain.Bool(item["wrapper_provider"]) {
		p := domain.Obj(domain.Obj(d.object["proxy-providers"])["subscription"])
		if p["type"] != "file" || p["path"] != m.o.ProviderFile {
			delete(item, "wrapper_provider")
		}
	}
	var current domain.Object
	if !apply {
		current, e = m.archiveCurrent()
		if e != nil {
			return nil, e
		}
	}
	rendered, p, e := m.prepared(item, b, nil, current)
	if e != nil {
		return nil, e
	}
	item["updated_at"] = now()
	item["last_error"] = nil
	c := changes{index: index, archives: map[string][]byte{"profiles/" + id + "/config.yaml": b}}
	if apply {
		r, e := m.runtime(ctx)
		if e != nil {
			return nil, e
		}
		if active := domain.Str(index["active"]); active != "" {
			old, e := find(index, active)
			if e != nil {
				return nil, e
			}
			old["selections"] = r["selections"]
		}
		index["active"] = id
		c.candidate = rendered
		c.provider = p
		c.selections = domain.Obj(item["selections"])
	} else {
		if e = m.validate(ctx, rendered, p); e != nil {
			return nil, e
		}
	}
	if e = m.transaction(ctx, c); e != nil {
		return nil, e
	}
	return m.public(item, index)
}
func (m *Manager) delete(ctx context.Context, index domain.Object, id, replacement string) (domain.Object, error) {
	if _, e := find(index, id); e != nil {
		return nil, e
	}
	for _, kind := range []string{"config.yaml", "subscription.yaml", "edit.yaml"} {
		p, _ := m.archive(id, kind)
		if e := checkTarget(p, true, os.Geteuid()); e != nil {
			return nil, e
		}
	}
	c := changes{index: index}
	if index["active"] == id {
		if replacement == "" || replacement == id {
			return nil, errors.New("删除活动配置前必须选择另一个替代配置")
		}
		other, e := find(index, replacement)
		if e != nil {
			return nil, e
		}
		c.candidate, c.provider, e = m.prepared(other, nil, nil, nil)
		if e != nil {
			return nil, e
		}
		c.selections = domain.Obj(other["selections"])
		index["active"] = replacement
	}
	rows := []domain.Object{}
	for _, p := range domain.Rows(index["profiles"]) {
		if p["id"] != id {
			rows = append(rows, p)
		}
	}
	index["profiles"] = rows
	if e := m.transaction(ctx, c); e != nil {
		return nil, e
	}
	message := "配置已删除"
	for _, kind := range []string{"config.yaml", "subscription.yaml", "edit.yaml"} {
		p, _ := m.archive(id, kind)
		if e := os.Remove(p); e != nil && !errors.Is(e, os.ErrNotExist) {
			message = "配置记录已删除；私有档案清理未完成"
		}
	}
	if e := os.Remove(filepath.Join(m.o.Root, "profiles", id)); e != nil {
		message = "配置记录已删除；私有档案清理未完成"
	}
	return domain.Object{"id": id, "replacement": replacement, "message": message}, nil
}
func (m *Manager) RecordSelection(ctx context.Context, group, name string) error {
	return m.RecordSelectionFor(ctx, group, name, "")
}
func (m *Manager) RecordSelectionFor(ctx context.Context, group, name, expectedID string) error {
	if group == "" || name == "" {
		return errors.New("策略组和节点名称不能为空")
	}
	if _, e := validateSelections(domain.Object{group: name}); e != nil {
		return e
	}
	if expectedID != "" {
		if e := validID(expectedID); e != nil {
			return e
		}
	}
	un, e := m.lock()
	if e != nil {
		return e
	}
	defer un()
	if e = m.recoverLocked(ctx); e != nil {
		return e
	}
	index, e := m.readIndex()
	if e != nil {
		return e
	}
	active := domain.Str(index["active"])
	if expectedID != "" && expectedID != active {
		return errors.New("活动配置已变化，未保存之前的节点选择记录")
	}
	if active == "" {
		return errors.New("尚未初始化活动配置档案")
	}
	p, e := m.request(ctx, "GET", "/proxies", nil)
	if e != nil {
		return e
	}
	if domain.Obj(domain.Obj(p["proxies"])[group])["now"] != name {
		return errors.New("核心策略组的当前选择已变化，未保存过期记录")
	}
	item, e := find(index, active)
	if e != nil {
		return e
	}
	selection := domain.Clone(domain.Obj(item["selections"]))
	selection[group] = name
	if _, e = validateSelections(selection); e != nil {
		return e
	}
	item["selections"] = selection
	return m.saveIndex(index)
}
