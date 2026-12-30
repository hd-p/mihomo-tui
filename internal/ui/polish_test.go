package ui

import (
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
	"mihomo-tui/internal/domain"
)

func TestWorkbenchResizeKeepsFocusAndTerminalBounds(t *testing.T) {
	s := fixture()
	rows := []domain.Object{}
	for i := 0; i < 46; i++ {
		rows = append(rows, domain.Object{"name": strings.Repeat("长节点名称", 15), "type": "VLESS", "delay": 20})
	}
	s["nodes"] = rows
	m := NewModel(&fakeBackend{})
	m.applySnapshot(s, -1, nil)
	m.page, m.cursors[1] = 1, 45
	for _, size := range [][2]int{{120, 36}, {109, 24}, {110, 24}, {160, 21}, {80, 24}, {60, 15}, {36, 12}, {120, 36}} {
		m.Update(tea.WindowSizeMsg{Width: size[0], Height: size[1]})
		v := m.View()
		if !strings.Contains(ansi.Strip(v), "> ") || m.cursors[1] != 45 {
			t.Fatalf("focus lost at %v", size)
		}
		if m.viewport.Width != m.bodyWidth() {
			t.Fatalf("viewport width differs at %v", size)
		}
		if lines := strings.Split(v, "\n"); len(lines) > size[1] {
			t.Fatalf("height overflow at %v", size)
		} else {
			for _, line := range lines {
				if ansi.StringWidth(line) != size[0] {
					t.Fatalf("width mismatch at %v: %d", size, ansi.StringWidth(line))
				}
			}
		}
		wantSidebar := false
		if m.hasSidebar() != wantSidebar {
			t.Fatalf("wrong navigation layout at %v", size)
		}
	}
}

func TestNodeFocusUsesOneStableRow(t *testing.T) {
	s := fixture()
	s["nodes"] = []domain.Object{{"name": "Alpha", "type": "VLESS", "delay": 20}, {"name": "Beta", "type": "VMESS", "delay": 50}}
	m := NewModel(&fakeBackend{})
	m.applySnapshot(s, -1, nil)
	m.page, m.width, m.height = 1, 120, 36
	first := ansi.Strip(m.renderNodes())
	m.cursors[1] = 1
	second := ansi.Strip(m.renderNodes())
	if len(strings.Split(first, "\n")) != len(strings.Split(second, "\n")) {
		t.Fatal("focus changed list height")
	}
	if strings.Contains(second, "┌") || strings.Contains(second, "└") {
		t.Fatal("selected node still has a nested frame")
	}
	if !strings.Contains(first, "> Alpha") || !strings.Contains(second, "> Beta") {
		t.Fatal("focus marker did not follow selection")
	}
}

func TestTopNavigationShowsAllSixPagesInWideAndShortWindows(t *testing.T) {
	m := NewModel(&fakeBackend{})
	m.applySnapshot(fixture(), -1, nil)
	m.Update(tea.WindowSizeMsg{Width: 110, Height: 22})
	view := ansi.Strip(m.View())
	if m.hasSidebar() {
		t.Fatal("wide page retained old side navigation")
	}
	for i := 0; i < 6; i++ {
		if !strings.Contains(view, m.pageName(i, true)) {
			t.Fatal("missing top navigation page", i)
		}
	}
	m.Update(tea.WindowSizeMsg{Width: 110, Height: 12})
	if m.hasSidebar() || m.bodyWidth() != 110 {
		t.Fatal("short window kept tall navigation")
	}
}

func TestNavigationFocusYieldsToDialogAndToolbarStaysVisible(t *testing.T) {
	m := NewModel(&fakeBackend{})
	m.applySnapshot(fixture(), -1, nil)
	m.width, m.height, m.focus = 80, 24, 2
	if !strings.Contains(ansi.Strip(m.shellTop()), "> ") {
		t.Fatal("navigation focus is not visible")
	}
	m.preview("Help", "Help contents")
	if strings.Contains(ansi.Strip(m.shellTop()), "> ") {
		t.Fatal("navigation still claims dialog input")
	}
	m.dialog = nil
	s := fixture()
	rows := []domain.Object{}
	for i := 0; i < 60; i++ {
		rows = append(rows, domain.Object{"name": "A long node list", "type": "VLESS"})
	}
	s["nodes"] = rows
	m.applySnapshot(s, -1, nil)
	m.page, m.focus, m.cursors[1] = 1, 0, 45
	m.syncViewport()
	offset := m.viewport.YOffset
	start, end := m.nodeVisibleRange()
	if start == 0 || end <= m.cursors[1] || offset != 0 {
		t.Fatal("child list did not scroll independently of the parent", start, end, offset)
	}
	m.focus = 1
	m.syncViewport()
	if !strings.Contains(ansi.Strip(m.View()), "> "+m.toolbar()[0].label) {
		t.Fatal("focused toolbar is hidden below list")
	}
	if m.viewport.YOffset != offset {
		t.Fatal("toolbar focus moved the list")
	}
}
