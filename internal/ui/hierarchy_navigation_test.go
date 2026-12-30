package ui

import (
	"context"
	"fmt"
	"strings"
	"testing"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
	"mihomo-tui/internal/domain"
)

// The real snapshot follows the requested viewing group. The shared fake
// backend intentionally ignores that context, so keep that behavior local here.
type hierarchyBackend struct{ fakeBackend }

func (b *hierarchyBackend) Snapshot(ctx context.Context, page int, c domain.Object) (domain.Object, error) {
	s, err := b.fakeBackend.Snapshot(ctx, page, c)
	if err == nil && domain.Str(c["group"]) != "" {
		s["group"] = c["group"]
	}
	return s, err
}

func hierarchyFixture() domain.Object {
	s := fixture()
	s["group"] = "GLOBAL"
	s["groups"] = []domain.Object{
		{"name": "GLOBAL", "now": "Node A", "manual": true, "all": []string{"Node A", "Node B"}},
		{"name": "PROXY", "now": "Node B", "manual": true, "all": []string{"Node B", "Node C"}},
	}
	s["nodes"] = []domain.Object{
		{"name": "Node A", "type": "Trojan", "delay": 38},
		{"name": "Node B", "type": "VLESS", "delay": 58},
		{"name": "Node C", "type": "Trojan", "delay": 61},
	}
	return s
}

func hierarchyModel(s domain.Object) (*Model, *hierarchyBackend) {
	b := &hierarchyBackend{fakeBackend: fakeBackend{data: s}}
	m := NewModel(b)
	m.page, m.width, m.height = 1, 200, 42
	m.applySnapshot(s, -1, nil)
	m.syncViewport()
	return m, b
}

func hierarchyKey(m *Model, k tea.KeyType) { finish(m, special(m, k)) }

func groupFocusName(m *Model) string { return domain.Str(m.Inspect()["group_focus_name"]) }

func TestHierarchyGroupCursorDoesNotApplyView(t *testing.T) {
	m, b := hierarchyModel(hierarchyFixture())
	hierarchyKey(m, tea.KeyLeft)
	if m.group != "GLOBAL" {
		t.Fatalf("left changed the viewed group before confirmation: %q", m.group)
	}
	if m.focus != 3 || groupFocusName(m) != "GLOBAL" {
		t.Fatalf("left did not enter the parent group cursor: %v", m.Inspect())
	}
	hierarchyKey(m, tea.KeyDown)
	if groupFocusName(m) != "PROXY" || m.group != "GLOBAL" || m.cursors[1] != 0 {
		t.Fatalf("parent movement changed the child view or node cursor: %v group=%s", m.Inspect(), m.group)
	}
	if len(b.actions) != 0 {
		t.Fatalf("parent movement changed network state: %v", b.actions)
	}
}

func TestHierarchyParentEnterOnlyChangesViewingGroup(t *testing.T) {
	m, b := hierarchyModel(hierarchyFixture())
	hierarchyKey(m, tea.KeyLeft)
	hierarchyKey(m, tea.KeyDown)
	hierarchyKey(m, tea.KeyEnter)
	if m.group != "PROXY" || domain.Str(m.currentGroup()["name"]) != "PROXY" {
		t.Fatalf("Enter did not confirm the parent viewing group: %q", m.group)
	}
	if len(b.actions) != 0 {
		t.Fatalf("viewing a group performed a node or network action: %v", b.actions)
	}
	rows := m.nodes()
	if len(rows) != 2 || domain.Str(rows[0]["name"]) != "Node B" {
		t.Fatalf("child list is not scoped to the confirmed parent: %v", rows)
	}
}

func TestHierarchyRightReturnsToOriginalChildView(t *testing.T) {
	m, b := hierarchyModel(hierarchyFixture())
	hierarchyKey(m, tea.KeyLeft)
	hierarchyKey(m, tea.KeyDown)
	hierarchyKey(m, tea.KeyRight)
	if m.focus != 0 || m.group != "GLOBAL" || len(b.actions) != 0 {
		t.Fatalf("right applied the preview or failed to return to nodes: %v group=%s actions=%v", m.Inspect(), m.group, b.actions)
	}
	hierarchyKey(m, tea.KeyEnter)
	if len(b.actions) != 1 || b.actions[0] != "node.select" ||
		domain.Str(b.payloads[0]["group"]) != "GLOBAL" || domain.Str(b.payloads[0]["name"]) != "Node A" {
		t.Fatalf("child activation did not use the confirmed group and focused node: %v %v", b.actions, b.payloads)
	}
}

func TestHierarchyEscapeWalksParentsBeforeExitConfirmation(t *testing.T) {
	m, b := hierarchyModel(hierarchyFixture())
	hierarchyKey(m, tea.KeyEsc)
	if m.page != 1 || m.focus != 3 || m.dialog != nil {
		t.Fatalf("node Escape must return to its strategy-group parent: %v", m.Inspect())
	}
	hierarchyKey(m, tea.KeyEsc)
	if m.page != 1 || m.focus != 2 || m.dialog != nil {
		t.Fatalf("parent Escape must return to page navigation: %v", m.Inspect())
	}
	hierarchyKey(m, tea.KeyEsc)
	if m.dialog == nil || m.dialog.kind != "confirm" || m.quitting || m.exitRequested {
		t.Fatalf("outer Escape must request exit confirmation: %v", m.Inspect())
	}
	hierarchyKey(m, tea.KeyEsc)
	if m.dialog != nil || m.quitting || m.page != 1 || m.focus != 2 || len(b.actions) != 0 {
		t.Fatalf("cancelling exit did not preserve the navigation and network state: %v actions=%v", m.Inspect(), b.actions)
	}
	hierarchyKey(m, tea.KeyEsc)
	hierarchyKey(m, tea.KeyRight)
	hierarchyKey(m, tea.KeyEnter)
	if !m.quitting || len(b.actions) != 0 {
		t.Fatalf("confirmed UI exit did not finish safely: %v actions=%v", m.Inspect(), b.actions)
	}
}

func TestHierarchyQRetainsCompatibleSafeExit(t *testing.T) {
	m, b := hierarchyModel(hierarchyFixture())
	hierarchyKey(m, tea.KeyLeft)
	finish(m, key(m, "q"))
	if !m.quitting || len(b.actions) != 0 {
		t.Fatalf("q did not safely close the UI: %v actions=%v", m.Inspect(), b.actions)
	}
}

func TestHierarchyRefreshAndResizeKeepParentCursorName(t *testing.T) {
	m, _ := hierarchyModel(hierarchyFixture())
	hierarchyKey(m, tea.KeyLeft)
	hierarchyKey(m, tea.KeyDown)
	if groupFocusName(m) != "PROXY" {
		t.Fatalf("fixture did not focus the second parent: %v", m.Inspect())
	}
	m.Update(tea.WindowSizeMsg{Width: 60, Height: 15})
	s := hierarchyFixture()
	groups := domain.Rows(s["groups"])
	s["groups"] = []domain.Object{groups[1], groups[0]}
	m.applySnapshot(s, 1, m.context())
	m.syncViewport()
	if m.focus != 3 || m.group != "GLOBAL" || groupFocusName(m) != "PROXY" {
		t.Fatalf("refresh/resize moved parent focus or followed it into another group: %v group=%s", m.Inspect(), m.group)
	}
}

func TestHierarchyManyGroupsKeepLastParentVisible(t *testing.T) {
	s := hierarchyFixture()
	groups := make([]domain.Object, 36)
	for i := range groups {
		groups[i] = domain.Object{"name": fmt.Sprintf("策略组 %02d", i), "now": "Node A", "manual": true, "all": []string{"Node A"}}
	}
	s["groups"], s["group"] = groups, "策略组 00"
	m, b := hierarchyModel(s)
	hierarchyKey(m, tea.KeyLeft)
	hierarchyKey(m, tea.KeyEnd)
	if groupFocusName(m) != "策略组 35" || m.group != "策略组 00" || len(b.actions) != 0 {
		t.Fatalf("End changed the view instead of the parent cursor: %v group=%s", m.Inspect(), m.group)
	}
	for _, size := range [][2]int{{200, 42}, {60, 15}, {200, 42}} {
		m.Update(tea.WindowSizeMsg{Width: size[0], Height: size[1]})
		view := m.View()
		if m.focus != 3 || !strings.Contains(ansi.Strip(view), "策略组 35") {
			t.Fatalf("last parent not visible after resizing to %v: %v", size, m.Inspect())
		}
		lines := strings.Split(view, "\n")
		if len(lines) > size[1] {
			t.Fatalf("view exceeds terminal height at %v", size)
		}
		for _, line := range lines {
			if ansi.StringWidth(line) != size[0] {
				t.Fatalf("view width differs from terminal at %v: %d", size, ansi.StringWidth(line))
			}
		}
	}
}

func TestHierarchyAutomaticGroupCanBeViewedButNotManuallySelected(t *testing.T) {
	s := hierarchyFixture()
	domain.Rows(s["groups"])[1]["manual"] = false
	m, b := hierarchyModel(s)
	hierarchyKey(m, tea.KeyLeft)
	hierarchyKey(m, tea.KeyDown)
	hierarchyKey(m, tea.KeyEnter)
	if m.group != "PROXY" {
		t.Fatalf("automatic group could not be viewed: %s", m.group)
	}
	if m.focus == 3 {
		hierarchyKey(m, tea.KeyRight)
	}
	hierarchyKey(m, tea.KeyEnter)
	if len(b.actions) != 0 || !strings.Contains(m.message, "自动") {
		t.Fatalf("manual activation was not rejected for automatic group: %v message=%q", b.actions, m.message)
	}
}

func TestHierarchyEmptyGroupsNavigateWithoutNetworkActions(t *testing.T) {
	s := hierarchyFixture()
	s["groups"], s["nodes"], s["group"] = []domain.Object{}, []domain.Object{}, ""
	m, b := hierarchyModel(s)
	for _, k := range []tea.KeyType{tea.KeyLeft, tea.KeyUp, tea.KeyDown, tea.KeyEnd, tea.KeyEnter, tea.KeyRight} {
		hierarchyKey(m, k)
	}
	if m.group != "" || len(b.actions) != 0 || m.quitting {
		t.Fatalf("empty parent navigation changed state: %v group=%q actions=%v", m.Inspect(), m.group, b.actions)
	}
}

func TestHierarchyInputAndMenuKeysDoNotReachParentCursor(t *testing.T) {
	t.Run("search input", func(t *testing.T) {
		m, b := hierarchyModel(hierarchyFixture())
		hierarchyKey(m, tea.KeyLeft)
		before := groupFocusName(m)
		m.dispatch("search", nil)
		if m.dialog == nil || m.dialog.kind != "form" {
			t.Fatal("search form missing")
		}
		key(m, "q1")
		hierarchyKey(m, tea.KeyLeft)
		hierarchyKey(m, tea.KeyDown)
		if m.focus != 3 || groupFocusName(m) != before || m.group != "GLOBAL" || m.quitting || len(b.actions) != 0 {
			t.Fatalf("form input escaped into parent navigation: %v group=%s", m.Inspect(), m.group)
		}
		hierarchyKey(m, tea.KeyEsc)
		if m.dialog != nil || m.focus != 3 {
			t.Fatalf("form Escape bubbled into parent navigation: %v", m.Inspect())
		}
	})
	t.Run("group menu", func(t *testing.T) {
		m, b := hierarchyModel(hierarchyFixture())
		hierarchyKey(m, tea.KeyLeft)
		before := groupFocusName(m)
		m.dispatch("nodes.group", nil)
		hierarchyKey(m, tea.KeyDown)
		if m.dialog == nil || m.dialog.index != 1 || m.focus != 3 || groupFocusName(m) != before || m.group != "GLOBAL" {
			t.Fatalf("menu movement reached the parent cursor: %v", m.Inspect())
		}
		hierarchyKey(m, tea.KeyEsc)
		if m.dialog != nil || m.focus != 3 || len(b.actions) != 0 {
			t.Fatalf("menu Escape bubbled into navigation: %v actions=%v", m.Inspect(), b.actions)
		}
	})
}

func TestHierarchyPendingTUNKeysTakePriorityOverParentNavigation(t *testing.T) {
	for _, action := range []struct {
		name string
		key  tea.KeyType
		want string
	}{{"confirm", tea.KeyEnter, "tun.confirm"}, {"rollback", tea.KeyEsc, "tun.rollback"}} {
		t.Run(action.name, func(t *testing.T) {
			m, b := hierarchyModel(hierarchyFixture())
			hierarchyKey(m, tea.KeyLeft)
			before := groupFocusName(m)
			s := hierarchyFixture()
			s["tun"] = domain.Object{"pending": true, "enabled": true, "remaining": 90}
			b.data = s
			m.applySnapshot(s, -1, nil)
			for _, k := range []tea.KeyType{tea.KeyDown, tea.KeyLeft, tea.KeyRight} {
				hierarchyKey(m, k)
			}
			if m.focus != 3 || groupFocusName(m) != before || m.group != "GLOBAL" || len(b.actions) != 0 {
				t.Fatalf("pending TUN allowed navigation keys to escape: %v actions=%v", m.Inspect(), b.actions)
			}
			hierarchyKey(m, action.key)
			if len(b.actions) != 1 || b.actions[0] != action.want || m.group != "GLOBAL" {
				t.Fatalf("TUN key reached parent activation: %v group=%s", b.actions, m.group)
			}
		})
	}
}
