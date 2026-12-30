package ui

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/charmbracelet/x/ansi"
	"mihomo-tui/internal/domain"
)

var resetSurface = regexp.MustCompile("\x1b\\[(?:0)?m")

// Nested spans reset terminal colors. Restore the surrounding surface after
// their resets so a user's terminal background cannot cut holes in the UI.
func (m *Model) paintSurface(s, bg string) string {
	probe := m.style(m.colors().text, bg).Render("\x00")
	prefix, _, _ := strings.Cut(probe, "\x00")
	if prefix == "" {
		return s
	}
	return prefix + resetSurface.ReplaceAllStringFunc(s, func(reset string) string { return reset + prefix }) + "\x1b[0m"
}

func (m *Model) hasSidebar() bool { return false }
func (m *Model) bodyWidth() int   { return m.width }

func (m *Model) pageName(i int, compact bool) string {
	zh := []string{"首页", "节点选择", "订阅管理", "流量查看", "日志", "设置"}
	en := []string{"Home", "Nodes", "Subscriptions", "Traffic", "Logs", "Settings"}
	if compact {
		zh = []string{"首页", "节点", "订阅", "流量", "日志", "设置"}
		en[2] = "Subs"
	}
	return m.tr(zh[i], en[i])
}

func (m *Model) pageIcon(i int) string {
	if m.ascii() {
		return []string{"H", "N", "S", "T", "L", "C"}[i]
	}
	return []string{"◆", "◇", "≡", "↗", "!", "⚙"}[i]
}

func (m *Model) header() string          { return m.workspaceHeader() }
func (m *Model) hierarchyHeader() string { return m.workspaceHeader() }

func (m *Model) workspaceHeader() string {
	p, w := m.colors(), m.bodyWidth()
	core := domain.Obj(m.data["core"])
	status, color := m.tr("读取中", "Loading"), p.muted
	if active, known := core["active"].(bool); known {
		if active {
			status, color = m.tr("● 运行中", "● Running"), p.green
		} else {
			status = m.tr("○ 已停止", "○ Stopped")
		}
	}
	right := m.style(color, p.low).Render(status + "  ")
	title := "  MIHOMO / " + m.pageName(m.page, w < 65)
	if m.page == 0 {
		mark := "◎ "
		if m.ascii() {
			mark = "o "
		}
		title = " " + m.style(p.primary, "").Bold(true).Render(mark+"MIHOMO") + m.style(p.muted, "").Render("  /  ") + m.style(p.text, "").Bold(true).Render(m.pageName(m.page, w < 65))
	}
	first := m.paintSurface(m.style(p.text, p.low).Bold(true).Render(pad(title, max(1, w-ansi.StringWidth(right))))+right, p.low)
	tabs := []string{}
	for page := 0; page < 6; page++ {
		name := m.pageName(page, w < 80)
		if page == m.page {
			if m.focus == 2 && m.dialog == nil && !m.pending() {
				name = "> " + name
			}
			tabs = append(tabs, m.style(p.onPrimary, p.primary).Bold(true).Render(" "+name+" "))
		} else {
			tabs = append(tabs, m.dim(" "+name+" "))
		}
	}
	return first + "\n" + wrapItems(tabs, w) + "\n" + m.dim(pad(" "+m.workspaceContext(), w)) + "\n"
}

func (m *Model) workspaceContext() string {
	mode := domain.Str(m.data["mode"])
	if m.tr("zh", "en") == "zh" {
		switch mode {
		case "global":
			mode = "全局"
		case "rule":
			mode = "规则"
		case "direct":
			mode = "直连"
		}
	}
	group := label(m.currentGroup()["name"])
	if group == "" {
		group = m.tr("暂无", "None")
	}
	switch m.page {
	case 0:
		selected := homeMapNodeLabel(domain.Str(m.data["selected"]))
		if selected == "" {
			selected = m.tr("暂无", "None")
		}
		p := m.colors()
		pair := func(caption, value string) string {
			return m.dim(caption+"  ") + m.style(p.text, "").Bold(true).Render(value)
		}
		separator := m.style(p.border, "").Render("   │   ")
		modePart := pair(m.tr("模式", "Mode"), mode)
		suffix := ""
		if m.width >= 110 {
			suffix = separator + pair(m.tr("节点", "Nodes"), fmt.Sprint(len(m.homeMapNodes()))) + separator + pair(m.tr("下载", "Down"), rate(domain.Obj(m.data["realtime"])["download"]))
		}
		nodeWidth := max(8, m.width-ansi.StringWidth(modePart)-ansi.StringWidth(separator)-ansi.StringWidth(m.tr("使用中  ", "In use  "))-ansi.StringWidth(suffix)-2)
		return modePart + separator + pair(m.tr("使用中", "In use"), m.nodeEllipsis(selected, nodeWidth)) + suffix
	case 1:
		context := m.tr("查看 ", "Viewing ") + group + "  │  " + m.tr("模式 ", "Mode ") + mode + "  │  " + m.tr("节点 ", "Nodes ") + fmt.Sprint(len(m.nodes()))
		if m.width < 65 {
			context = m.tr("查看 ", "Viewing ") + group + "  " + mode
		}
		return context
	case 2:
		active := m.tr("暂无", "None")
		for _, profile := range domain.Rows(m.data["profiles"]) {
			if domain.Bool(profile["active"]) {
				active = label(profile["name"])
				break
			}
		}
		return fmt.Sprintf(m.tr("已保存 %d  │  使用中 %s", "Saved %d  │  Active %s"), len(domain.Rows(m.data["profiles"])), active)
	case 3:
		stats := domain.Obj(m.data["stats"])
		period := map[string]string{"day": m.tr("日", "Day"), "week": m.tr("周", "Week"), "month": m.tr("月", "Month")}[m.period]
		coverage := "—"
		if stats["coverage"] != nil {
			coverage = fmt.Sprintf("%.1f%%", domain.Num(stats["coverage"]))
		}
		return m.tr("范围 ", "Range ") + period + "  │  " + m.workspaceValue(stats["date"]) + "  │  " + m.tr("覆盖率 ", "Coverage ") + coverage
	case 4:
		following := m.tr("开启", "On")
		if !m.follow {
			following = m.tr("暂停", "Paused")
		}
		return fmt.Sprintf(m.tr("记录 %d  │  等级 %s  │  跟随 %s", "Records %d  │  Level %s  │  Follow %s"), len(m.logs()), detailLogLevel(m, m.logLevel), following)
	default:
		cfg := domain.Obj(m.data["settings"])
		return m.tr("主题 ", "Theme ") + detailSettingValue(m, cfg, "theme") + "  │  " + detailSettingValue(m, cfg, "language") + "  │  v" + domain.Version
	}
}

func (m *Model) contextualHint() string {
	if m.page == 0 {
		switch m.cursors[0] {
		case 1:
			return m.tr("系统代理用于桌面应用；Enter 开启或关闭", "System proxy covers desktop apps; Enter toggles")
		case 2:
			return m.tr("TUN 接管应用流量；开启后需要确认网络正常", "TUN captures app traffic; confirm connectivity after enabling")
		case 3:
			return m.tr("规则模式：按订阅规则自动选择代理或直连", "Rule mode follows your profile's routing rules")
		case 4:
			return m.tr("全局模式：请求交给全局策略组处理", "Global mode routes requests through the GLOBAL group")
		case 5:
			return m.tr("直连模式：请求直接连接目标地址", "Direct mode connects straight to destinations")
		}
	}
	return m.tr("↑↓ 选择  Enter 执行  Tab 切区  ? 帮助  q 退出", "↑↓ select  Enter run  Tab region  ? help  q quit")
}
