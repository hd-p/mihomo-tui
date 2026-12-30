package ui

import (
	"fmt"
	"strings"

	"github.com/charmbracelet/x/ansi"
	"mihomo-tui/internal/domain"
)

// Parent navigation, keyboard focus and the selected child are separate states.
type nodeTheme struct {
	accent, groupFocus, rowFocus, selected, activeBorder string
}

func (m *Model) nodeColors() nodeTheme {
	p := m.colors()
	cfg := domain.Obj(m.data["settings"])
	n := nodeTheme{"#60D4C5", "#24313D", "#1B2C38", "#16332B", "#506574"}
	if p.bg == "#F7F8FC" {
		n = nodeTheme{"#007F77", "#DAE3EA", "#E6EDF3", "#DDEFE4", "#80919E"}
	}
	if domain.Str(cfg["accent"]) != "" {
		n.accent = p.primary
	}
	if mode := domain.Str(cfg["color_mode"]); mode == "256" || mode == "8" || p.plain {
		n = nodeTheme{p.primary, p.high, p.card, p.onGreen, p.border}
	}
	return n
}

func visibleNodeRange(total, cursor, capacity int) (int, int) {
	capacity = max(1, capacity)
	cursor = max(0, min(cursor, max(0, total-1)))
	start := max(0, min(cursor-capacity+1, max(0, total-capacity)))
	return start, min(total, start+capacity)
}

// nodeVisibleRange is local to the child table, independent of the page viewport.
func (m *Model) nodeVisibleRange() (int, int) {
	return visibleNodeRange(len(m.nodes()), m.cursors[1], m.nodeListCapacity())
}

func (m *Model) nodeListCapacity() int {
	h := max(1, m.viewport.Height)
	if m.bodyWidth() < 85 || h < 7 {
		return max(1, h-1)
	}
	return max(1, min(22, h-6))
}

func (m *Model) nodeEllipsis(s string, width int) string {
	if ansi.StringWidth(s) <= width {
		return s
	}
	if width < 1 {
		return ""
	}
	tail := "…"
	if m.ascii() {
		tail = strings.Repeat(".", min(3, width))
	}
	return ansi.Truncate(s, width, tail)
}

func nodeRight(s string, width int) string {
	s = clip(s, width)
	return strings.Repeat(" ", max(0, width-ansi.StringWidth(s))) + s
}

func (m *Model) groupKind(g domain.Object) string {
	if domain.Bool(g["manual"]) {
		return m.tr("手动", "Manual")
	}
	switch strings.ToLower(domain.Str(g["type"])) {
	case "fallback":
		return m.tr("故障转移", "Fallback")
	case "loadbalance", "load-balance":
		return m.tr("负载均衡", "Balance")
	case "direct":
		return m.tr("直连", "Direct")
	case "reject":
		return m.tr("拒绝", "Reject")
	default:
		return m.tr("自动", "Auto")
	}
}

func (m *Model) nodePanel(title string, content []string, width, height int, active, surface bool) string {
	p, n := m.colors(), m.nodeColors()
	fg, edge := p.text, p.border
	if active {
		fg, edge = n.accent, n.activeBorder
	}
	h, v, tl, tr, bl, br := "─", "│", "╭", "╮", "╰", "╯"
	if m.ascii() {
		h, v, tl, tr, bl, br = "-", "|", "+", "+", "+", "+"
	}
	width, height = max(5, width), max(2, height)
	caption := " " + m.nodeEllipsis(title, width-5) + " "
	lines := []string{m.style(edge, "").Render(tl+h) + m.style(fg, "").Bold(true).Render(caption) + m.style(edge, "").Render(strings.Repeat(h, max(0, width-3-ansi.StringWidth(caption)))+tr)}
	for row := 0; row < height-2; row++ {
		line := ""
		if row < len(content) {
			line = content[row]
		}
		lines = append(lines, m.style(edge, "").Render(v)+" "+pad(line, width-4)+" "+m.style(edge, "").Render(v))
	}
	lines = append(lines, m.style(edge, "").Render(bl+strings.Repeat(h, width-2)+br))
	if surface {
		for i, line := range lines {
			lines[i] = m.paintSurface(line, p.card)
		}
	}
	return strings.Join(lines, "\n")
}

func (m *Model) renderGroups(width, height int, compact bool) string {
	p, n := m.colors(), m.nodeColors()
	groups := domain.Rows(m.data["groups"])
	inner := max(4, width-4)
	capacity := m.nodeListCapacity()
	start, end := visibleNodeRange(len(groups), m.groupCursor, capacity)
	kindWidth := 4
	for _, g := range groups {
		kindWidth = max(kindWidth, ansi.StringWidth(m.groupKind(g)))
	}
	kindWidth = min(kindWidth, max(4, inner/3))
	nameWidth := max(1, inner-kindWidth-4)
	lines := []string{}
	if !compact {
		lines = append(lines, "", m.dim("  "+pad(m.tr("名称", "Name"), nameWidth)+" "+nodeRight(m.tr("类型", "Type"), kindWidth)+" "), "")
	}
	current := domain.Str(m.currentGroup()["name"])
	for i := start; i < end; i++ {
		g := groups[i]
		mark := " "
		if domain.Str(g["name"]) == current {
			mark = "▎"
			if m.ascii() {
				mark = "|"
			}
		}
		focused := m.focus == focusGroups && m.dialog == nil && !m.pending() && m.groupCursor == i
		label := m.nodeEllipsis(label(g["name"]), nameWidth)
		fg, formatted := p.text, ""
		if mark != " " {
			fg = n.accent
		}
		if focused {
			if p.plain || domain.Str(domain.Obj(m.data["settings"])["color_mode"]) == "8" {
				formatted = pad("["+m.nodeEllipsis(label, max(1, nameWidth-2))+"]", nameWidth)
			} else {
				formatted = m.style(p.text, n.groupFocus).Bold(true).Render(label) + strings.Repeat(" ", max(0, nameWidth-ansi.StringWidth(label)))
			}
		} else {
			formatted = m.style(fg, "").Bold(mark != " ").Render(pad(label, nameWidth))
		}
		bar := " "
		if len(groups) > capacity {
			thumbHeight := max(1, capacity*capacity/len(groups))
			thumbTop := (start * (capacity - thumbHeight)) / max(1, len(groups)-capacity)
			barColor := p.border
			if i-start >= thumbTop && i-start < thumbTop+thumbHeight {
				barColor = p.muted
			}
			bar = m.style(barColor, "").Render("│")
			if m.ascii() {
				bar = m.style(barColor, "").Render("|")
			}
		}
		lines = append(lines, m.style(n.accent, "").Render(mark)+" "+formatted+" "+m.dim(nodeRight(m.groupKind(g), kindWidth))+bar)
	}
	if len(groups) == 0 {
		lines = append(lines, m.dim(m.tr("暂无策略组", "No groups")))
	}
	if compact {
		return strings.Join(lines, "\n")
	}
	return m.nodePanel(fmt.Sprintf(m.tr("策略组 · %d", "Groups · %d"), len(groups)), lines, width, height, m.focus == focusGroups, true)
}

type nodeColumns struct{ name, protocol, latency, state int }

func nodeTableColumns(inner int) nodeColumns {
	if inner >= 68 {
		return nodeColumns{inner - 48, 14, 10, 16}
	}
	if inner >= 40 {
		return nodeColumns{inner - 28, 0, 10, 12}
	}
	stateWidth := min(12, max(8, inner/3))
	return nodeColumns{max(1, inner-stateWidth-3), 0, 0, stateWidth}
}

func (m *Model) selectedNodeLabel() string {
	if domain.Bool(m.currentGroup()["manual"]) {
		return m.tr("本组已选", "Selected here")
	}
	return m.tr("当前出口", "Current exit")
}

func (m *Model) nodeState(r domain.Object) (string, string) {
	latency := delay(r["delay"])
	testStatus := ""
	switch domain.Str(r["status"]) {
	case "failed", "unavailable":
		testStatus, latency = m.tr("失败", "Failed"), "—"
	case "timeout":
		testStatus, latency = m.tr("超时", "Timeout"), "—"
	case "error":
		testStatus, latency = m.tr("测试异常", "Test error"), "—"
	}
	if name := domain.Str(r["name"]); name != "" && name == domain.Str(m.currentGroup()["now"]) {
		return m.selectedNodeLabel(), latency
	}
	if testStatus != "" {
		return testStatus, latency
	}
	switch domain.Str(r["status"]) {
	case "available", "ok":
		return m.tr("未选", "Not selected"), latency
	default:
		if r["delay"] != nil {
			return m.tr("未选", "Not selected"), latency
		}
		return m.tr("未测试", "Untested"), latency
	}
}

func (m *Model) nodeTableLine(row domain.Object, index, inner int, headers bool) string {
	p, n, cols := m.colors(), m.nodeColors(), nodeTableColumns(inner)
	focused := !headers && m.focus == 0 && m.dialog == nil && !m.pending() && m.cursors[1] == index
	selected := !headers && domain.Str(row["name"]) != "" && domain.Str(row["name"]) == domain.Str(m.currentGroup()["now"])
	name, protocol, status, latency := label(row["name"]), val(row, "type"), "", ""
	status, latency = m.nodeState(row)
	if headers {
		name, protocol, latency, status = m.tr("节点名称", "Node name"), m.tr("协议", "Protocol"), m.tr("延迟", "Latency"), m.tr("选择状态", "State")
	}
	marker, bg, fg := "  ", "", p.text
	if focused {
		marker, bg = "> ", n.rowFocus
		if !m.ascii() {
			marker = "› "
		}
	}
	if headers {
		fg = p.muted
	}
	parts := []string{m.style(fg, bg).Render(marker), m.style(fg, bg).Bold(focused || headers).Render(pad(m.nodeEllipsis(name, cols.name), cols.name))}
	if cols.protocol > 0 {
		parts = append(parts, m.style(p.muted, bg).Render("  "+pad(protocol, cols.protocol)))
	}
	if cols.latency > 0 {
		parts = append(parts, m.style(fg, bg).Render("  "+nodeRight(latency, cols.latency)))
	}
	stateStyle := m.style(p.muted, bg)
	if selected {
		stateStyle = m.style(p.green, n.selected)
	}
	parts = append(parts, m.style(fg, bg).Render(" "), stateStyle.Render(pad(status, cols.state)))
	line := pad(strings.Join(parts, ""), inner)
	if focused {
		return m.paintSurface(line, n.rowFocus)
	}
	return line
}

func (m *Model) renderNodeTable(width, height int, compact bool) string {
	rows, lines := m.nodes(), []string{}
	inner := max(4, width-4)
	if !compact {
		lines = append(lines, "", m.nodeTableLine(nil, 0, inner, true), "")
	}
	start, end := m.nodeVisibleRange()
	for i := start; i < end; i++ {
		lines = append(lines, m.nodeTableLine(rows[i], i, inner, false))
	}
	if len(rows) == 0 {
		lines = append(lines, m.dim(m.tr("没有匹配节点", "No matching nodes")))
	}
	if compact {
		return strings.Join(lines, "\n")
	}
	return m.nodePanel(fmt.Sprintf(m.tr("%s / 节点 · %d", "%s / Nodes · %d"), label(m.currentGroup()["name"]), len(rows)), lines, width, height, m.focus == 0, false)
}

func (m *Model) nodeDetails(width, height int) string {
	inner := max(8, width-4)
	lines, title := []string{""}, m.tr("节点详情", "Node details")
	object := m.focused()
	if m.focus == focusGroups {
		title = m.tr("策略组预览", "Group preview")
		groups := domain.Rows(m.data["groups"])
		if len(groups) == 0 {
			return m.nodePanel(title, []string{m.dim(m.tr("暂无策略组", "No groups"))}, width, height, false, true)
		}
		object = groups[max(0, min(m.groupCursor, len(groups)-1))]
	}
	name := label(object["name"])
	lines = append(lines, m.style(m.colors().text, "").Bold(true).Render(ansi.Wrap(name, inner, "")), "")
	add := func(zh, en, value string) {
		key := m.tr(zh, en)
		room := max(1, inner-ansi.StringWidth(key)-2)
		lines = append(lines, m.dim(key)+"  "+nodeRight(m.nodeEllipsis(value, room), room))
	}
	if m.focus == focusGroups {
		add("类型", "Type", m.groupKind(object))
		lines = append(lines, "")
		add("当前查看", "Viewing", label(m.currentGroup()["name"]))
		add("实际出口", "Exit", label(m.data["selected"]))
	} else if object != nil {
		status, latency := m.nodeState(object)
		if name := domain.Str(object["name"]); name != "" && name == domain.Str(m.currentGroup()["now"]) {
			lines = append(lines, m.style(m.colors().green, "").Render(status), "")
		} else {
			lines = append(lines, m.dim(status), "")
		}
		add("延迟", "Latency", latency)
		add("协议", "Protocol", val(object, "type"))
		if object["location"] != nil || m.data["all_nodes"] != nil {
			position, source := m.homeLocationDescription(object)
			add("服务器位置", "Server location", position)
			add("定位来源", "Location source", source)
		}
		if object["provider"] != nil || object["source"] != nil {
			value := val(object, "provider")
			if object["provider"] == nil {
				value = val(object, "source")
			}
			add("来源", "Source", value)
		}
		add("所属策略组", "Group", label(m.currentGroup()["name"]))
		if reason := domain.Str(object["error"]); reason != "" {
			add("测试说明", "Test details", label(reason))
		}
		if object["server"] != nil {
			lines = append(lines, "")
			add("地址", "Address", val(object, "server"))
		}
		if object["port"] != nil {
			add("端口", "Port", val(object, "port"))
		}
	}
	return m.nodePanel(title, strings.Split(strings.Join(lines, "\n"), "\n"), width, height, false, true)
}

func (m *Model) renderNodes() string {
	w, h := m.bodyWidth(), max(1, m.viewport.Height)
	if w < 85 || h < 7 {
		group := label(m.currentGroup()["name"])
		caption := m.tr(group+" / 节点", group+" / Nodes")
		body := m.renderNodeTable(w, h, true)
		if m.focus == focusGroups {
			caption = fmt.Sprintf(m.tr("策略组 / 当前查看 %s", "Groups / Viewing %s"), group)
			body = m.renderGroups(w, h, true)
		}
		lines := strings.Split(body, "\n")
		if h == 1 {
			return pad(clip(caption, max(1, w/3))+" "+clip(lines[0], max(1, w-w/3-1)), w)
		}
		out := []string{m.style(m.nodeColors().accent, "").Bold(true).Render(pad(caption, w))}
		for _, line := range lines[:min(len(lines), h-1)] {
			out = append(out, pad(line, w))
		}
		return strings.Join(out, "\n")
	}
	groupWidth := min(39, max(24, w/5))
	detailWidth := 0
	if w >= 150 {
		detailWidth = min(49, max(32, w/4))
	}
	nodeWidth := w - groupWidth - 3
	if detailWidth > 0 {
		nodeWidth -= detailWidth + 2
	}
	groups := m.renderGroups(groupWidth, h, false)
	nodes := m.renderNodeTable(nodeWidth, h, false)
	groupLines, nodeLines := strings.Split(groups, "\n"), strings.Split(nodes, "\n")
	detailLines := []string{}
	if detailWidth > 0 {
		detailLines = strings.Split(m.nodeDetails(detailWidth, h), "\n")
	}
	lines := make([]string, h)
	for i := range lines {
		lines[i] = " " + pad(groupLines[i], groupWidth) + "  " + pad(nodeLines[i], nodeWidth)
		if detailWidth > 0 {
			lines[i] += "  " + pad(detailLines[i], detailWidth)
		}
		lines[i] = pad(lines[i], w)
	}
	return strings.Join(lines, "\n")
}
