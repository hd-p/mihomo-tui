package ui

import (
	"fmt"
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
	"mihomo-tui/internal/domain"
)

func TestHierarchyNodePageUsesFullWidthTopNavigation(t *testing.T) {
	m := NewModel(nil)
	m.applySnapshot(fixture(), -1, nil)
	m.page, m.width, m.height = 1, 200, 42
	if m.hasSidebar() || m.bodyWidth() != 200 {
		t.Fatal("node hierarchy still loses space to peer-level page navigation")
	}
	header := ansi.Strip(m.shellTop())
	if strings.Contains(header, "1 首页") || strings.Contains(header, "测试全部") {
		t.Fatal("node header still mixes numbered page shortcuts and action buttons")
	}
}

func TestHierarchyWrappedActionsRemainVisibleInFinalView(t *testing.T) {
	for _, language := range []string{"zh", "en"} {
		for _, width := range []int{50, 65, 85} {
			t.Run(fmt.Sprintf("%s/%d", language, width), func(t *testing.T) {
				s := fixture()
				domain.Obj(s["settings"])["language"] = language
				m := NewModel(nil)
				m.applySnapshot(s, -1, nil)
				m.page, m.width, m.height, m.focus = 1, width, 24, 1
				m.toolCursor = len(m.toolbar()) - 1
				m.syncViewport()
				view := ansi.Strip(m.View())
				for _, tool := range m.toolbar() {
					if !strings.Contains(view, tool.label) {
						t.Errorf("wrapped action %q disappeared", tool.label)
					}
				}
				if !strings.Contains(view, "Esc") {
					t.Fatal("bottom guide was displaced by wrapped actions")
				}
			})
		}
	}
}

func TestHierarchyNodeActionsAndBasicHintsHaveOneLocation(t *testing.T) {
	m := NewModel(nil)
	m.applySnapshot(fixture(), -1, nil)
	m.page, m.width, m.height, m.focus = 1, 200, 42, 1
	bottom := ansi.Strip(m.shellBottom())
	for _, label := range []string{"测试延迟", "测试全部", "搜索", "排序", "更多"} {
		if !strings.Contains(bottom, label) {
			t.Errorf("missing bottom action %q", label)
		}
	}
	for _, key := range []string{"↑↓", "←→", "Enter", "Esc", "?"} {
		if strings.Count(bottom, key) != 1 {
			t.Errorf("basic key %q is missing or repeated", key)
		}
	}
	if strings.Contains(bottom, "Tab") {
		t.Fatal("supplemental navigation still crowds the basic guide")
	}
}
