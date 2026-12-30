package ui

import (
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
	"mihomo-tui/internal/domain"
	"strings"
	"testing"
)

func TestHomeWorkspaceMapStatusAndModes(t *testing.T) {
	m := NewModel(&fakeBackend{data: fixture()})
	m.applySnapshot(fixture(), -1, nil)
	m.Update(tea.WindowSizeMsg{Width: 120, Height: 36})
	body := ansi.Strip(m.renderHome())
	for _, text := range []string{"连接地图", "连接状态", "代理核心", "网络模式", "当前连接", "规则模式"} {
		if !strings.Contains(body, text) {
			t.Fatal("missing source component", text)
		}
	}
	first := strings.Split(body, "\n")[0]
	if !strings.Contains(first, "连接地图") || !strings.Contains(first, "连接状态") {
		t.Fatal("map and status headings moved", first)
	}
	if strings.Contains(body, "[T]") || strings.Contains(body, "[2]") || strings.Contains(body, "[Space]") {
		t.Fatal("home content repeats action shortcuts")
	}
	for _, line := range strings.Split(m.View(), "\n") {
		if ansi.StringWidth(line) > 120 {
			t.Fatal("overflow")
		}
	}
}
func TestHomeFailedDelayIsNotPaintedAsSuccess(t *testing.T) {
	m := NewModel(&fakeBackend{})
	s := fixture()
	s["nodes"] = []domain.Object{{"name": "Node 00", "status": "failed", "delay": 123}}
	m.applySnapshot(s, -1, nil)
	m.width = 120
	m.height = 36
	v := ansi.Strip(m.renderHome())
	if !strings.Contains(v, "测试失败") || strings.Contains(v, "123 ms") {
		t.Fatal("stale delay")
	}
}
func TestSmallWindowCannotBlindlyPerformActions(t *testing.T) {
	b := &fakeBackend{data: fixture()}
	m := NewModel(b)
	m.applySnapshot(b.data, -1, nil)
	m.Update(tea.WindowSizeMsg{Width: 40, Height: 10})
	m.page = 1
	finish(m, special(m, tea.KeyEnter))
	if len(b.actions) != 0 {
		t.Fatal("blind node selection")
	}
	m.page = 0
	finish(m, key(m, " "))
	if len(b.actions) != 0 || m.dialog != nil {
		t.Fatal("blind core toggle")
	}
	if !strings.Contains(m.View(), "放大") {
		t.Fatal("missing resize guidance")
	}
}
func TestBusyHomeToolbarActionRemainsVisible(t *testing.T) {
	m := NewModel(&fakeBackend{})
	m.width = 120
	m.height = 36
	m.page = 0
	m.focus = 1
	m.toolCursor = len(m.toolbar()) - 1
	m.busy = "refresh"
	if !strings.Contains(ansi.Strip(m.shellBottom()), m.toolbar()[m.toolCursor].label) {
		t.Fatal("hidden toolbar operation")
	}
}
func TestNodeFocusBorderDoesNotShiftDataColumns(t *testing.T) {
	s := fixture()
	s["nodes"] = []domain.Object{{"name": "Node 00", "type": "VLESS", "delay": 20, "status": "available"}, {"name": "Node 01", "type": "VLESS", "delay": 50, "status": "available"}}
	m := NewModel(&fakeBackend{})
	m.applySnapshot(s, -1, nil)
	m.page = 1
	m.width = 120
	m.height = 36
	m.cursors[1] = 1
	body := ansi.Strip(m.renderNodes())
	positions := map[string]int{}
	for _, line := range strings.Split(body, "\n") {
		for _, value := range []string{"20 ms", "50 ms"} {
			if at := strings.Index(line, value); at >= 0 {
				positions[value] = ansi.StringWidth(line[:at])
			}
		}
	}
	if len(positions) != 2 || positions["20 ms"] != positions["50 ms"] {
		t.Fatal("focus shifts columns", positions)
	}
}
