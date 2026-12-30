package ui

import (
	"fmt"
	"math"
	"strings"

	"github.com/charmbracelet/x/ansi"
	"mihomo-tui/internal/domain"
)

func (m *Model) renderHome() string {
	w, h := m.bodyWidth(), m.workspaceHeight()
	if w < 110 || h < 18 {
		return m.renderHomeCompact(w, h)
	}
	rw := min(43, max(37, w/5))
	lw := w - rw - 3
	mapLines, _ := m.homeSingleMap(lw-4, h-2)
	left := m.homeCityPanel(m.tr("连接地图 · 城市节点", "Connection map · Cities"), mapLines, lw, h, false)
	lines, focusedLine := m.homeCityStatusLines(rw-4, h-2)
	capacity := max(1, h-2)
	start, end := visibleNodeRange(len(lines), focusedLine, capacity)
	right := m.homeCityPanel(m.tr("连接状态", "Connection status"), lines[start:end], rw, h, true)
	return " " + strings.ReplaceAll(joinColumns(left, right, lw, rw), "\n", "\n ")
}

func (m *Model) homeCityPanel(title string, content []string, width, height int, surface bool) string {
	p := m.colors()
	line := "─"
	if m.ascii() {
		line = "-"
	}
	caption := "  " + m.style(p.text, "").Bold(true).Render(title) + "  "
	lines := []string{pad(caption, width), "  " + m.style(p.border, "").Render(strings.Repeat(line, max(0, width-4))) + "  "}
	for row := 0; row < height-2; row++ {
		text := ""
		if row < len(content) {
			text = content[row]
		}
		lines = append(lines, "  "+pad(text, width-4)+"  ")
	}
	if surface {
		for i := range lines {
			lines[i] = m.paintSurface(lines[i], p.card)
		}
	}
	return strings.Join(lines, "\n")
}

// The controller's resolved selection can differ from a group's nested choice.
func (m *Model) homeSelectedNode() (string, domain.Object) {
	name := domain.Str(m.data["selected"])
	if name == "" {
		name = domain.Str(m.currentGroup()["now"])
	}
	groups := domain.Rows(m.data["groups"])
	if domain.Str(m.data["mode"]) == "global" {
		for _, group := range groups {
			if domain.Str(group["name"]) == "GLOBAL" {
				name = domain.Str(group["now"])
				break
			}
		}
	}
	seen := map[string]bool{}
	for name != "" && !seen[name] {
		seen[name] = true
		next := ""
		for _, group := range groups {
			if domain.Str(group["name"]) == name {
				next = domain.Str(group["now"])
				break
			}
		}
		if next == "" {
			break
		}
		name = next
	}
	node := domain.Object{}
	rows := domain.Rows(m.data["all_nodes"])
	if _, complete := m.data["all_nodes"]; !complete {
		rows = domain.Rows(m.data["nodes"])
	}
	for _, row := range rows {
		if domain.Str(row["name"]) == name && name != "" {
			node = row
			break
		}
	}
	return label(name), node
}

func (m *Model) homeStatusLines(width int, spacious bool) ([]string, int) {
	p := m.colors()
	name, node := m.homeSelectedNode()
	name = homeMapNodeLabel(name)
	if name == "" {
		name = m.tr("尚未选择节点", "No node selected")
	}
	latency := delay(node["delay"])
	switch domain.Str(node["status"]) {
	case "failed", "unavailable":
		latency = m.tr("测试失败", "Test failed")
	case "timeout":
		latency = m.tr("测试超时", "Test timeout")
	case "error":
		latency = m.tr("测试异常", "Test error")
	}
	if spacious {
		lines, focusedLine := []string{}, 0
		add := func(text string, index int) {
			if index >= 0 {
				focused := m.workspaceFocused() && m.cursors[0] == index
				if m.cursors[0] == index {
					focusedLine = len(lines)
				}
				if focused {
					background := m.nodeColors().rowFocus
					if p.bg == "#0B1218" {
						background = "#153C41"
					}
					cursor := "› "
					if m.ascii() {
						cursor = "> "
					}
					text = m.paintSurface(m.style(p.text, background).Bold(true).Render(pad(m.style(p.primary, "").Render(cursor)+text, width)), background)
				} else {
					text = "  " + text
				}
			} else {
				text = "  " + text
			}
			lines = append(lines, pad(text, width))
		}
		blank := func() { lines = append(lines, "") }
		field := func(zh, en, value string, control bool) string {
			caption := m.tr(zh, en)
			labelWidth := min(max(10, width/2), max(1, width-10))
			label := m.dim(caption)
			if control {
				label = m.style(p.text, "").Render(caption)
			}
			return pad(label, labelWidth) + detailRight(m.nodeEllipsis(value, max(1, width-labelWidth-2)), max(1, width-labelWidth-2))
		}
		divider := func() {
			blank()
			line := "─"
			if m.ascii() {
				line = "-"
			}
			add(m.style(p.border, "").Render(strings.Repeat(line, max(1, width-4))), -1)
			blank()
		}
		blank()
		add(m.style(p.text, "").Bold(true).Render(m.nodeEllipsis(name, max(1, width-2))), 7)
		blank()
		if domain.Str(node["name"]) != "" {
			add(m.badge(m.tr("使用中", "In use")), -1)
		} else {
			add(m.dim(m.tr("尚未选择节点", "No node selected")), -1)
		}
		blank()
		blank()
		add(field("延迟", "Latency", latency, false), 9)
		add(field("协议", "Protocol", val(node, "type"), false), -1)
		add(field("策略组", "Group", label(m.currentGroup()["name"]), false), -1)
		position, source := m.homeLocationDescription(node)
		add(field("服务器位置", "Server location", position, false), -1)
		add(m.dim(source), -1)
		divider()
		core := domain.Obj(m.data["core"])
		coreState := m.tr("未知", "Unknown")
		if active, known := core["active"].(bool); known {
			coreState = m.tr("关闭", "Off")
			if active {
				coreState = m.style(p.green, "").Render(m.tr("开启", "On"))
			}
		}
		control := func(object domain.Object) string {
			text := state(m, object)
			if object["enabled"] == true && object["available"] != false {
				return m.style(p.green, "").Render(text)
			}
			return m.dim(text)
		}
		add(field("代理核心", "Core", coreState, true), 0)
		blank()
		add(field("系统代理", "System proxy", control(domain.Obj(m.data["system_proxy"])), true), 1)
		blank()
		add(field("虚拟网卡", "TUN", control(domain.Obj(m.data["tun"])), true), 2)
		blank()
		add(field("局域网代理", "LAN proxy", control(domain.Obj(m.data["lan"])), true), 10)
		divider()
		modes := [][3]string{{"rule", "规则", "Rule"}, {"global", "全局", "Global"}, {"direct", "直连", "Direct"}}
		if m.cursors[0] >= 3 && m.cursors[0] <= 5 {
			for index, mode := range modes {
				mark, color, value := "○ ", p.muted, ""
				if domain.Str(m.data["mode"]) == mode[0] {
					mark, color, value = "● ", p.green, m.tr("使用中", "Active")
				}
				text := pad(m.dim(m.tr(mode[1], mode[2])), max(1, width-4-ansi.StringWidth(value))) + m.style(color, "").Render(value)
				add(m.style(color, "").Render(mark)+text, index+3)
			}
		} else {
			mode := m.tr("未知", "Unknown")
			for _, item := range modes {
				if domain.Str(m.data["mode"]) == item[0] {
					mode = m.tr(item[1], item[2])
				}
			}
			add(field("网络模式", "Network mode", mode, false), -1)
		}
		blank()
		add(field("↓ 下载", "↓ Down", rate(domain.Obj(m.data["realtime"])["download"]), false), 8)
		available, tested := 0, 0
		for _, row := range domain.Rows(m.data["nodes"]) {
			if row["status"] == "available" || row["status"] == "ok" {
				available++
			}
			if row["delay"] != nil || domain.Str(row["status"]) != "" {
				tested++
			}
		}
		text := field("已测可用", "Tested OK", fmt.Sprintf("%d/%d", available, tested), false)
		if m.workspaceFocused() && m.cursors[0] == 6 {
			text = m.tr("测试全部节点", "Test all nodes")
		}
		add(text, 6)
		return lines, focusedLine
	}
	lines, focusedLine := []string{}, 0
	add := func(text string, index int) {
		if index >= 0 {
			if m.cursors[0] == index {
				focusedLine = len(lines)
			}
			text = m.workspaceRow(text, index, width)
		} else {
			text = "  " + text
		}
		lines = append(lines, pad(text, width))
	}
	blank := func() { lines = append(lines, "") }
	field := func(zh, en, value string) string {
		caption := m.tr(zh, en)
		labelWidth := min(max(10, width/2), max(1, width-10))
		return pad(m.dim(caption), labelWidth) + detailRight(m.nodeEllipsis(value, max(1, width-labelWidth-2)), max(1, width-labelWidth-2))
	}
	if spacious {
		blank()
	}
	add(m.dim(m.tr("当前节点", "Current node")), -1)
	add(m.style(p.text, "").Bold(true).Render(m.nodeEllipsis(name, max(1, width-2))), 7)
	add(m.dim(m.nodeEllipsis(val(node, "type")+" / "+label(m.currentGroup()["name"]), max(1, width-2))), -1)
	if spacious {
		blank()
	}
	add(field("延迟", "Latency", latency), 9)
	blank()
	core := domain.Obj(m.data["core"])
	coreState := m.tr("未知", "Unknown")
	if active, ok := core["active"].(bool); ok {
		coreState = m.tr("关闭", "Off")
		if active {
			coreState = m.tr("开启", "On")
		}
	}
	if domain.Bool(core["active"]) {
		coreState = m.style(p.green, "").Render(coreState)
	}
	control := func(object domain.Object) string {
		text := state(m, object)
		if object["enabled"] == true && object["available"] != false {
			return m.style(p.green, "").Render(text)
		}
		return m.dim(text)
	}
	add(field("代理核心", "Core", coreState), 0)
	add(field("系统代理", "System proxy", control(domain.Obj(m.data["system_proxy"]))), 1)
	add(field("虚拟网卡", "TUN", control(domain.Obj(m.data["tun"]))), 2)
	add(field("局域网代理", "LAN proxy", control(domain.Obj(m.data["lan"]))), 10)
	blank()
	add(m.dim(m.tr("网络模式", "Network mode")), -1)
	for i, mode := range [][3]string{{"rule", "规则模式", "Rule mode"}, {"global", "全局模式", "Global mode"}, {"direct", "直连模式", "Direct mode"}} {
		mark, color := "○ ", p.muted
		value := ""
		if domain.Str(m.data["mode"]) == mode[0] {
			mark, color = "● ", p.green
			value = m.tr("使用中", "Active")
		}
		modeWidth := max(1, width-4)
		text := pad(m.dim(m.nodeEllipsis(m.tr(mode[1], mode[2]), max(1, modeWidth-ansi.StringWidth(value)))), max(1, modeWidth-ansi.StringWidth(value))) + m.style(color, "").Render(value)
		add(m.style(color, "").Render(mark)+text, i+3)
	}
	blank()
	realtime, stats := domain.Obj(m.data["realtime"]), domain.Obj(m.data["stats"])
	add(m.dim(m.tr("实时流量", "Live traffic")), -1)
	add(field("↓ 下载", "↓ Down", rate(realtime["download"])), 8)
	add(field("↑ 上传", "↑ Up", rate(realtime["upload"])), -1)
	add(field("今日用量", "Today", domain.Size(stats["total"])), -1)
	available, tested := 0, 0
	for _, row := range domain.Rows(m.data["nodes"]) {
		if row["status"] == "available" || row["status"] == "ok" {
			available++
		}
		if row["delay"] != nil || domain.Str(row["status"]) != "" {
			tested++
		}
	}
	text := field("已测可用", "Tested OK", fmt.Sprintf("%d/%d", available, tested))
	if m.workspaceFocused() && m.cursors[0] == 6 {
		text = m.tr("测试全部节点", "Test all nodes")
	}
	add(text, 6)
	return lines, focusedLine
}

func (m *Model) renderHomeCompact(width, height int) string {
	// Compact rendering is a single internally scrolling control region. Header
	// and footer remain in the common shell, independent of this range.
	lines, focusedLine := m.homeStatusLines(max(1, width-2), false)
	filtered, selected := []string{}, 0
	for index, line := range lines {
		if strings.TrimSpace(line) == "" {
			continue
		}
		if index == focusedLine {
			selected = len(filtered)
		}
		filtered = append(filtered, line)
	}
	if height == 1 {
		return pad(filtered[selected], width)
	}
	capacity := max(1, height-1)
	start, end := visibleNodeRange(len(filtered), selected, capacity)
	out := []string{m.style(m.colors().primary, "").Bold(true).Render(pad(m.tr("连接状态", "Connection status"), width))}
	for _, line := range filtered[start:end] {
		out = append(out, pad(line, width))
	}
	return strings.Join(out, "\n")
}

func (m *Model) controlState(o domain.Object) string {
	text := state(m, o)
	if o["enabled"] == true && o["available"] != false {
		return m.style(m.colors().green, "").Render("[● " + text + "]")
	}
	return m.dim("[○ " + text + "]")
}

// chart plots only reported samples. Missing points remain gaps; no values are
// interpolated or added to make an empty graph look busy.
func (m *Model) chart(rows []domain.Object, width, height int, keys ...string) string {
	width = max(8, min(200, width))
	height = max(2, height)
	peak := 0.0
	known := 0
	for _, r := range rows {
		for _, key := range keys {
			if r[key] != nil && domain.Num(r[key]) >= 0 {
				peak = math.Max(peak, domain.Num(r[key]))
				known++
			}
		}
	}
	if len(rows) == 0 || known == 0 {
		return m.dim(m.tr("等待真实样本", "Waiting for real samples")) + "\n" + m.dim(strings.Repeat("·", width)) + "\n" + m.dim(m.tr("暂无数据", "No data yet"))
	}
	pixels := make([][]byte, height)
	for y := range pixels {
		pixels[y] = make([]byte, width)
	}
	colors := make([][]int, height)
	for y := range colors {
		colors[y] = make([]int, width)
	}
	dots := [4][2]byte{{1, 8}, {2, 16}, {4, 32}, {64, 128}}
	plot := func(x, y, series int) {
		if x < 0 || x >= width*2 || y < 0 || y >= height*4 {
			return
		}
		pixels[y/4][x/2] |= dots[y%4][x%2]
		colors[y/4][x/2] |= 1 << series
	}
	for series, key := range keys {
		lastX, lastY := -1, -1
		for i, row := range rows {
			if row[key] == nil || domain.Num(row[key]) < 0 {
				lastX, lastY = -1, -1
				continue
			}
			x := 0
			if len(rows) > 1 {
				x = int(float64(i) * float64(width*2-1) / float64(len(rows)-1))
			}
			y := height*4 - 1
			if peak > 0 {
				y -= int(domain.Num(row[key]) / peak * float64(height*4-1))
			}
			plot(x, y, series)
			if lastX >= 0 {
				dx, dy := x-lastX, y-lastY
				steps := max(dx, int(math.Abs(float64(dy))))
				for step := 0; step <= steps; step++ {
					if steps > 0 {
						plot(lastX+int(math.Round(float64(dx*step)/float64(steps))), lastY+int(math.Round(float64(dy*step)/float64(steps))), series)
					}
				}
			}
			lastX, lastY = x, y
		}
	}
	out := []string{m.dim(m.tr("最高采样值：", "Max sample: ") + domain.Size(peak))}
	for y := 0; y < height; y++ {
		var line strings.Builder
		for x := 0; x < width; x++ {
			text := " "
			if pixels[y][x] != 0 {
				if m.ascii() {
					text = "."
					if colors[y][x] == 3 {
						text = "*"
					}
				} else {
					text = string(rune(0x2800) + rune(pixels[y][x]))
				}
			}
			fg := m.colors().primary
			if colors[y][x]&2 != 0 {
				fg = m.colors().green
			}
			line.WriteString(m.style(fg, m.colors().bg).Render(text))
		}
		out = append(out, line.String())
	}
	out = append(out, m.dim(strings.Repeat("─", width)), m.style(m.colors().primary, "").Render(m.tr("● 上传", "● Upload"))+"  "+m.style(m.colors().green, "").Render(m.tr("● 下载", "● Download")))
	return strings.Join(out, "\n")
}
