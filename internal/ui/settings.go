package ui

import (
	tea "github.com/charmbracelet/bubbletea"
	"mihomo-tui/internal/domain"
	"strconv"
)

var basicSettings = [][3]string{{"theme", "主题", "Theme"}, {"language", "语言", "Language"}, {"mixed_port", "入站端口", "Proxy listening port"}, {"test_timeout_ms", "延时测试超时时间", "Test timeout (ms)"}, {"stats_sample_seconds", "采样间隔", "Sample interval (s)"}, {"stats_minute_days", "保留期限", "Detailed retention (days)"}, {"stats_timezone", "统计时区", "Statistics timezone"}, {"core_autostart", "核心开机启动", "Start core at boot"}}
var advancedSettings = [][3]string{{"accent", "强调色", "Accent"}, {"glyph_mode", "界面字符", "Characters"}, {"color_mode", "颜色模式", "Color mode"}, {"refresh_seconds", "刷新间隔（秒）", "Refresh interval (s)"}, {"log_follow", "日志跟随", "Follow logs"}, {"show_trend", "短时趋势", "Show trend"}, {"test_url", "测试地址", "Test URL"}, {"test_concurrency", "测速并发数", "Test concurrency"}, {"auto_update_seconds", "默认更新间隔（秒）", "Default update interval (s)"}, {"retry_seconds", "失败重试（秒）", "Retry interval (s)"}, {"stats_daily_days", "日汇总保留（天）", "Daily retention (days)"}, {"control_url", "控制接口", "Controller URL"}, {"control_token", "认证密钥", "Authentication token"}}

func (m *Model) settingRows() []domain.Object {
	rows := []domain.Object{}
	for _, r := range basicSettings {
		rows = append(rows, domain.Object{"key": r[0], "name": m.tr(r[1], r[2])})
	}
	if m.advanced {
		for _, r := range advancedSettings {
			rows = append(rows, domain.Object{"key": r[0], "name": m.tr(r[1], r[2])})
		}
	}
	return rows
}
func (m *Model) editSetting(key string, custom bool) tea.Cmd {
	cfg := domain.Obj(m.data["settings"])
	if key == "mixed_port" {
		return m.form(m.tr("代理接入端口 · 请先关闭系统代理和 TUN", "Proxy port · disable system proxy and TUN first"), "settings.port", []field{m.field("port", "端口（1–65535）", "Port (1–65535)", domain.Str(cfg[key]), "int", true, false)}, nil)
	}
	enums := map[string][][3]string{"theme": {{"dark", "深色", "Dark"}, {"light", "浅色", "Light"}, {"auto", "跟随终端", "Terminal"}}, "language": {{"zh", "中文", "Chinese"}, {"en", "English", "English"}}, "color_mode": {{"auto", "自动真彩色", "Automatic true color"}, {"256", "256 色", "256 colors"}, {"8", "8 色", "8 colors"}, {"none", "无色", "No colors"}}, "glyph_mode": {{"unicode", "普通 Unicode", "Unicode"}, {"ascii", "ASCII", "ASCII"}}, "accent": {{"blue", "蓝色", "Blue"}, {"green", "绿色", "Green"}, {"amber", "琥珀色", "Amber"}, {"violet", "紫色", "Violet"}}}
	if choices, ok := enums[key]; ok && !custom {
		items := []menuItem{}
		for _, r := range choices {
			items = append(items, m.item(r[1], r[2], "settings.set", domain.Object{"key": key, "value": r[0]}))
		}
		m.menu(m.tr("选择设置", "Choose setting"), items)
		return nil
	}
	choices := map[string][]int{"stats_sample_seconds": {5, 10, 30}, "stats_minute_days": {30, 90, 365}, "stats_daily_days": {90, 365, 3650}, "test_timeout_ms": {3000, 5000, 10000}}
	if values, ok := choices[key]; ok && !custom {
		items := []menuItem{}
		for _, v := range values {
			items = append(items, m.item(strconv.Itoa(v), strconv.Itoa(v), "settings.set", domain.Object{"key": key, "value": v}))
		}
		items = append(items, m.item("自定义…", "Custom…", "settings.custom", domain.Object{"key": key}))
		m.menu(m.tr("选择数值", "Choose value"), items)
		return nil
	}
	if b, ok := cfg[key].(bool); ok {
		return m.startTask("settings.set", domain.Object{"key": key, "value": !b})
	}
	if key == "core_autostart" || key == "log_follow" || key == "show_trend" {
		return m.startTask("settings.set", domain.Object{"key": key, "value": true})
	}
	kind := "str"
	switch key {
	case "refresh_seconds", "stats_sample_seconds":
		kind = "float"
	case "test_timeout_ms", "test_concurrency", "stats_minute_days", "stats_daily_days", "auto_update_seconds", "retry_seconds":
		kind = "int"
	}
	value := domain.Str(cfg[key])
	if key == "control_token" {
		value = ""
	}
	return m.form(m.tr("编辑设置 · ", "Edit setting · ")+key, "settings.set", []field{m.field("value", "新值", "New value", value, kind, true, key == "control_token" || key == "test_url")}, domain.Object{"key": key})
}
func (m *Model) homeRows() []domain.Object {
	rows := []domain.Object{}
	for _, r := range [][3]string{{"core.toggle", "代理总开关", "Core switch"}, {"proxy.toggle", "系统代理", "System proxy"}, {"tun.toggle", "虚拟网卡 TUN", "Virtual interface TUN"}, {"mode.rule", "规则模式 (Rule)", "Rule mode"}, {"mode.global", "全局模式 (Global)", "Global mode"}, {"mode.direct", "直连模式 (Direct)", "Direct mode"}, {"nodes.test_all", "一键测速", "Test nodes"}, {"node.open", "选择节点", "Choose node"}, {"traffic.open", "流量详情", "Traffic details"}, {"node.current_test", "测试当前节点", "Test current node"}} {
		rows = append(rows, domain.Object{"action": r[0], "name": m.tr(r[1], r[2])})
	}
	rows = append(rows, domain.Object{"action": "lan.toggle", "name": m.tr("局域网代理", "LAN proxy")})
	return rows
}
func (m *Model) toolbar() []menuItem {
	if m.page == 1 {
		items := []menuItem{}
		for _, item := range [][3]string{{"nodes.test_focused", "测试延迟", "Test latency"}, {"nodes.test_all", "测试全部", "Test all"}, {"search", "搜索", "Search"}, {"nodes.sort", "排序", "Sort"}, {"nodes.more", "更多", "More"}} {
			items = append(items, m.item(item[1], item[2], item[0], nil))
		}
		return items
	}
	sets := [][][3]string{
		{{"node.open", "选择节点", "Choose node"}, {"node.current_test", "测试延迟", "Test latency"}, {"home.more", "更多", "More"}},
		{{"nodes.test_all", "T 测试全部", "T Test all"}, {"search", "/ 搜索", "/ Search"}, {"nodes.sort", "S 排序", "S Sort"}, {"nodes.group", "G 策略组", "G Group"}, {"nodes.more", "M 更多", "M More"}},
		{{"profiles.add", "添加订阅", "Add subscription"}, {"profiles.import", "导入配置", "Import config"}, {"profiles.update", "更新选中", "Update selected"}, {"profiles.update_all", "更新全部", "Update all"}, {"profiles.more", "更多", "More"}},
		{{"traffic.period", "统计范围", "Range"}, {"traffic.date", "选择日期", "Date"}, {"traffic.rank", "排行类型", "Ranking"}, {"search", "搜索", "Search"}, {"traffic.export", "导出 CSV", "Export CSV"}, {"traffic.more", "更多", "More"}},
		{{"logs.level", "筛选等级", "Filter level"}, {"search", "搜索", "Search"}, {"logs.pause", "暂停跟随", "Pause follow"}, {"logs.export", "导出日志", "Export logs"}, {"logs.more", "诊断工具", "Diagnostics"}},
		{{"backup.create", "立即备份", "Backup"}, {"backup.restore", "从文件恢复", "Restore file"}, {"settings.advanced", "高级设置", "Advanced"}, {"settings.more", "更多", "More"}},
	}
	items := []menuItem{}
	for _, r := range sets[m.page] {
		if r[0] == "logs.pause" {
			if m.follow {
				r[1], r[2] = "暂停跟随", "Pause follow"
			} else {
				r[1], r[2] = "继续跟随", "Resume follow"
			}
		}
		if r[0] == "settings.advanced" && m.advanced {
			r[1], r[2] = "收起高级", "Basic"
		}
		if r[0] == "core.toggle" {
			if domain.Bool(domain.Obj(m.data["core"])["active"]) {
				r[1], r[2] = "Space 停止代理", "Space Stop"
			} else {
				r[1], r[2] = "Space 启动代理", "Space Start"
			}
		}
		items = append(items, m.item(r[1], r[2], r[0], nil))
	}
	return items
}
func (m *Model) help() string {
	if m.page == 1 {
		return m.tr("基础操作：↑↓移动，←→切换策略组、节点、操作栏；Enter确认；Esc返回上一级。\n策略组光标仅预览，Enter确认后才切换查看组；节点Enter只在手动组中改选。\n青绿细线：当前查看组。组名底色：父级光标。整行底色：节点光标。绿色标签：本组已选；自动组显示当前出口。\n操作栏：测试延迟、测试全部、搜索、排序、更多。Tab/Shift+Tab也可切区。\n补充快捷键：1–6切页，T全部测试，t当前节点，S排序，G策略组，/搜索，F5刷新，q安全退出。\n输入、弹窗和TUN待确认优先处理；退出等待任务结束，保留代理与采集器。", "Basics: ↑↓ move; ←→ switch groups, nodes and actions; Enter confirms; Esc goes back.\nGroup focus previews only; Enter changes the viewed group. Node Enter selects only in manual groups.\nAccent rail: viewed group. Name fill: group cursor. Row fill: node cursor. Green label: group choice or automatic outlet.\nActions: test latency, test all, search, sort and more. Tab/Shift+Tab also switches areas.\nOptional: 1–6 pages, T test all, t focused test, S sort, G group, / search, F5 refresh, q safe quit.\nInput, dialogs and pending TUN take priority. Exit waits for tasks, keeping proxy and collector running.")
	}
	return m.tr("1–6 切页 · Tab/Shift+Tab 切内容/按钮/导航 · ↑↓ 选择\nEnter 执行 · Esc 返回/取消 · F5 刷新 · q 安全退出\n节点：T 全部测试 · t 当前行 · S 排序 · G 策略组 · / 搜索\n订阅：A 添加 · U 更新选中 · R 更新全部 · D 删除 · M 更多\n流量：P 周期 · V 排行 · D 日期 · [ ] 前后周期 · E 导出 · C 清空\n日志：L 等级 · / 搜索 · P 暂停跟随 · E 导出 · M 诊断\n设置：Enter 修改 · B 备份 · I 恢复 · M 高级设置\n输入：Tab 切字段 · Ctrl+U 清空 · Enter 提交 · Esc 取消\nTUN 待确认：Enter 保留 · Esc 恢复 · 90秒超时自动恢复\n退出等待变更完成，保留核心和已确认的 TUN。", "1–6 pages · Tab/Shift+Tab regions · ↑↓ select\nEnter activate · Esc back/cancel · F5 refresh · q safe exit\nNodes: T test all · t focused · S sort · G group · / search\nProfiles: A add · U update · R update all · D delete · M more\nTraffic: P range · V rank · D date · [ ] step · E export · C clear\nLogs: L level · / search · P pause/follow · E export · M diagnostics\nSettings: Enter edit · B backup · I restore · M advanced\nInput: Tab next field · Ctrl+U clear · Enter submit · Esc cancel\nUnconfirmed TUN: Enter keep · Esc restore · 90-second automatic rollback\nExit waits for transactions, keeping the core and confirmed TUN running.")
}
