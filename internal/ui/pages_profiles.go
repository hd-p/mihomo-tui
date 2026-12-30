package ui

import (
	"fmt"
	"github.com/charmbracelet/x/ansi"
	"mihomo-tui/internal/domain"
	"strings"
)

func (m *Model) profileName(row domain.Object) string {
	name := label(row["name"])
	if name == "" {
		return m.tr("未命名订阅", "Unnamed profile")
	}
	return name
}
func (m *Model) profileState(row domain.Object) string {
	if domain.Bool(row["active"]) {
		return m.style(m.colors().green, m.colors().onGreen).Render(m.tr("使用中", "In use"))
	}
	return m.dim(m.tr("未启用", "Inactive"))
}
func profileNodeCount(row domain.Object) string {
	value := row["node_count"]
	if value == nil {
		value = row["nodes"]
	}
	if value == nil {
		return "—"
	}
	return domain.Redact(value)
}
func (m *Model) profileTableLine(row domain.Object, index, inner int, header bool) string {
	name, source, count, updated, status := m.profileName(row), detailProfileSource(m, row["source"]), profileNodeCount(row), detailTimestamp(row["updated_at"]), m.profileState(row)
	if header {
		name, source, count, updated, status = m.tr("订阅名称", "Subscription"), m.tr("来源", "Source"), m.tr("节点数", "Nodes"), m.tr("上次更新", "Last updated"), m.tr("状态", "State")
	}
	stateWidth, sourceWidth, countWidth, timeWidth := 8, 12, 8, 19
	if m.tr("zh", "en") == "en" {
		sourceWidth = 16
	}
	nameWidth := max(1, inner-2-stateWidth-2)
	text := pad(m.nodeEllipsis(name, nameWidth), nameWidth) + "  " + pad(status, stateWidth)
	if inner >= 80 {
		nameWidth = max(1, inner-2-sourceWidth-countWidth-timeWidth-stateWidth-8)
		text = pad(m.nodeEllipsis(name, nameWidth), nameWidth) + "  " + pad(m.nodeEllipsis(source, sourceWidth), sourceWidth) + "  " + detailRight(count, countWidth) + "  " + pad(updated, timeWidth) + "  " + pad(status, stateWidth)
	}
	if header {
		return m.dim(pad("  "+text, inner))
	}
	return m.workspaceRow(text, index, inner)
}
func (m *Model) profileDetails(row domain.Object, width, height int) string {
	inner := max(4, width-4)
	if row == nil {
		return m.workspaceEmpty(m.tr("所选订阅", "Selected subscription"), m.tr("暂无订阅资料", "No subscription details"), width, height)
	}
	lines := []string{"", m.style(m.colors().text, "").Bold(true).Render(ansi.Wrap(m.profileName(row), inner, "")), "", m.profileState(row), ""}
	add := func(zh, en, value string) {
		key := m.tr(zh, en)
		lines = append(lines, m.dim(key)+"  "+m.nodeEllipsis(value, max(1, inner-ansi.StringWidth(key)-2)))
	}
	add("来源", "Source", detailProfileSource(m, row["source"]))
	add("节点数", "Nodes", profileNodeCount(row))
	add("上次更新", "Last updated", detailTimestamp(row["updated_at"]))
	if row["interval_seconds"] != nil {
		interval := m.tr("跟随默认", "Default interval")
		if domain.Num(row["interval_seconds"]) > 0 {
			interval = fmt.Sprintf(m.tr("%g 秒", "%g s"), domain.Num(row["interval_seconds"]))
		}
		add("自动更新", "Auto update", interval)
	}
	masked := domain.Str(row["url_masked"])
	if masked == "" && row["url"] != nil {
		masked = domain.URLMask(domain.Str(row["url"]))
	}
	if masked != "" {
		lines = append(lines, "", m.dim(m.tr("订阅链接", "Subscription URL")), ansi.Wrap(domain.Redact(masked), inner, ""))
	}
	quota := domain.Obj(row["subscription_info"])
	if len(quota) == 0 {
		quota = domain.Obj(row["quota"])
	}
	if len(quota) > 0 {
		lines = append(lines, "")
		add("套餐用量", "Plan usage", domain.Size(quota["used"])+" / "+domain.Size(quota["total"]))
		if quota["expires_at"] != nil {
			add("套餐到期", "Plan expires", detailTimestamp(quota["expires_at"]))
		}
	}
	if errorText := domain.Str(row["last_error"]); errorText != "" {
		lines = append(lines, "", m.style(m.colors().error, "").Render(ansi.Wrap(domain.Redact(errorText), inner, "")))
	}
	return m.workspacePanel(m.tr("所选订阅", "Selected subscription"), strings.Split(strings.Join(lines, "\n"), "\n"), width, height, false, true)
}
func (m *Model) renderProfiles() string {
	w, h, rows := m.bodyWidth(), m.workspaceHeight(), m.profiles()
	listWidth, detailsWidth := w, 0
	if w >= 120 && h >= 9 {
		listWidth = (w - 2) * 3 / 5
		detailsWidth = w - listWidth - 2
	}
	inner := max(4, listWidth-4)
	compact := h < 7
	capacity := max(1, min(22, h-5))
	if compact {
		inner, capacity = w, max(1, h-1)
	}
	start, end := visibleNodeRange(len(rows), m.cursors[2], capacity)
	lines := []string{}
	if !compact {
		lines = append(lines, "", m.profileTableLine(nil, 0, inner, true), "")
	}
	for i := start; i < end; i++ {
		lines = append(lines, m.profileTableLine(rows[i], i, inner, false))
	}
	if len(rows) == 0 {
		empty := m.tr("尚未保存订阅", "No saved subscriptions")
		if len(domain.Rows(m.data["profiles"])) > 0 {
			empty = m.tr("没有匹配的订阅", "No subscriptions match")
		}
		lines = append(lines, m.dim(empty))
	}
	title := fmt.Sprintf(m.tr("已保存的订阅 · %d", "Saved subscriptions · %d"), len(rows))
	if m.searches[2] != "" {
		title = fmt.Sprintf(m.tr("已保存的订阅 · 匹配%d/%d", "Saved subscriptions · %d/%d matched"), len(rows), len(domain.Rows(m.data["profiles"])))
	}
	if compact {
		return strings.Join(append([]string{pad(m.nodeEllipsis(title, w), w)}, lines[:min(len(lines), h-1)]...), "\n")
	}
	list := m.workspacePanel(title, lines, listWidth, h, m.workspaceFocused(), false)
	if detailsWidth == 0 {
		return list
	}
	details := m.profileDetails(m.focused(), detailsWidth, h)
	a, b := strings.Split(list, "\n"), strings.Split(details, "\n")
	for i := range a {
		a[i] = pad(a[i], listWidth) + "  " + pad(b[i], detailsWidth)
	}
	return strings.Join(a, "\n")
}
