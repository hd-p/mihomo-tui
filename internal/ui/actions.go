package ui

import (
	"encoding/json"
	"github.com/charmbracelet/bubbles/textinput"
	tea "github.com/charmbracelet/bubbletea"
	"math"
	"mihomo-tui/internal/domain"
	"strconv"
	"strings"
	"time"
)

func (m *Model) item(zh, en, a string, p domain.Object) menuItem { return menuItem{m.tr(zh, en), a, p} }
func (m *Model) menu(title string, items []menuItem) {
	parent := m.dialog
	if parent != nil && parent.kind == "menu" && parent.title == title {
		parent = parent.parent
	}
	m.dialog = &dialog{kind: "menu", title: title, items: items, parent: parent}
	m.viewport.GotoTop()
}
func (m *Model) confirm(title, a string, p domain.Object) {
	m.dialog = &dialog{kind: "confirm", title: title, action: a, payload: domain.Clone(p), parent: m.dialog}
	m.viewport.GotoTop()
}
func (m *Model) preview(title string, v any) {
	text := ""
	if s, ok := v.(string); ok {
		text = s
	} else {
		b, _ := json.MarshalIndent(v, "", "  ")
		text = string(b)
	}
	lines := strings.Split(text, "\n")
	for i, s := range lines {
		lines[i] = domain.Redact(s)
	}
	m.dialog = &dialog{kind: "preview", title: title, text: strings.Join(lines, "\n"), parent: m.dialog}
	m.viewport.GotoTop()
}
func (m *Model) field(key, zh, en, value, kind string, required, secret bool) field {
	i := textinput.New()
	i.Prompt = ""
	i.CharLimit = 8192
	i.Width = max(12, min(65, m.bodyWidth()-12))
	i.SetValue(value)
	if secret {
		i.EchoMode = textinput.EchoPassword
		i.EchoCharacter = '*'
	}
	return field{key: key, label: m.tr(zh, en), kind: kind, required: required, secret: secret, input: i}
}
func (m *Model) form(title, a string, fields []field, p domain.Object) tea.Cmd {
	m.dialog = &dialog{kind: "form", title: title, action: a, fields: fields, payload: domain.Clone(p), parent: m.dialog}
	m.viewport.GotoTop()
	if len(fields) > 0 {
		return m.dialog.fields[0].input.Focus()
	}
	return nil
}
func (m *Model) sizeInputs() {
	if m.dialog != nil {
		for i := range m.dialog.fields {
			m.dialog.fields[i].input.Width = max(8, min(65, m.bodyWidth()-12))
		}
	}
}
func (m *Model) inputKey(k tea.KeyMsg) tea.Cmd {
	d := m.dialog
	s := k.String()
	if d.kind == "confirm" {
		switch s {
		case "left", "up":
			d.index = 0
		case "right", "down":
			d.index = 1
		case "tab", "shift+tab":
			d.index = 1 - d.index
		case "enter", "y", "Y":
			if s == "enter" && d.index == 0 {
				m.dialog = d.parent
				return nil
			}
			m.dialog = nil
			if d.action == "ui.exit" {
				return m.requestExit()
			}
			return m.startTask(d.action, d.payload)
		case "esc", "n", "N":
			m.dialog = d.parent
		}
		return nil
	}
	if d.kind == "preview" {
		if s == "q" || s == "esc" || s == "enter" {
			m.dialog = d.parent
			return nil
		}
		var c tea.Cmd
		m.viewport, c = m.viewport.Update(k)
		return c
	}
	if d.kind == "menu" {
		switch s {
		case "esc":
			m.dialog = d.parent
		case "up", "k":
			if len(d.items) > 0 {
				d.index = (d.index - 1 + len(d.items)) % len(d.items)
			}
		case "down", "j":
			if len(d.items) > 0 {
				d.index = (d.index + 1) % len(d.items)
			}
		case "home":
			d.index = 0
		case "end":
			d.index = max(0, len(d.items)-1)
		case "enter":
			if len(d.items) > 0 {
				i := d.items[d.index]
				m.dialog = nil
				command := m.dispatch(i.action, i.payload)
				if m.dialog != nil && m.dialog.parent == nil {
					if m.dialog.kind == "menu" && m.dialog.title == d.title {
						m.dialog.parent = d.parent
					} else {
						m.dialog.parent = d
					}
				}
				return command
			}
		}
		return nil
	}
	if s == "esc" {
		m.dialog = d.parent
		return nil
	}
	if s == "enter" {
		return m.submitForm()
	}
	if s == "tab" || s == "shift+tab" || s == "up" || s == "down" {
		if len(d.fields) == 0 {
			return nil
		}
		delta := 1
		if s == "shift+tab" || s == "up" {
			delta = -1
		}
		d.fields[d.index].input.Blur()
		d.index = (d.index + delta + len(d.fields)) % len(d.fields)
		return d.fields[d.index].input.Focus()
	}
	if len(d.fields) == 0 {
		return nil
	}
	if s == "ctrl+u" {
		d.fields[d.index].input.SetValue("")
		return nil
	}
	var c tea.Cmd
	d.fields[d.index].input, c = d.fields[d.index].input.Update(k)
	return c
}
func (m *Model) submitForm() tea.Cmd {
	d := m.dialog
	p := domain.Clone(d.payload)
	for _, f := range d.fields {
		s := strings.TrimSpace(f.input.Value())
		if f.required && s == "" {
			m.setMessage(m.tr("请填写必填项。", "Fill in the required fields."), true)
			return nil
		}
		var v any = s
		var e error
		switch f.kind {
		case "int":
			var n int
			n, e = strconv.Atoi(s)
			v = n
		case "float":
			var n float64
			n, e = strconv.ParseFloat(s, 64)
			if math.IsNaN(n) || math.IsInf(n, 0) {
				e = strconv.ErrSyntax
			}
			v = n
		case "bool":
			var b bool
			b, e = strconv.ParseBool(s)
			v = b
		}
		if e != nil {
			m.setMessage(m.tr("输入格式有误，请检查数值。", "Check the number format."), true)
			return nil
		}
		p[f.key] = v
	}
	if d.action == "search.set" {
		m.searches[m.page] = domain.Str(p["search"])
		m.cursors[m.page] = 0
		m.dialog = nil
		m.refreshNeeded = true
		return m.startRefresh()
	}
	if d.action == "context.date" {
		s := domain.Str(p["date"])
		if s != "" {
			if _, e := time.Parse("2006-01-02", s); e != nil {
				m.setMessage(m.tr("日期请使用 YYYY-MM-DD。", "Use YYYY-MM-DD for the date."), true)
				return nil
			}
		}
		m.date = s
		m.cursors[3] = 0
		m.dialog = nil
		return m.startRefresh()
	}
	if d.action == "restore.path" {
		m.restoreOptions = domain.Object{"path": p["path"], "include_profiles": true, "include_settings": true, "include_stats": false}
		m.restoreMenu()
		return nil
	}
	m.dialog = nil
	return m.startTask(d.action, p)
}
func (m *Model) dispatch(a string, p domain.Object) tea.Cmd {
	if p == nil {
		p = domain.Object{}
	}
	switch a {
	case "refresh":
		return m.startRefresh()
	case "core.toggle":
		active, ok := domain.Obj(m.data["core"])["active"].(bool)
		if !ok {
			m.setMessage(m.tr("核心状态未知，请先刷新。", "Core state is unknown; refresh first."), true)
			return nil
		}
		if active {
			m.confirm(m.tr("停止代理核心？将先恢复已接管的系统代理与 TUN。", "Stop core? Managed system proxy and TUN will be restored first."), "core.stop", nil)
			return nil
		}
		return m.startTask("core.start", nil)
	case "core.restart":
		m.confirm(m.tr("重启核心？连接会短暂中断。", "Restart core? Connections will pause briefly."), a, p)
	case "proxy.toggle", "lan.toggle":
		key := "system_proxy"
		if a == "lan.toggle" {
			key = "lan"
		}
		return m.startTask(strings.Split(a, ".")[0]+".set", domain.Object{"enabled": !domain.Bool(domain.Obj(m.data[key])["enabled"])})
	case "tun.toggle":
		if domain.Bool(domain.Obj(m.data["tun"])["enabled"]) {
			return m.startTask("tun.set", domain.Object{"enabled": false})
		}
		m.confirm(m.tr("开启虚拟网卡？将接管系统流量，90秒内 Enter 保留，Esc 或超时恢复。", "Enable TUN? It takes over system traffic. Enter keeps it within 90 seconds; Esc or timeout restores."), "tun.set", domain.Object{"enabled": true})
	case "mode.rule", "mode.global", "mode.direct":
		return m.startTask("mode.set", domain.Object{"mode": strings.Split(a, ".")[1]})
	case "node.open":
		m.navigate(1)
		return m.startRefresh()
	case "traffic.open":
		m.navigate(3)
		return m.startRefresh()
	case "logs.open":
		m.navigate(4)
		return m.startRefresh()
	case "node.current_test":
		g := m.currentGroup()
		name := domain.Str(g["now"])
		if name == "" {
			name = domain.Str(m.data["selected"])
		}
		if name == "" {
			m.setMessage(m.tr("请先选择一个节点。", "Choose a node first."), true)
			return nil
		}
		return m.startTask("node.test", domain.Object{"name": name, "group": g["name"], "scope": "current"})
	case "home.more":
		m.menu(m.tr("更多网络选项", "More network actions"), []menuItem{m.item("局域网代理开关", "LAN proxy switch", "lan.toggle", nil), m.item("测试全部节点", "Test all nodes", "nodes.test_all", nil), m.item("流量详情", "Traffic details", "traffic.open", nil), m.item("重启核心", "Restart core", "core.restart", nil), m.item("检测网络出口", "Detect public exit", "exit.detect", nil), m.item("查看日志", "View logs", "logs.open", nil)})
	case "search":
		return m.form(m.tr("搜索", "Search"), "search.set", []field{m.field("search", "名称或协议", "Name or protocol", m.searches[m.page], "str", false, false)}, nil)
	case "nodes.test_all", "nodes.test_group":
		scope := "group"
		if a == "nodes.test_all" {
			scope = "all"
		}
		return m.startTask("nodes.test", domain.Object{"group": m.currentGroup()["name"], "scope": scope})
	case "nodes.test_focused":
		r := m.focused()
		if r == nil {
			m.setMessage(m.tr("没有选中节点。", "No node is focused."), true)
			return nil
		}
		return m.startTask("node.test", domain.Object{"name": r["name"], "group": m.currentGroup()["name"], "scope": "current"})
	case "nodes.sort":
		m.menu(m.tr("节点排序", "Sort nodes"), []menuItem{m.item("订阅顺序", "Subscription order", "nodes.sort_set", domain.Object{"sort": "subscription"}), m.item("延迟从低到高", "Latency", "nodes.sort_set", domain.Object{"sort": "delay"}), m.item("名称", "Name", "nodes.sort_set", domain.Object{"sort": "name"})})
	case "nodes.sort_set":
		name := ""
		if r := m.focused(); r != nil {
			name = domain.Str(r["name"])
		}
		m.sort = domain.Str(p["sort"])
		m.cursors[1] = 0
		for i, r := range m.nodes() {
			if domain.Str(r["name"]) == name {
				m.cursors[1] = i
			}
		}
	case "nodes.group":
		items := []menuItem{}
		for _, g := range domain.Rows(m.data["groups"]) {
			items = append(items, m.item(domain.Redact(g["name"]), domain.Redact(g["name"]), "nodes.group_set", domain.Object{"group": g["name"]}))
		}
		m.menu(m.tr("选择策略组", "Choose group"), items)
	case "nodes.group_set":
		m.group = domain.Str(p["group"])
		for i, group := range domain.Rows(m.data["groups"]) {
			if domain.Str(group["name"]) == m.group {
				m.groupCursor = i
				break
			}
		}
		m.focus = 0
		m.cursors[1] = 0
		return m.startRefresh()
	case "nodes.more":
		m.menu(m.tr("节点操作", "Node actions"), []menuItem{m.item("测试选中节点", "Test selected", "nodes.test_focused", nil), m.item("测试本策略组", "Test this group", "nodes.test_group", nil), m.item("节点详情", "Node details", "nodes.details", nil)})
	case "nodes.details":
		m.preview(m.tr("节点详情", "Node details"), m.focused())
	case "profiles.more":
		items := []menuItem{}
		for _, r := range [][3]string{{"profiles.import", "导入本地配置", "Import local YAML"}, {"profiles.rename", "重命名", "Rename"}, {"profiles.metadata", "修改链接与更新间隔", "Link and update interval"}, {"profiles.details", "配置摘要", "Profile summary"}, {"profiles.edit", "编辑配置", "Edit profile"}, {"profiles.export", "导出配置", "Export profile"}, {"profiles.delete", "删除订阅", "Delete profile"}} {
			items = append(items, m.item(r[1], r[2], r[0], nil))
		}
		m.menu(m.tr("订阅操作", "Subscription actions"), items)
	case "profiles.add", "profiles.import", "profiles.update", "profiles.update_all", "profiles.delete", "profiles.rename", "profiles.metadata", "profiles.details", "profiles.edit", "profiles.export":
		return m.profileCommand(a)
	case "traffic.period":
		m.menu(m.tr("统计范围", "Statistics range"), []menuItem{m.item("日", "Day", "traffic.period_set", domain.Object{"period": "day"}), m.item("周", "Week", "traffic.period_set", domain.Object{"period": "week"}), m.item("月", "Month", "traffic.period_set", domain.Object{"period": "month"})})
	case "traffic.period_set":
		m.period = domain.Str(p["period"])
		m.cursors[3] = 0
		return m.startRefresh()
	case "traffic.rank":
		m.menu(m.tr("流量排行", "Traffic rankings"), []menuItem{m.item("应用", "Applications", "traffic.rank_set", domain.Object{"rank": "app"}), m.item("域名", "Domains", "traffic.rank_set", domain.Object{"rank": "domain"}), m.item("节点", "Nodes", "traffic.rank_set", domain.Object{"rank": "node"})})
	case "traffic.rank_set":
		m.rank = domain.Str(p["rank"])
		m.cursors[3] = 0
		return m.startRefresh()
	case "traffic.sort":
		m.menu(m.tr("排行排序", "Rank sort"), []menuItem{m.item("总流量", "Total", "traffic.sort_set", domain.Object{"sort": "total"}), m.item("上传", "Upload", "traffic.sort_set", domain.Object{"sort": "upload"}), m.item("下载", "Download", "traffic.sort_set", domain.Object{"sort": "download"}), m.item("名称", "Name", "traffic.sort_set", domain.Object{"sort": "name"})})
	case "traffic.more":
		m.menu(m.tr("更多统计操作", "More statistics actions"), []menuItem{m.item("排行排序", "Rank sort", "traffic.sort", nil), m.item("时间分布", "Timeline", "traffic.timeline", nil), m.item("采集中断", "Collection gaps", "traffic.gaps", nil), m.item("清空流量历史", "Clear traffic history", "stats.clear", nil)})
	case "traffic.sort_set":
		m.rankSort = domain.Str(p["sort"])
		m.cursors[3] = 0
	case "traffic.timeline", "traffic.gaps":
		key := "timeline"
		if a == "traffic.gaps" {
			key = "gaps"
		}
		m.preview(m.tr("统计详情", "Statistics details"), domain.Obj(m.data["stats"])[key])
	case "traffic.date":
		return m.form(m.tr("选择统计日期", "Statistics date"), "context.date", []field{m.field("date", "YYYY-MM-DD（留空为今天）", "YYYY-MM-DD (blank = today)", m.date, "str", false, false)}, nil)
	case "traffic.export":
		return m.form(m.tr("导出流量 CSV", "Export traffic CSV"), "stats.export", []field{m.field("path", "保存路径（留空自动）", "Output path (blank = automatic)", "", "str", false, false)}, domain.Object{"period": m.period, "date": m.date, "rank": m.rank})
	case "stats.clear":
		m.confirm(m.tr("清空全部流量历史？此操作无法撤销。", "Clear all traffic history? This cannot be undone."), a, p)
	case "logs.pause":
		if m.follow {
			m.pauseLogs()
		} else {
			m.resumeLogs()
		}
	case "logs.level":
		items := []menuItem{}
		for _, r := range [][3]string{{"all", "全部", "All"}, {"error", "错误", "Errors"}, {"warning", "警告", "Warnings"}, {"info", "信息", "Info"}, {"debug", "调试", "Debug"}} {
			items = append(items, m.item(r[1], r[2], "logs.level_set", domain.Object{"level": r[0]}))
		}
		m.menu(m.tr("日志级别", "Log level"), items)
	case "logs.level_set":
		m.logLevel = domain.Str(p["level"])
		m.cursors[4] = 0
		return m.startRefresh()
	case "logs.export", "diagnostic.export":
		kind := "logs"
		if a == "diagnostic.export" {
			kind = "bundle"
		}
		return m.form(m.tr("导出脱敏日志 / 诊断", "Export redacted logs / diagnostics"), "diagnostic.export", []field{m.field("path", "保存路径（留空自动）", "Output path (blank = automatic)", "", "str", false, false)}, domain.Object{"kind": kind, "log_level": m.logLevel, "log_search": m.searches[4]})
	case "logs.more":
		items := []menuItem{}
		for _, r := range [][3]string{{"logs", "返回日志", "Logs"}, {"status", "状态详情", "Status"}, {"resources", "更新资源", "Resources"}, {"about", "版本与关于", "About"}} {
			items = append(items, m.item(r[1], r[2], "logs.view", domain.Object{"view": r[0]}))
		}
		items = append(items, m.item("导出诊断包", "Export bundle", "diagnostic.export", nil))
		m.menu(m.tr("诊断工具", "Diagnostic tools"), items)
	case "logs.view":
		m.diagnosticView = domain.Str(p["view"])
		m.cursors[4] = 0
		return m.startRefresh()
	case "backup.create":
		m.menu(m.tr("选择备份内容 · 保存到本机私有目录", "Backup contents · saved privately"), []menuItem{m.item("订阅、配置与设置", "Profiles, config and settings", "backup.create_now", domain.Object{"include_stats": false}), m.item("同时包含流量历史", "Include traffic history", "backup.create_now", domain.Object{"include_stats": true})})
	case "backup.create_now":
		return m.startTask("backup.create", p)
	case "backup.restore":
		return m.form(m.tr("恢复备份", "Restore backup"), "restore.path", []field{m.field("path", "本机备份文件路径", "Local backup file path", "", "str", true, false)}, nil)
	case "restore.toggle":
		key := domain.Str(p["key"])
		m.restoreOptions[key] = !domain.Bool(m.restoreOptions[key])
		m.restoreMenu()
	case "restore.confirm":
		if !domain.Bool(m.restoreOptions["include_profiles"]) && !domain.Bool(m.restoreOptions["include_settings"]) && !domain.Bool(m.restoreOptions["include_stats"]) {
			m.restoreMenu()
			m.setMessage(m.tr("请至少选择一项内容。", "Select at least one item."), true)
		} else {
			m.confirm(m.tr("校验备份并覆盖选中的内容？", "Validate backup and replace selected contents?"), "backup.restore", m.restoreOptions)
		}
	case "settings.reset":
		m.confirm(m.tr("恢复基础设置默认值？订阅和历史保留。", "Reset basic settings? Profiles and history remain."), a, p)
	case "settings.more":
		m.menu(m.tr("更多设置操作", "More settings actions"), []menuItem{m.item("恢复基础默认设置", "Reset basic settings", "settings.reset", nil), m.item("清空流量历史", "Clear traffic history", "stats.clear", nil)})
	case "settings.advanced":
		m.advanced = !m.advanced
		m.cursors[5] = min(m.cursors[5], max(0, len(m.settingRows())-1))
	case "settings.custom":
		return m.editSetting(domain.Str(p["key"]), true)
	default:
		return m.startTask(a, p)
	}
	return nil
}
func (m *Model) restoreMenu() {
	items := []menuItem{}
	for _, r := range [][3]string{{"include_profiles", "订阅与配置", "Profiles"}, {"include_settings", "界面与设置", "Settings"}, {"include_stats", "流量历史", "Traffic history"}} {
		mark := "[ ] "
		if domain.Bool(m.restoreOptions[r[0]]) {
			mark = "[x] "
		}
		items = append(items, m.item(mark+r[1], mark+r[2], "restore.toggle", domain.Object{"key": r[0]}))
	}
	items = append(items, m.item("开始恢复（下一步确认）", "Restore (confirm next)", "restore.confirm", nil))
	m.menu(m.tr("选择要恢复的内容", "Choose restore contents"), items)
}
func (m *Model) profileCommand(a string) tea.Cmd {
	if a == "profiles.add" || a == "profiles.import" {
		key, zh, en, action := "url", "订阅链接", "Subscription URL", "profile.add_url"
		if a == "profiles.import" {
			key, zh, en, action = "path", "本地 YAML 路径", "Local YAML path", "profile.add_local"
		}
		return m.form(m.tr("导入订阅 / 配置", "Import subscription / profile"), action, []field{m.field("name", "显示名称（可选）", "Display name (optional)", "", "str", false, false), m.field(key, zh, en, "", "str", true, key == "url")}, nil)
	}
	if a == "profiles.update_all" {
		return m.startTask("profile.update", domain.Object{"scope": "all"})
	}
	r := m.focused()
	if r == nil {
		m.setMessage(m.tr("没有选中的配置。", "No profile is focused."), true)
		return nil
	}
	p := domain.Object{"id": r["id"]}
	switch a {
	case "profiles.update":
		return m.startTask("profile.update", p)
	case "profiles.details":
		return m.startTask("profile.summary", p)
	case "profiles.rename":
		return m.form(m.tr("重命名", "Rename"), "profile.rename", []field{m.field("name", "显示名称", "Display name", domain.Str(r["name"]), "str", true, false)}, p)
	case "profiles.metadata":
		return m.form(m.tr("订阅链接与更新", "Subscription and update"), "profile.metadata", []field{m.field("url", "新链接（留空保留）", "New URL (blank = keep)", "", "str", false, true), m.field("interval_seconds", "更新间隔秒（0跟随默认）", "Update seconds (0 = default)", domain.Str(r["interval_seconds"]), "int", true, false)}, p)
	case "profiles.edit":
		m.editorID = domain.Str(r["id"])
		return m.startTask("profile.editor_path", p)
	case "profiles.export":
		return m.form(m.tr("导出完整配置（含凭据，私有文件）", "Export full profile (private file, includes credentials)"), "profile.export", []field{m.field("path", "保存路径", "Output path", "", "str", true, false)}, p)
	case "profiles.delete":
		title := m.tr("删除选中的订阅？", "Delete the focused profile?")
		if domain.Bool(r["active"]) {
			alternatives := []domain.Object{}
			for _, x := range domain.Rows(m.data["profiles"]) {
				if domain.Str(x["id"]) != domain.Str(r["id"]) {
					alternatives = append(alternatives, x)
				}
			}
			if len(alternatives) == 0 {
				m.setMessage(m.tr("当前配置需要替代配置后才能删除。", "Add an alternative before deleting the active profile."), true)
				return nil
			}
			p["replacement"] = alternatives[0]["id"]
			title = m.tr("先切换到 ", "Switch to ") + domain.Redact(alternatives[0]["name"]) + m.tr(" 后删除当前订阅？", " then delete the current profile?")
		}
		m.confirm(title, "profile.delete", p)
	}
	return nil
}
