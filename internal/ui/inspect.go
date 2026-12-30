package ui

import "mihomo-tui/internal/domain"

// Inspect returns UI navigation state without input values or credentials.
func (m *Model) Inspect() domain.Object {
	state := domain.Object{"cols": m.width, "rows": m.height, "page": m.page, "focus": m.focus, "cursors": m.cursors, "busy": m.busy, "pending": m.pending(), "quitting": m.quitting}
	state["tool_cursor"] = m.toolCursor
	state["advanced"] = m.advanced
	if m.page == 0 && m.width >= 110 && m.workspaceHeight() >= 18 {
		rw := min(43, max(37, m.width/5))
		_, visible := m.homeSingleMap(m.width-rw-7, m.workspaceHeight()-2)
		state["map_visible_nodes"] = visible
	}
	state["period"], state["rank"] = m.period, m.rank
	state["following"], state["log_level"] = m.follow, m.logLevel
	state["group"] = m.group
	state["group_cursor"] = m.groupCursor
	if groups := domain.Rows(m.data["groups"]); len(groups) > 0 {
		state["group_focus_name"] = domain.Redact(groups[min(m.groupCursor, len(groups)-1)]["name"])
	}
	if m.dialog != nil {
		state["dialog"] = domain.Object{"kind": m.dialog.kind, "index": m.dialog.index}
	} else {
		state["dialog"] = domain.Object{}
	}
	return state
}

// Finish safely closes a model after an interrupted embedding program.
func (m *Model) Finish() { m.safeClose() }
