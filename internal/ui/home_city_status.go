package ui

import (
	"strings"

	"github.com/charmbracelet/x/ansi"
	"mihomo-tui/internal/domain"
)

// Keep the city map's sidebar short enough to read as one connection summary.
// The returned row follows the original home control indices for scrolling.
func (m *Model) homeCityStatusLines(width, height int) ([]string, int) {
	width = max(1, width)
	inner := max(0, width-2)
	p := m.colors()
	lines, focusedLine := []string{}, 0
	add := func(text string, index int) {
		prefix := "  "
		selected := index >= 0 && m.cursors[0] == index
		if selected {
			focusedLine = len(lines)
		}
		if selected && m.workspaceFocused() {
			prefix = m.style(p.primary, "").Render("› ")
			background := p.high
			if p.bg == "#0B1218" {
				background = "#173D43"
			}
			text = m.paintSurface(m.style(p.text, background).Bold(true).Render(pad(prefix+text, width)), background)
		} else {
			text = pad(prefix+text, width)
		}
		lines = append(lines, text)
	}
	blank := func() {
		if height >= 28 {
			lines = append(lines, pad("", width))
		}
	}
	field := func(zh, en, value string, control bool) string {
		caption := m.tr(zh, en)
		labelWidth := min(max(10, inner/2), max(0, inner-8))
		color := p.muted
		if control {
			color = p.text
		}
		return pad(m.style(color, "").Render(caption), labelWidth) + detailRight(m.nodeEllipsis(value, inner-labelWidth), inner-labelWidth)
	}
	divider := func() {
		line := "─"
		if m.ascii() {
			line = "-"
		}
		add(m.style(p.border, "").Render(strings.Repeat(line, inner)), -1)
	}

	name, node := m.homeSelectedNode()
	name = homeMapNodeLabel(name)
	if name == "" {
		name = m.tr("尚未选择节点", "No node selected")
	}
	add(m.dim(m.tr("当前连接", "Current connection")), -1)
	blank()
	badge := ""
	if domain.Str(node["name"]) != "" {
		badge = " · " + m.tr("使用中", "In use")
	}
	add(m.style(p.green, "").Bold(true).Render(m.nodeEllipsis(name, max(1, inner-ansi.StringWidth(badge)))+badge), 7)
	blank()
	latency, latencyColor := delay(node["delay"]), p.muted
	if latency != "—" {
		latencyColor = p.green
	}
	switch domain.Str(node["status"]) {
	case "failed", "unavailable":
		latency, latencyColor = m.tr("测试失败", "Test failed"), p.error
	case "timeout":
		latency, latencyColor = m.tr("测试超时", "Test timeout"), p.error
	case "error":
		latency, latencyColor = m.tr("测试异常", "Test error"), p.error
	case "untested", "testing":
		latency, latencyColor = "—", p.muted
	}
	add(field("延迟", "Latency", m.style(latencyColor, "").Render(latency), false), 9)
	add(field("协议", "Protocol", val(node, "type"), false), -1)
	add(field("策略组", "Group", m.workspaceValue(m.currentGroup()["name"]), false), -1)
	divider()
	position, source := m.homeLocationDescription(node)
	add(field("位置", "Position", position, false), -1)
	add(m.dim(m.nodeEllipsis(m.tr("位置来源：", "Source: ")+source, inner)), -1)
	divider()

	add(m.dim(m.tr("网络开关", "Network controls")), -1)
	blank()
	coreState := m.tr("未知", "Unknown")
	if active, known := domain.Obj(m.data["core"])["active"].(bool); known {
		coreState = m.tr("关闭", "Off")
		if active {
			coreState = m.style(p.green, "").Render(m.tr("开启", "On"))
		}
	}
	add(field("代理核心", "Core", coreState, true), 0)
	for _, control := range []struct {
		zh, en, key string
		index       int
	}{{"系统代理", "System proxy", "system_proxy", 1}, {"虚拟网卡", "TUN", "tun", 2}, {"局域网代理", "LAN proxy", "lan", 10}} {
		blank()
		object := domain.Obj(m.data[control.key])
		color := p.muted
		if object["enabled"] == true && object["available"] != false {
			color = p.green
		}
		add(field(control.zh, control.en, m.style(color, "").Render(state(m, object)), true), control.index)
	}
	mode := m.tr("未知", "Unknown")
	for index, item := range [][3]string{{"rule", "规则模式", "Rule mode"}, {"global", "全局模式", "Global mode"}, {"direct", "直连模式", "Direct mode"}} {
		active := domain.Str(m.data["mode"]) == item[0]
		if active {
			mode = m.tr(item[1], item[2])
		}
		if m.cursors[0] >= 3 && m.cursors[0] <= 5 {
			value := ""
			if active {
				value = m.style(p.green, "").Render(m.tr("使用中", "Active"))
			}
			add(field(item[1], item[2], value, true), index+3)
		}
	}
	if m.cursors[0] < 3 || m.cursors[0] > 5 {
		add(field("网络模式", "Network mode", mode, false), -1)
	}
	divider()
	add(m.dim(m.tr("实时流量", "Live traffic")), -1)
	blank()
	realtime := domain.Obj(m.data["realtime"])
	add(field("↓ 下载", "↓ Down", rate(realtime["download"]), false), 8)
	add(field("↑ 上传", "↑ Up", rate(realtime["upload"]), false), -1)
	if m.cursors[0] == 6 {
		add(m.style(p.text, "").Render(m.tr("测试全部节点", "Test all nodes")), 6)
	}
	return lines, focusedLine
}
