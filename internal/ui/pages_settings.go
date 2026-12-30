package ui

import (
	"strings"

	"github.com/charmbracelet/x/ansi"
	"mihomo-tui/internal/domain"
)

func (m *Model) settingsWorkspaceValue(key string) string {
	if key == "control_token" {
		return m.tr("[已隐藏]", "[hidden]")
	}
	return detailSettingValue(m, domain.Obj(m.data["settings"]), key)
}

func (m *Model) settingsWorkspaceLine(index, width int) string {
	rows := m.settingRows()
	if index < 0 || index >= len(rows) {
		return ""
	}
	row := rows[index]
	name, value := detailSettingLabel(m, row), m.settingsWorkspaceValue(domain.Str(row["key"]))
	inner := max(8, width-2)
	valueWidth := min(max(8, inner/3), ansi.StringWidth(value))
	nameWidth := max(1, inner-valueWidth-2)
	return m.workspaceRow(pad(m.nodeEllipsis(name, nameWidth), nameWidth)+"  "+detailRight(m.nodeEllipsis(value, valueWidth), valueWidth), index, width)
}

func (m *Model) settingsWorkspaceSection(title string, indices []int, width, height int) string {
	inner := max(8, width-4)
	lines := []string{"", m.dim("  " + pad(m.tr("设置项", "Setting"), max(1, inner-12)) + detailRight(m.tr("当前值", "Value"), 10)), ""}
	cursor := 0
	active := false
	for i, index := range indices {
		if index == m.cursors[5] {
			cursor, active = i, m.workspaceFocused()
		}
	}
	rowHeight := 1
	if height-2-len(lines) >= len(indices)*2-1 {
		rowHeight = 2
	}
	capacity := max(1, (height-2-len(lines)+rowHeight-1)/rowHeight)
	start, end := visibleNodeRange(len(indices), cursor, capacity)
	for i := start; i < end; i++ {
		lines = append(lines, m.settingsWorkspaceLine(indices[i], inner))
		if rowHeight == 2 && i+1 < end {
			lines = append(lines, "")
		}
	}
	return m.workspacePanel(title, lines, width, height, active, false)
}

func (m *Model) settingsWorkspaceDescription(key string) string {
	values := map[string][2]string{
		"theme":                {"调整界面背景与明暗。", "Choose the background and light or dark appearance."},
		"language":             {"选择界面文字使用的语言。", "Choose the language used by the interface."},
		"mixed_port":           {"应用连接本机代理所使用的端口。", "The port applications use to connect to the local proxy."},
		"test_timeout_ms":      {"等待节点延迟探测响应的时间。", "How long a node latency probe waits for a response."},
		"core_autostart":       {"系统启动时自动启动代理核心。", "Start the proxy core when the system boots."},
		"stats_sample_seconds": {"后台记录新流量样本的时间间隔。", "The interval between new traffic samples."},
		"stats_minute_days":    {"保留分钟级流量明细的天数。", "How many days of detailed traffic history to retain."},
		"stats_timezone":       {"新流量样本归入日期时使用的时区。", "The timezone used to date newly collected traffic samples."},
		"accent":               {"调整主要状态和操作的强调颜色。", "Choose the accent color for states and actions."},
		"glyph_mode":           {"选择终端使用的图形字符。", "Choose the characters used to draw the interface."},
		"color_mode":           {"匹配终端支持的颜色数量。", "Match the color capability of the terminal."},
		"refresh_seconds":      {"界面重新读取状态的时间间隔。", "How often the interface refreshes its status."},
		"log_follow":           {"持续查看最新写入的日志。", "Follow newly received logs."},
		"show_trend":           {"显示实际流量样本的短时变化。", "Show short traffic trends from reported samples."},
		"test_url":             {"节点延迟测试所访问的地址。", "The address used by node latency probes."},
		"test_concurrency":     {"同时执行节点延迟测试的数量。", "How many node latency probes run at once."},
		"auto_update_seconds":  {"订阅采用默认更新策略时的间隔。", "The default interval for subscription updates."},
		"retry_seconds":        {"自动更新失败后再次尝试的间隔。", "The retry interval after an automatic update fails."},
		"stats_daily_days":     {"保留每日流量汇总的天数。", "How many days of daily traffic totals to retain."},
		"control_url":          {"此界面连接的代理控制地址。", "The proxy controller address used by this interface."},
		"control_token":        {"访问控制接口时使用的独立认证信息。", "The independent authentication used to access the controller."},
	}
	if value, ok := values[key]; ok {
		return m.tr(value[0], value[1])
	}
	return m.tr("用于调整代理管理界面的运行方式。", "Controls how the proxy management interface runs.")
}

func (m *Model) settingsWorkspaceDetail(width, height int) string {
	inner := max(8, width-4)
	lines := []string{""}
	row := m.focused()
	if row != nil {
		key := domain.Str(row["key"])
		lines = append(lines, m.style(m.colors().text, "").Bold(true).Render(detailSettingLabel(m, row)), "")
		for _, line := range strings.Split(ansi.Wrap(m.settingsWorkspaceValue(key), inner, ""), "\n") {
			lines = append(lines, m.style(m.colors().text, "").Bold(true).Render(line))
		}
		lines = append(lines, "")
		for _, line := range strings.Split(ansi.Wrap(m.settingsWorkspaceDescription(key), inner, ""), "\n") {
			lines = append(lines, m.dim(line))
		}
	}
	if height >= 15 {
		lines = append(lines, "", m.dim(strings.Repeat("─", inner)), "", m.style(m.colors().text, "").Bold(true).Render(m.tr("备份", "Backup")), "")
		backup := domain.Obj(m.data["backup"])
		if len(backup) > 0 && backup["created_at"] != nil {
			lines = append(lines, m.dim(m.tr("最近备份", "Latest backup"))+"  "+detailTimestamp(backup["created_at"]))
		} else {
			for _, line := range strings.Split(ansi.Wrap(m.tr("订阅、配置与设置；可选包含流量历史。", "Profiles, configuration and settings; traffic history is optional."), inner, ""), "\n") {
				lines = append(lines, m.dim(line))
			}
			lines = append(lines, "", m.dim(m.tr("保存到本机私有目录。", "Saved in a private local directory.")))
		}
	}
	return m.workspacePanel(m.tr("所选设置", "Selected setting"), lines, width, height, false, true)
}

func (m *Model) renderSettings() string {
	w, h := m.bodyWidth(), m.workspaceHeight()
	rows := m.settingRows()
	if w < 85 || h < 10 {
		lines := []string{}
		if h > 1 {
			title := m.tr("设置 / 基础", "Settings / Basic")
			if m.cursors[5] >= len(basicSettings) {
				title = m.tr("设置 / 高级", "Settings / Advanced")
			}
			lines = append(lines, m.style(m.colors().primary, "").Bold(true).Render(pad(title, w)))
		}
		order := m.workspaceOrder()
		position, _ := m.workspacePosition()
		start, end := visibleNodeRange(len(order), position, max(1, h-len(lines)))
		for i := start; i < end; i++ {
			lines = append(lines, m.settingsWorkspaceLine(order[i], w))
		}
		return strings.Join(lines[:min(len(lines), h)], "\n")
	}
	left, right := w, 0
	if w >= 150 {
		left = w * 62 / 100
		right = w - left - 4
	}
	var list string
	if m.advanced && m.cursors[5] >= len(basicSettings) {
		indices := []int{}
		for index := len(basicSettings); index < len(rows); index++ {
			indices = append(indices, index)
		}
		list = m.settingsWorkspaceSection(m.tr("高级设置", "Advanced settings"), indices, left, h)
	} else if h >= 20 {
		basicHeight := min(17, max(13, h*58/100))
		statisticsHeight := h - basicHeight - 1
		basic := m.settingsWorkspaceSection(m.tr("基础设置", "Basic settings"), []int{0, 1, 2, 3, 7}, left, basicHeight)
		statistics := m.settingsWorkspaceSection(m.tr("流量统计", "Traffic statistics"), []int{4, 5, 6}, left, statisticsHeight)
		list = basic + "\n" + pad("", left) + "\n" + statistics
	} else {
		indices := []int{}
		for _, index := range m.workspaceOrder() {
			if index < min(len(basicSettings), len(rows)) {
				indices = append(indices, index)
			}
		}
		list = m.settingsWorkspaceSection(m.tr("基础设置与流量统计", "Basic settings and statistics"), indices, left, h)
	}
	if right == 0 {
		return list
	}
	listLines := strings.Split(list, "\n")
	detailLines := strings.Split(m.settingsWorkspaceDetail(right, h), "\n")
	for i := range listLines {
		listLines[i] = " " + pad(listLines[i], left) + "  " + pad(detailLines[i], right) + " "
	}
	return strings.Join(listLines, "\n")
}
