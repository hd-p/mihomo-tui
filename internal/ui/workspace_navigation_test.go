package ui

import (
	"fmt"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
)

func TestWorkspaceBasicRegionsAndEscapeKeepTheCurrentPage(t *testing.T) {
	for _, page := range []int{0, 2, 3, 4, 5} {
		t.Run(fmt.Sprint(page), func(t *testing.T) {
			b := &fakeBackend{data: fixture()}
			m := NewModel(b)
			m.applySnapshot(b.data, -1, nil)
			m.page, m.width, m.height, m.focus = page, 200, 42, 0
			finish(m, special(m, tea.KeyRight))
			if m.focus != 1 || m.page != page || len(b.actions) != 0 {
				t.Fatal("right did not reach page actions without changing state")
			}
			finish(m, special(m, tea.KeyUp))
			if m.focus != 0 {
				t.Fatal("up did not return to content")
			}
			finish(m, special(m, tea.KeyEsc))
			if m.focus != 2 || m.page != page || m.dialog != nil {
				t.Fatal("Escape changed page instead of returning to its navigation")
			}
			finish(m, special(m, tea.KeyEsc))
			if m.dialog == nil || m.dialog.kind != "confirm" || m.quitting {
				t.Fatal("outer Escape did not show the exit choice")
			}
			finish(m, special(m, tea.KeyEnter))
			if m.dialog != nil || m.quitting || len(b.actions) != 0 {
				t.Fatal("default exit choice is not cancellation")
			}
			finish(m, special(m, tea.KeyDown))
			if m.focus != 0 {
				t.Fatal("navigation Down did not reenter page content")
			}
		})
	}
}

func TestWorkspaceNestedFormEscapeReturnsToItsMenu(t *testing.T) {
	m := NewModel(&fakeBackend{data: fixture()})
	m.applySnapshot(fixture(), -1, nil)
	m.page, m.width, m.height = 2, 200, 42
	m.dispatch("profiles.more", nil)
	parent := m.dialog
	finish(m, special(m, tea.KeyEnter))
	if m.dialog == nil || m.dialog.kind != "form" {
		t.Fatal("first subscription menu action did not open import form")
	}
	finish(m, special(m, tea.KeyEsc))
	if m.dialog != parent || m.dialog.kind != "menu" {
		t.Fatal("Escape discarded the opening menu")
	}
	finish(m, special(m, tea.KeyEsc))
	if m.dialog != nil {
		t.Fatal("second Escape did not return to the page")
	}
}

func TestWorkspaceDestructiveConfirmationStartsAtCancel(t *testing.T) {
	b := &fakeBackend{data: fixture()}
	m := NewModel(b)
	m.applySnapshot(b.data, -1, nil)
	m.width, m.height = 200, 42
	m.dispatch("stats.clear", nil)
	finish(m, special(m, tea.KeyEnter))
	if len(b.actions) != 0 || m.dialog != nil {
		t.Fatal("default confirmation executed a destructive action")
	}
	m.dispatch("stats.clear", nil)
	finish(m, special(m, tea.KeyRight))
	finish(m, special(m, tea.KeyEnter))
	if len(b.actions) != 1 || b.actions[0] != "stats.clear" {
		t.Fatal("selected confirm did not execute exactly once")
	}
}

func TestWorkspaceSixPagesHaveOneActionStripAndBasicGuide(t *testing.T) {
	for page := 0; page < 6; page++ {
		m := NewModel(nil)
		m.applySnapshot(fixture(), -1, nil)
		m.page, m.width, m.height = page, 200, 42
		header, bottom := ansi.Strip(m.shellTop()), ansi.Strip(m.shellBottom())
		if m.hasSidebar() || m.bodyWidth() != 200 {
			t.Fatalf("page %d kept old side navigation", page)
		}
		for _, tool := range m.toolbar() {
			if strings.Contains(header, tool.label) || !strings.Contains(bottom, tool.label) {
				t.Errorf("page %d action %q does not have one bottom location", page, tool.label)
			}
		}
		for _, key := range []string{"↑↓", "←→", "Enter", "Esc", "?"} {
			if strings.Count(bottom, key) != 1 {
				t.Errorf("page %d guide key %q is repeated or missing", page, key)
			}
		}
	}
}

func TestWorkspaceHomeAndSettingsMoveInTheirVisibleOrder(t *testing.T) {
	for page, want := range map[int][]int{0: {7, 9, 0, 1, 2, 10, 3, 4, 5, 8, 6}, 5: {0, 1, 2, 3, 7, 4, 5, 6}} {
		m := NewModel(&fakeBackend{data: fixture()})
		m.applySnapshot(fixture(), -1, nil)
		m.page, m.width, m.height, m.focus = page, 200, 42, 0
		finish(m, special(m, tea.KeyHome))
		for position, index := range want {
			if m.cursors[page] != index || m.focus != 0 {
				t.Fatalf("page %d position %d cursor %d, want %d", page, position, m.cursors[page], index)
			}
			if position < len(want)-1 {
				finish(m, special(m, tea.KeyDown))
			}
		}
		finish(m, special(m, tea.KeyDown))
		if m.focus != 1 {
			t.Fatal("final visible item did not lead to the action strip")
		}
	}
}

func TestWorkspaceSettingsCompactOrderMatchesItsGroupedLayout(t *testing.T) {
	for _, width := range []int{80, 120} {
		m := NewModel(nil)
		m.applySnapshot(fixture(), -1, nil)
		m.page, m.width, m.height = 5, width, 24
		m.viewport.Height = 14
		body := ansi.Strip(m.renderSettings())
		boot := strings.Index(body, "核心开机启动")
		sample := strings.Index(body, "采样间隔")
		if boot < 0 || sample < 0 || boot > sample {
			t.Fatalf("settings at %d columns moved its last basic control below statistics", width)
		}
	}
}
