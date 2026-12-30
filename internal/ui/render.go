package ui

import (
	"fmt"
	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"mihomo-tui/internal/domain"
	"strings"
)

// Quiet terminal surfaces keep focus and actual network state distinct.
const (
	sourcePrimary          = "#91B9FF"
	sourceOnPrimary        = "#002E6A"
	sourcePrimaryContainer = "#4D8EFF"
	sourceSecondary        = "#70D8B2"
	sourceOnSecondary      = "#003824"
	sourceError            = "#FFB4AB"
	sourceSurface          = "#111827"
	sourceLow              = "#111827"
	sourceContainer        = "#182235"
	sourceHigh             = "#253752"
	sourceText             = "#E6EDF7"
	sourceMuted            = "#91A1B9"
	sourceOutline          = "#34435A"
)

type palette struct {
	primary, onPrimary, green, onGreen, error, bg, low, card, high, text, muted, border string
	plain                                                                               bool
}

func (m *Model) colors() palette {
	cfg := domain.Obj(m.data["settings"])
	p := palette{sourcePrimary, sourceOnPrimary, sourceSecondary, sourceOnSecondary, sourceError, sourceSurface, sourceLow, sourceContainer, sourceHigh, sourceText, sourceMuted, sourceOutline, false}
	{
		p = palette{"#82DAC1", "#0B151D", "#82DAC1", "#173D43", "#B86C78", "#0B151D", "#0F1C26", "#0F1C26", "#173D43", "#CBD9E1", "#849AA9", "#293D49", false}
	}
	if domain.Str(cfg["theme"]) == "light" || domain.Str(cfg["theme"]) == "auto" && !lipgloss.HasDarkBackground() {
		p = palette{"#285EAA", "#FFFFFF", "#087F55", "#FFFFFF", "#A82830", "#F7F8FC", "#F7F8FC", "#EDF0F7", "#DCE7F7", "#20242C", "#637087", "#BCC7D8", false}
	}
	switch domain.Str(cfg["accent"]) {
	case "green":
		p.primary = p.green
		p.onPrimary = p.onGreen
	case "amber":
		p.primary = "#FFB95F"
		p.onPrimary = "#472A00"
	case "violet":
		p.primary = "#CBBEFF"
		p.onPrimary = "#30235E"
	}
	switch domain.Str(cfg["color_mode"]) {
	case "none":
		p.plain = true
	case "256":
		p.primary = "153"
		p.onPrimary = "18"
		p.green = "78"
		p.onGreen = "22"
		p.error = "217"
		p.bg = "233"
		p.low = "233"
		p.card = "234"
		p.high = "237"
		p.text = "254"
		p.muted = "246"
		p.border = "240"
	case "8":
		p.primary = "4"
		p.onPrimary = "0"
		p.green = "2"
		p.onGreen = "0"
		p.error = "1"
		p.bg = "0"
		p.low = "0"
		p.card = "0"
		p.high = "0"
		p.text = "7"
		p.muted = "7"
		p.border = "7"
	}
	return p
}
func (m *Model) style(fg, bg string) lipgloss.Style {
	s := lipgloss.NewStyle()
	if m.colors().plain {
		return s
	}
	if fg != "" {
		s = s.Foreground(lipgloss.Color(fg))
	}
	if bg != "" {
		s = s.Background(lipgloss.Color(bg))
	}
	return s
}
func clip(s string, w int) string {
	if w < 1 {
		return ""
	}
	return ansi.Truncate(s, w, "")
}
func pad(s string, w int) string {
	s = clip(s, w)
	return s + strings.Repeat(" ", max(0, w-ansi.StringWidth(s)))
}
func (m *Model) ascii() bool {
	return domain.Str(domain.Obj(m.data["settings"])["glyph_mode"]) == "ascii"
}
func (m *Model) dim(s string) string { return m.style(m.colors().muted, "").Render(s) }
func (m *Model) badge(s string) string {
	p := m.colors()
	return m.style(p.green, "").Render("● " + s)
}
func (m *Model) button(s string, focused, primary bool) string {
	p := m.colors()
	if focused {
		return m.style(p.primary, p.high).Bold(true).Render("> " + s + " ")
	}
	if primary {
		return m.style(p.primary, "").Render(" " + s + " ")
	}
	return m.style(p.muted, "").Render(" " + s + " ")
}
func (m *Model) row(s string, index, width int) string {
	focused := m.focus == 0 && m.dialog == nil && m.cursors[m.page] == index
	p := m.colors()
	if focused {
		return m.paintSurface(m.style(p.text, m.nodeColors().rowFocus).Bold(true).Render(pad("> "+s, width)), m.nodeColors().rowFocus)
	}
	return m.style(p.text, "").Render(pad("  "+s, width))
}
func (m *Model) menuRow(s string, focused bool, w int) string {
	p := m.colors()
	if focused {
		return m.paintSurface(m.style(p.primary, p.high).Bold(true).Render(pad("> "+s, w)), p.high)
	}
	return m.style(p.text, "").Render(pad("  "+s, w))
}
func (m *Model) card(title, content string, w int) string {
	w = max(8, w)
	p := m.colors()
	h := "─"
	if m.ascii() {
		h = "-"
	}
	edge := m.style(p.border, "")
	caption := "  "
	if title != "" {
		caption += m.style(p.text, "").Bold(true).Render(clip(title, w-6)) + "  "
	}
	lines := []string{caption + edge.Render(strings.Repeat(h, max(0, w-ansi.StringWidth(caption))))}
	for _, line := range strings.Split(content, "\n") {
		lines = append(lines, "  "+pad(line, w-4)+"  ")
	}
	lines = append(lines, "")
	return strings.Join(lines, "\n")
}
func wrapItems(items []string, w int) string {
	lines := []string{}
	line := ""
	for _, item := range items {
		if line != "" && ansi.StringWidth(line)+1+ansi.StringWidth(item) > w {
			lines = append(lines, pad(line, w))
			line = ""
		}
		if line != "" {
			line += " "
		}
		line += clip(item, w)
	}
	if line != "" {
		lines = append(lines, pad(line, w))
	}
	return strings.Join(lines, "\n")
}
func (m *Model) shellTop() string { return m.header() }
func (m *Model) shellBottom() string {
	if m.dialog == nil && !m.pending() {
		return m.hierarchyBottom()
	}
	p := m.colors()
	message := m.message
	if m.busy != "" {
		message = m.spinner.View() + " " + message
	}
	if m.focus == 1 && m.dialog == nil && !m.pending() {
		tools := m.toolbar()
		if len(tools) > 0 {
			tool := tools[m.toolCursor%len(tools)]
			message = m.tr("操作：", "Action: ") + tool.label + m.tr(" · Enter 执行", " · Enter to run")
			if m.busy != "" {
				message += m.tr(" · 处理中", " · Working")
			}
		}
	}
	if m.exitRequested && !m.quitting {
		message = m.tr("等待任务安全结束，随后退出…", "Waiting for safe completion before exit…")
	}
	fg := p.muted
	if m.messageError {
		fg = p.error
	}
	hints := m.contextualHint()
	if m.width < 65 {
		hints = m.tr("↑↓选 Tab切区 Enter执行 Esc取消 q退出", "↑↓ select Tab region Enter do Esc back q quit")
	}
	if m.dialog != nil {
		switch m.dialog.kind {
		case "confirm":
			hints = m.tr("←→ 选择  Enter 确认  Esc 返回", "←→ select  Enter confirm  Esc back")
		case "menu":
			hints = m.tr("↑↓ 选择  Enter 确认  Esc 返回", "↑↓ select  Enter confirm  Esc back")
		case "preview":
			hints = m.tr("↑↓ 滚动  Enter 关闭  Esc 返回", "↑↓ scroll  Enter close  Esc back")
		default:
			hints = m.tr("↑↓ 字段  Ctrl+U 清空  Enter 确认  Esc 返回", "↑↓ fields  Ctrl+U clear  Enter confirm  Esc back")
		}
	}
	if m.pending() {
		hints = m.tr("Enter 保留 TUN  Esc 恢复  q 恢复后退出", "Enter keep TUN  Esc restore  q restore then quit")
	}
	scroll := ""
	if m.viewport.TotalLineCount() > m.viewport.Height {
		scroll = fmt.Sprintf(" %.0f%%", m.viewport.ScrollPercent()*100)
	}
	return m.style(fg, "").Render(pad("  "+message, m.bodyWidth())) + "\n" + m.dim(pad("  "+hints+scroll, m.bodyWidth()))
}

func (m *Model) hierarchyBottom() string {
	p := m.colors()
	message := m.message
	if m.busy != "" {
		message = m.spinner.View() + " " + message
	}
	if m.exitRequested && !m.quitting {
		message = m.tr("等待任务安全结束，随后退出…", "Waiting for safe completion before exit…")
	}
	color := p.muted
	if m.messageError {
		color = p.error
	}
	guide := m.tr("↑↓ 移动  ←→ 选择/切换  Enter 确认  Esc 返回  ? 帮助", "↑↓ move  ←→ area  Enter confirm  Esc back  ? help")
	if m.width < 65 {
		guide = m.tr("↑↓移动 ←→切区 Enter确认 Esc返回 ?帮助", "↑↓move ←→area Enter do Esc back ?help")
	}
	tools := m.renderToolbar()
	if m.height >= 24 {
		w := m.bodyWidth()
		if m.page == 0 {
			line := "─"
			if m.ascii() {
				line = "-"
			}
			tools = "  " + m.style(p.border, "").Render(strings.Repeat(line, max(0, w-4))) + "\n\n" + tools + "\n"
		} else {
			caption := m.tr(" 操作 ", " Actions ")
			top := " " + m.style(p.border, p.card).Render("─") + m.style(p.text, p.card).Bold(true).Render(caption) + m.style(p.border, p.card).Render(strings.Repeat("─", max(0, w-ansi.StringWidth(caption)-3)))
			lines := []string{top, ""}
			lines = append(lines, strings.Split(tools, "\n")...)
			lines = append(lines, "")
			for i := range lines {
				lines[i] = m.paintSurface(pad(lines[i], w), p.card)
			}
			tools = strings.Join(lines, "\n")
		}
	}
	return tools + "\n" + m.style(color, "").Render(pad("  "+message, m.bodyWidth())) + "\n" + m.paintSurface(m.dim(pad("  "+guide, m.bodyWidth())), p.low)
}
func (m *Model) syncViewport() {
	top, bottom := m.shellTop(), m.shellBottom()
	m.viewport.Width = m.bodyWidth()
	m.viewport.Height = max(1, m.height-lipgloss.Height(top)-lipgloss.Height(bottom))
	var body string
	if m.pending() {
		body = m.renderPending()
	} else if m.dialog != nil {
		body = m.renderDialog()
	} else {
		body = m.renderPage()
	}
	m.viewport.SetContent(body)
	if m.dialog == nil && !m.pending() {
		m.viewport.GotoTop()
		return
	}
	if m.focus != 0 && m.dialog == nil && !m.pending() {
		return
	}
	if m.dialog != nil && m.dialog.kind == "preview" {
		return
	}
	for line, s := range strings.Split(body, "\n") {
		if strings.Contains(ansi.Strip(s), "> ") {
			if line < m.viewport.YOffset {
				m.viewport.SetYOffset(line)
			} else if line+1 >= m.viewport.YOffset+m.viewport.Height {
				m.viewport.SetYOffset(max(0, line-m.viewport.Height+min(3, m.viewport.Height)))
			}
			break
		}
	}
}
func (m *Model) View() string {
	if m.quitting {
		return m.tr("界面已退出。\n", "Interface closed.\n")
	}
	if m.width < 36 || m.height < 12 {
		if m.pending() {
			return clip(m.tr("TUN 待确认：Enter 保留，Esc 恢复", "TUN pending: Enter keep, Esc restore"), m.width) + "\n" + clip(m.tr("q 恢复后退出", "q restores then quits"), m.width)
		}
		return clip(m.tr("请将窗口放大至至少 36×12。输入和选择已保留。", "Enlarge the window to at least 36×12. Input is preserved."), m.width) + "\n" + clip(m.tr("q 安全退出 · Esc 取消", "q safe exit · Esc cancel"), m.width)
	}
	top := m.shellTop()
	body := m.viewport.View()
	bottom := m.shellBottom()
	out := top + "\n" + body + "\n" + bottom
	lines := strings.Split(out, "\n")
	for i := range lines {
		if m.ascii() {
			lines[i] = strings.NewReplacer("↑", "^", "↓", "v", "←", "<", "→", ">", "▎", "|", "›", ">", "─", "-", "·", ".", "—", "-", "…", "...", "●", "*", "○", "o", "◆", "*", "◇", "o", "◈", "*", "≡", "=", "↗", "/", "⚙", "C", "│", "|", "–", "-").Replace(lines[i])
		}
		lines[i] = pad(lines[i], m.width)
		if !m.hasSidebar() {
			lines[i] = m.paintSurface(lines[i], m.colors().bg)
		}
	}
	if len(lines) > m.height {
		lines = lines[:m.height]
	}
	return strings.Join(lines, "\n")
}
func (m *Model) renderToolbar() string {
	tools := m.toolbar()
	{
		items := []string{}
		if (m.height < 18 || m.bodyWidth() < 50) && len(tools) > 0 {
			index := m.toolCursor % len(tools)
			return "  " + m.button(tools[index].label, m.focus == 1, false)
		}
		for i, t := range tools {
			p := m.colors()
			label := "  " + t.label + "  "
			bg, fg := p.high, p.text
			if m.focus == 1 && m.toolCursor == i {
				label = "> " + t.label + "  "
				fg = p.primary
			}
			items = append(items, m.style(fg, bg).Bold(m.focus == 1 && m.toolCursor == i).Render(label))
		}
		return "  " + wrapItems(items, m.bodyWidth()-2)
	}
}
func (m *Model) renderPage() string {
	switch m.page {
	case 0:
		return m.renderHome()
	case 1:
		return m.renderNodes()
	case 2:
		return m.renderProfiles()
	case 3:
		return m.renderTraffic()
	case 4:
		return m.renderLogs()
	default:
		return m.renderSettings()
	}
}
func (m *Model) renderPending() string {
	text := fmt.Sprintf(m.tr("TUN 已开启，%d 秒内确认是否保留。", "TUN is enabled. Confirm within %d seconds."), m.remaining())
	return m.card(m.tr("网络变更 · 等待确认", "Network change · confirmation required"), m.style(m.colors().error, "").Bold(true).Render(text)+"\n\n"+m.tr("确认网络可用后按 Enter 保留。", "Press Enter to keep it after checking connectivity.")+"\n"+m.tr("Esc 立即恢复 · 超时自动恢复 · q 恢复后退出", "Esc restores now · timeout restores automatically · q restores and quits")+"\n\n"+m.button(m.tr("Enter 保留", "Enter Keep"), true, true)+"  "+m.button(m.tr("Esc 恢复", "Esc Restore"), false, false), m.bodyWidth())
}
func (m *Model) renderDialog() string {
	d := m.dialog
	lines := []string{}
	if d.kind == "confirm" {
		w, h := m.bodyWidth(), max(1, m.viewport.Height)
		panelWidth := min(w, 96)
		inner := max(1, panelWidth-4)
		lines = strings.Split(m.style(m.colors().text, "").Bold(true).Render(ansi.Wrap(d.title, inner, "")), "\n")
		buttons := m.button(m.tr("取消", "Cancel"), d.index == 0, false) + "  " + m.button(m.tr("确认", "Confirm"), d.index == 1, false)
		if h >= len(lines)+6 {
			lines = append(lines, "", "", buttons, "")
		} else {
			lines = []string{m.nodeEllipsis(d.title, inner), buttons}
		}
		panelHeight := min(h, len(lines)+2)
		if panelHeight < 4 {
			return strings.Join([]string{m.nodeEllipsis(d.title, w), clip(buttons, w)}, "\n")
		}
		panel := m.workspacePanel(m.tr("操作确认", "Confirmation"), lines, panelWidth, panelHeight, true, true)
		center := strings.Repeat(" ", max(0, (w-panelWidth)/2))
		for i, line := range strings.Split(panel, "\n") {
			if i == 0 {
				lines = nil
			}
			lines = append(lines, pad(center+line, w))
		}
		return strings.Repeat("\n", max(0, (h-panelHeight)/3)) + strings.Join(lines, "\n")
	}
	switch d.kind {
	case "menu":
		if len(d.items) == 0 {
			lines = append(lines, m.tr("没有可选项目。", "No items are available."))
		}
		for i, r := range d.items {
			lines = append(lines, m.menuRow(r.label, i == d.index, m.bodyWidth()-4))
		}
	case "form":
		for i, f := range d.fields {
			label := f.label
			if f.required {
				label += " *"
			}
			if f.secret {
				label += "  " + m.tr("（已遮蔽）", "(masked)")
			}
			lines = append(lines, m.dim(label))
			prefix := "  "
			if d.index == i {
				prefix = "> "
			}
			lines = append(lines, m.style(m.colors().primary, m.colors().high).Render(prefix+f.input.View()), "")
		}
	case "preview":
		for _, s := range strings.Split(d.text, "\n") {
			lines = append(lines, ansi.Wrap(s, max(8, m.bodyWidth()-4), ""))
		}
	}
	return m.card(d.title, strings.Join(lines, "\n"), m.bodyWidth())
}
func state(m *Model, o domain.Object) string {
	if o["available"] == false {
		return m.tr("不可用", "Unavailable")
	}
	if b, ok := o["enabled"].(bool); ok {
		if b {
			return m.tr("开启", "On")
		}
		return m.tr("关闭", "Off")
	}
	return m.tr("未知", "Unknown")
}
func val(o domain.Object, key string) string {
	if o[key] == nil {
		return "—"
	}
	return domain.Redact(o[key])
}
func label(v any) string {
	return strings.TrimSpace(strings.Map(func(r rune) rune {
		if r >= 0x1f1e6 && r <= 0x1f1ff {
			return -1
		}
		return r
	}, domain.Redact(v)))
}
func rate(v any) string {
	if v == nil {
		return "—"
	}
	return domain.Size(v) + "/s"
}
func delay(v any) string {
	if v == nil {
		return "—"
	}
	if domain.Num(v) <= 0 {
		return "—"
	}
	return fmt.Sprintf("%.0f ms", domain.Num(v))
}
func joinColumns(left, right string, lw, rw int) string {
	linesL, linesR := strings.Split(left, "\n"), strings.Split(right, "\n")
	lines := []string{}
	for i := 0; i < max(len(linesL), len(linesR)); i++ {
		a, b := "", ""
		if i < len(linesL) {
			a = linesL[i]
		}
		if i < len(linesR) {
			b = linesR[i]
		}
		lines = append(lines, pad(a, lw)+" "+pad(b, rw))
	}
	return strings.Join(lines, "\n")
}
