package ui

import (
	"fmt"
	"strings"

	"github.com/charmbracelet/x/ansi"
	"mihomo-tui/internal/domain"
)

func (m *Model) logWorkspaceCounts() string {
	d := domain.Obj(m.data["diagnostics"])
	counts := map[string]int{}
	for _, row := range domain.Rows(d["logs"]) {
		level := strings.ToLower(domain.Str(row["level"]))
		if level == "warn" {
			level = "warning"
		}
		counts[level]++
	}
	all := len(domain.Rows(d["logs"]))
	if raw := domain.Obj(d["log_counts"]); len(raw) > 0 {
		if raw["all"] != nil {
			all = domain.Int(raw["all"])
		}
		for _, level := range []string{"error", "warning", "info", "debug"} {
			if raw[level] != nil {
				counts[level] = domain.Int(raw[level])
			}
		}
	}
	parts := []string{}
	for _, item := range []struct {
		key string
		n   int
	}{{"all", all}, {"error", counts["error"]}, {"warning", counts["warning"]}, {"info", counts["info"]}} {
		fg, bg := m.colors().muted, ""
		if item.key == "error" {
			fg = m.colors().error
		} else if item.key == "warning" {
			fg = m.logWorkspaceWarning()
		}
		if m.logLevel == item.key {
			fg, bg = m.colors().text, m.colors().high
		}
		parts = append(parts, m.style(fg, bg).Render(fmt.Sprintf(" %s %d ", detailLogLevel(m, item.key), item.n)))
	}
	return strings.Join(parts, "  ")
}

func (m *Model) logWorkspaceWarning() string {
	mode := domain.Str(domain.Obj(m.data["settings"])["color_mode"])
	if mode == "8" || mode == "256" || mode == "none" {
		return m.colors().muted
	}
	return "#D8BB80"
}

func (m *Model) logWorkspaceSeverity(level string) string {
	level = strings.ToLower(level)
	color := m.colors().muted
	if level == "error" {
		color = m.colors().error
	} else if level == "warning" || level == "warn" {
		color = m.logWorkspaceWarning()
	}
	return m.style(color, "").Bold(level == "error" || level == "warning" || level == "warn").Render(detailLogLevel(m, level))
}

func (m *Model) logWorkspaceText(row domain.Object) string {
	if m.diagnosticView == "resources" {
		return m.workspaceValue(row["name"])
	}
	return domain.Redact(row["message"])
}

func (m *Model) logWorkspaceTime(row domain.Object, compact bool) string {
	value := row["time"]
	if row["timestamp"] != nil {
		value = row["timestamp"]
	}
	text := detailTimestamp(value)
	if compact && len(text) >= 19 && text[10] == ' ' {
		return text[11:19]
	}
	return text
}

func (m *Model) logWorkspaceSource(row domain.Object) string {
	if row["source"] != nil {
		return m.workspaceValue(row["source"])
	}
	return m.workspaceValue(row["kind"])
}

func (m *Model) logWorkspaceResourceKind(row domain.Object) string {
	switch domain.Str(row["kind"]) {
	case "proxy":
		return m.tr("代理", "Proxy")
	case "rule":
		return m.tr("规则", "Rule")
	default:
		return m.workspaceValue(row["kind"])
	}
}

func (m *Model) logWorkspaceDetail(width, height int) string {
	row := m.focused()
	inner := max(8, width-4)
	lines := []string{""}
	if row == nil {
		lines = append(lines, m.dim(m.tr("暂无可查看记录", "No record to inspect")))
	} else if m.diagnosticView == "resources" {
		lines = append(lines, m.style(m.colors().text, "").Bold(true).Render(m.workspaceValue(row["name"])), "",
			m.dim(m.tr("类型", "Type"))+"  "+m.logWorkspaceResourceKind(row),
			m.dim(m.tr("条目数", "Items"))+"  "+m.workspaceValue(row["count"]),
			m.dim(m.tr("上次更新", "Updated"))+"  "+detailTimestamp(row["updated_at"]))
		if status := domain.Str(row["status"]); status != "" {
			if status == "available" {
				status = m.tr("已读取", "Loaded")
			}
			lines = append(lines, "", m.dim(domain.Redact(status)))
		}
	} else {
		if m.diagnosticView == "logs" {
			lines = append(lines, m.style(m.colors().text, "").Bold(true).Render(m.logWorkspaceTime(row, false)), "",
				m.logWorkspaceSeverity(domain.Str(row["level"]))+"  "+m.dim(m.logWorkspaceSource(row)), "")
		}
		lines = append(lines, strings.Split(ansi.Wrap(m.logWorkspaceText(row), inner, ""), "\n")...)
	}
	return m.workspacePanel(m.tr("选中详情", "Selected detail"), lines, width, height, false, true)
}

func (m *Model) renderLogs() string {
	w, h := m.bodyWidth(), m.workspaceHeight()
	rows := m.logs()
	title := m.tr("日志记录", "Log records")
	if m.diagnosticView != "logs" {
		titles := map[string]string{"resources": m.tr("资源列表", "Resources"), "status": m.tr("状态详情", "Status"), "about": m.tr("版本与关于", "About")}
		if value := titles[m.diagnosticView]; value != "" {
			title = value
		}
	}
	if w < 85 || h < 8 {
		capacity := max(1, h-1)
		start, end := visibleNodeRange(len(rows), m.cursors[4], capacity)
		lines := []string{}
		if h > 1 {
			lines = append(lines, m.style(m.colors().primary, "").Bold(true).Render(pad(title, w)))
		}
		for i := start; i < end; i++ {
			lines = append(lines, m.workspaceRow(m.nodeEllipsis(m.logWorkspaceText(rows[i]), max(1, w-2)), i, w))
		}
		if len(rows) == 0 {
			lines = append(lines, m.dim(m.tr("暂无符合条件的记录", "No matching records")))
		}
		return strings.Join(lines[:min(len(lines), h)], "\n")
	}
	left, right := w, 0
	if w >= 150 {
		left = (w - 4) * 7 / 10
		right = w - left - 4
	}
	inner := max(8, left-4)
	lines := []string{""}
	if m.diagnosticView == "logs" {
		lines = append(lines, m.logWorkspaceCounts(), "")
		lines = append(lines, m.dim("  "+pad(m.tr("时间", "Time"), 12)+pad(m.tr("等级", "Level"), 10)+pad(m.tr("来源", "Source"), 16)+m.tr("内容", "Message")), "")
	} else if m.diagnosticView == "resources" {
		lines = append(lines, m.dim("  "+pad(m.tr("资源名称", "Resource"), max(12, inner-44))+pad(m.tr("类型", "Type"), 10)+pad(m.tr("条目数", "Items"), 8)+m.tr("上次更新", "Updated")), "")
	}
	capacity := max(1, h-2-len(lines))
	start, end := visibleNodeRange(len(rows), m.cursors[4], capacity)
	for i := start; i < end; i++ {
		row := rows[i]
		text := m.logWorkspaceText(row)
		if m.diagnosticView == "logs" {
			text = pad(m.dim(m.logWorkspaceTime(row, true)), 12) + pad(m.logWorkspaceSeverity(domain.Str(row["level"])), 10) +
				pad(m.dim(m.nodeEllipsis(m.logWorkspaceSource(row), 14)), 16) + m.nodeEllipsis(text, max(1, inner-40))
		} else if m.diagnosticView == "resources" {
			text = pad(m.nodeEllipsis(text, max(12, inner-44)), max(12, inner-44)) +
				pad(m.logWorkspaceResourceKind(row), 10) + pad(m.workspaceValue(row["count"]), 8) + detailTimestamp(row["updated_at"])
		}
		lines = append(lines, m.workspaceRow(text, i, inner))
	}
	if len(rows) == 0 {
		lines = append(lines, m.dim(m.tr("暂无符合条件的记录", "No matching records")))
	}
	list := m.workspacePanel(title, lines, left, h, m.workspaceFocused(), false)
	if right == 0 {
		return list
	}
	listLines := strings.Split(list, "\n")
	detailLines := strings.Split(m.logWorkspaceDetail(right, h), "\n")
	for i := range listLines {
		listLines[i] = " " + pad(listLines[i], left) + "  " + pad(detailLines[i], right) + " "
	}
	return strings.Join(listLines, "\n")
}
