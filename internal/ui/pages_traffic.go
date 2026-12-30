package ui

import (
	"fmt"
	"github.com/charmbracelet/x/ansi"
	"mihomo-tui/internal/domain"
	"strings"
)

func (m *Model) trafficRankLine(row domain.Object, index, inner int, selected, header bool) string {
	name, amount := label(row["name"]), domain.Size(row["total"])
	if header {
		name, amount = m.tr("名称", "Name"), m.tr("流量", "Usage")
	}
	amountWidth := min(12, max(8, inner/3))
	nameWidth := max(1, inner-amountWidth-4)
	text := pad(m.nodeEllipsis(name, nameWidth), nameWidth) + "  " + detailRight(amount, amountWidth)
	if header {
		return m.dim(pad("  "+text, inner))
	}
	if selected {
		return m.workspaceRow(text, index, inner)
	}
	return pad("  "+text, inner)
}
func (m *Model) trafficRankPanel(category [3]string, width, height int, compact bool) string {
	selected := m.rank == category[0]
	rows := domain.Rows(domain.Obj(domain.Obj(m.data["stats"])["rankings_by"])[category[0]])
	if selected {
		rows = m.rankings()
	}
	inner, capacity := max(4, width-4), max(1, height-5)
	if compact {
		inner, capacity = width, max(1, height-1)
	}
	cursor := 0
	if selected {
		cursor = m.cursors[3]
	}
	start, end := visibleNodeRange(len(rows), cursor, capacity)
	lines := []string{}
	if !compact {
		lines = append(lines, "", m.trafficRankLine(nil, 0, inner, false, true), "")
	}
	for i := start; i < end; i++ {
		lines = append(lines, m.trafficRankLine(rows[i], i, inner, selected, false))
	}
	if len(rows) == 0 {
		empty := m.tr("暂无已采集排行", "No collected ranking data")
		if selected && m.searches[3] != "" && len(domain.Rows(domain.Obj(m.data["stats"])["rankings"])) > 0 {
			empty = m.tr("没有匹配的排行", "No rankings match")
		}
		lines = append(lines, m.dim(empty))
	}
	title := m.tr(category[1], category[2])
	if compact {
		return strings.Join(append([]string{pad(m.nodeEllipsis(title, width), width)}, lines[:min(len(lines), height-1)]...), "\n")
	}
	return m.workspacePanel(title, lines, width, height, selected && m.workspaceFocused(), false)
}
func (m *Model) trafficSummary(width, height int) string {
	stats := domain.Obj(m.data["stats"])
	inner := max(4, width-4)
	value := func(zh, en string, amount any) string {
		key := m.tr(zh, en)
		return m.dim(key) + "  " + detailRight(domain.Size(amount), max(1, inner-ansi.StringWidth(key)-2))
	}
	lines := []string{"", m.style(m.colors().text, "").Bold(true).Render(m.tr("周期总量", "Period total")), m.style(m.colors().text, "").Bold(true).Render(domain.Size(stats["total"])), "", value("↓ 下载", "↓ Download", stats["download"]), value("↑ 上传", "↑ Upload", stats["upload"]), ""}
	paths := domain.Obj(stats["paths"])
	for _, path := range [][3]string{{"proxy", "代理", "Proxy"}, {"direct", "直连", "Direct"}, {"unclassified", "未分类", "Unclassified"}} {
		lines = append(lines, value(path[1], path[2], paths[path[0]]))
	}
	return m.workspacePanel(m.tr("周期用量", "Period usage"), lines, width, height, false, true)
}
func (m *Model) trafficTrend(width, height int) string {
	stats := domain.Obj(m.data["stats"])
	inner := max(8, width-4)
	lines := []string{"", m.chart(domain.Rows(stats["timeline"]), inner, max(2, min(7, height-7)), "upload", "download")}
	for _, key := range []string{"timeline_reason", "empty_reason"} {
		if reason := domain.Str(stats[key]); reason != "" {
			lines = append(lines, m.dim(m.nodeEllipsis(domain.Redact(reason), inner)))
			break
		}
	}
	note := domain.Str(stats["attribution_warning"])
	if note == "" {
		note = domain.Str(stats["coverage_note"])
	}
	if note != "" {
		lines = append(lines, m.dim(m.nodeEllipsis(domain.Redact(note), inner)))
	}
	return m.workspacePanel(m.tr("流量趋势", "Traffic trend"), strings.Split(strings.Join(lines, "\n"), "\n"), width, height, false, false)
}
func (m *Model) renderTraffic() string {
	w, h := m.bodyWidth(), m.workspaceHeight()
	stats := domain.Obj(m.data["stats"])
	period := map[string]string{"day": m.tr("日", "Day"), "week": m.tr("周", "Week"), "month": m.tr("月", "Month")}[m.period]
	coverage, gaps := "—", "—"
	if stats["coverage"] != nil {
		coverage = fmt.Sprintf("%.1f%%", domain.Num(stats["coverage"]))
	}
	if stats["gaps"] != nil {
		gaps = fmt.Sprint(len(domain.Rows(stats["gaps"])))
	}
	context := m.tr("范围 ", "Range ") + period + "  " + detailTimestamp(stats["date"]) + "  │  " + m.tr("归因覆盖 ", "Attribution ") + coverage + "  │  " + m.tr("中断 ", "Gaps ") + gaps
	categories := [][3]string{{"app", "应用排行", "Applications"}, {"domain", "域名排行", "Domains"}, {"node", "节点排行", "Nodes"}}
	if w < 120 || h < 18 {
		category := categories[0]
		for _, candidate := range categories {
			if candidate[0] == m.rank {
				category = candidate
			}
		}
		if h < 7 {
			return m.trafficRankPanel(category, w, h, true)
		}
		summary := m.tr("周期总量 ", "Period total ") + domain.Size(stats["total"]) + "  │  " + m.tr("归因覆盖 ", "Attribution ") + coverage
		return pad(m.nodeEllipsis(summary, w), w) + "\n\n" + m.trafficRankPanel(category, w, h-2, h-2 < 7)
	}
	topHeight := min(15, max(8, (h-2)/2))
	rankHeight := h - topHeight - 2
	summaryWidth := (w - 2) * 3 / 10
	trendWidth := w - summaryWidth - 2
	summary, trend := strings.Split(m.trafficSummary(summaryWidth, topHeight), "\n"), strings.Split(m.trafficTrend(trendWidth, topHeight), "\n")
	lines := []string{m.dim(pad(m.nodeEllipsis(context, w), w))}
	for i := range summary {
		lines = append(lines, pad(summary[i], summaryWidth)+"  "+pad(trend[i], trendWidth))
	}
	lines = append(lines, pad("", w))
	widths := []int{(w - 4) / 3, (w - 4) / 3, w - 4 - 2*((w-4)/3)}
	panels := make([][]string, 3)
	for i, category := range categories {
		panels[i] = strings.Split(m.trafficRankPanel(category, widths[i], rankHeight, false), "\n")
	}
	for i := 0; i < rankHeight; i++ {
		lines = append(lines, pad(panels[0][i], widths[0])+"  "+pad(panels[1][i], widths[1])+"  "+pad(panels[2][i], widths[2]))
	}
	return strings.Join(lines, "\n")
}
