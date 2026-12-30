package ui

import (
	"strings"

	"mihomo-tui/internal/domain"
)

func (m *Model) workspacePanel(title string, content []string, width, height int, active, surface bool) string {
	return m.nodePanel(title, content, width, height, active, surface)
}

func (m *Model) workspaceHeight() int { return max(1, m.viewport.Height) }

func (m *Model) workspaceRow(text string, index, width int) string {
	return m.row(text, index, width)
}

func (m *Model) workspaceEmpty(title, message string, width, height int) string {
	return m.workspacePanel(title, strings.Split(m.dim(message), "\n"), width, height, false, false)
}

func (m *Model) workspaceFocused() bool {
	return m.focus == 0 && m.dialog == nil && !m.pending()
}

func (m *Model) workspaceValue(value any) string {
	if value == nil || domain.Str(value) == "" {
		return "—"
	}
	return domain.Redact(value)
}

func (m *Model) workspaceOrder() []int {
	if m.page == 0 {
		return []int{7, 9, 0, 1, 2, 10, 3, 4, 5, 8, 6}
	}
	if m.page == 5 {
		order := []int{0, 1, 2, 3, 7, 4, 5, 6}
		for index := len(basicSettings); index < len(m.settingRows()); index++ {
			order = append(order, index)
		}
		return order
	}
	order := []int{}
	for index := range m.entries() {
		order = append(order, index)
	}
	return order
}

func (m *Model) workspacePosition() (int, int) {
	order := m.workspaceOrder()
	for position, index := range order {
		if index == m.cursors[m.page] {
			return position, len(order)
		}
	}
	return 0, len(order)
}
