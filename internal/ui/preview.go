package ui

import "mihomo-tui/internal/domain"

// Preview renders the production view without tasks or network adapters.
func Preview(snapshot domain.Object, page, width, height int) string {
	m := NewModel(nil)
	m.page = max(0, min(5, page))
	m.width = max(1, width)
	m.height = max(1, height)
	m.applySnapshot(snapshot, -1, nil)
	state := domain.Obj(snapshot["preview_navigation"])
	if m.page == 5 && domain.Bool(state["advanced"]) {
		m.advanced = true
	}
	if domain.Str(state["focus"]) == "content" {
		m.cursors[m.page] = max(0, min(domain.Int(state["cursor"]), max(0, len(m.entries())-1)))
	} else if domain.Str(state["focus"]) == "actions" {
		m.focus = 1
		m.toolCursor = max(0, min(domain.Int(state["cursor"]), len(m.toolbar())-1))
	} else if domain.Str(state["focus"]) == "navigation" {
		m.focus = 2
	}
	if m.page == 1 {
		// Offline fixtures may request a cursor state for visual verification.
		cursor := max(0, domain.Int(state["cursor"]))
		switch domain.Str(state["focus"]) {
		case "groups":
			m.focus = focusGroups
			m.groupCursor = min(cursor, max(0, len(domain.Rows(m.data["groups"]))-1))
		case "nodes":
			m.cursors[1] = min(cursor, max(0, len(m.nodes())-1))
		}
	}
	m.message = m.tr("离线界面预览", "Offline UI preview")
	m.syncViewport()
	return m.View()
}
