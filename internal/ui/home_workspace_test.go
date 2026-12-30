package ui

import (
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
	"mihomo-tui/internal/domain"
)

func TestHomeWorkspaceMatchesApprovedMapAndConnectionLayout(t *testing.T) {
	m := NewModel(nil)
	m.applySnapshot(fixture(), -1, nil)
	m.page, m.width, m.height = 0, 200, 42
	m.viewport.Width, m.viewport.Height = 200, 30
	body := ansi.Strip(m.renderHome())
	first := strings.Split(body, "\n")[0]
	if !strings.Contains(first, "连接地图") || !strings.Contains(first, "连接状态") {
		t.Fatal("wide homepage still uses the old power/node card arrangement")
	}
	for _, shortcut := range []string{"[Space]", "[T]", "[2]", "[4]", "按 Enter"} {
		if strings.Contains(body, shortcut) {
			t.Fatalf("homepage repeats action hint %q inside content", shortcut)
		}
	}
	if !strings.Contains(body, "Node 00") || !strings.Contains(body, "系统代理") || !strings.Contains(body, "虚拟网卡") {
		t.Fatal("actual node or required controls missing")
	}
}

func TestHomeWorkspaceKeepsEveryFocusedControlInSmallBodies(t *testing.T) {
	for _, size := range [][2]int{{200, 30}, {120, 24}, {85, 14}, {80, 14}, {60, 7}, {36, 3}, {36, 1}} {
		for cursor := 0; cursor < 11; cursor++ {
			m := NewModel(nil)
			m.applySnapshot(fixture(), -1, nil)
			m.page, m.width, m.height, m.cursors[0] = 0, size[0], size[1]+10, cursor
			m.viewport.Width, m.viewport.Height = size[0], size[1]
			body := ansi.Strip(m.renderHome())
			lines := strings.Split(body, "\n")
			if len(lines) > size[1] {
				t.Fatalf("control %d overflows %v (%d lines)", cursor, size, len(lines))
			}
			if !strings.Contains(body, "> ") && !strings.Contains(body, "› ") {
				t.Fatalf("control %d has no visible cursor at %v", cursor, size)
			}
			for _, line := range lines {
				if ansi.StringWidth(line) > size[0] {
					t.Fatalf("control %d exceeds width at %v", cursor, size)
				}
			}
		}
	}
}

func TestHomeWorkspaceDoesNotInventNodePositionOrTraffic(t *testing.T) {
	s := fixture()
	s["selected"] = "Actual Singapore Node"
	s["groups"] = []domain.Object{{"name": "PROXY", "now": "Actual Singapore Node", "manual": true}}
	s["nodes"] = []domain.Object{{"name": "Actual Singapore Node", "type": "Trojan", "status": "failed", "delay": 123}}
	s["realtime"], s["stats"] = domain.Object{}, domain.Object{}
	m := NewModel(nil)
	m.applySnapshot(s, -1, nil)
	m.page, m.width, m.height = 0, 200, 42
	m.viewport.Width, m.viewport.Height = 200, 30
	body := ansi.Strip(m.renderHome())
	for _, fabricated := range []string{"JP-02", "US-01", "SG-03", "LOCAL", "123 ms", "2.4 MB/s", "备用路径", "0 B/s"} {
		if strings.Contains(body, fabricated) {
			t.Errorf("homepage invents or shows stale data %q", fabricated)
		}
	}
	if !strings.Contains(body, "Actual Singapore Node") || !strings.Contains(body, "测试失败") {
		t.Fatal("actual node or failed-delay status missing")
	}
}

func TestHomeWorkspaceUsesTheActualExitInsteadOfNestedGroupName(t *testing.T) {
	s := fixture()
	s["selected"] = "Final node"
	s["group"] = "GLOBAL"
	s["groups"] = []domain.Object{{"name": "GLOBAL", "now": "PROXY", "manual": true}, {"name": "PROXY", "now": "Final node", "manual": true}}
	s["nodes"] = []domain.Object{{"name": "Final node", "type": "Trojan"}}
	m := NewModel(nil)
	m.applySnapshot(s, -1, nil)
	m.page, m.width, m.height = 0, 200, 42
	m.viewport.Width, m.viewport.Height = 200, 30
	if !strings.Contains(ansi.Strip(m.renderHome()), "Final node") {
		t.Fatal("homepage calls a nested group the current exit")
	}
}

func TestHomeWorkspaceKeepsModeSelectionLabelComplete(t *testing.T) {
	m := NewModel(nil)
	s := fixture()
	s["mode"] = "global"
	m.applySnapshot(s, -1, nil)
	m.page, m.width, m.height = 0, 200, 42
	m.viewport.Width, m.viewport.Height = 200, 30
	lines, _ := m.homeStatusLines(35, false)
	found := false
	for _, line := range lines {
		plain := ansi.Strip(line)
		if strings.Contains(plain, "全局模式") {
			found = true
			if !strings.Contains(plain, "使用中") {
				t.Fatal("selected mode tag is cropped by nested row markers")
			}
		}
	}
	if !found {
		t.Fatal("global mode row missing")
	}
}

func TestHomeWorkspaceChartUsesWideTrendPanel(t *testing.T) {
	m := NewModel(nil)
	m.applySnapshot(fixture(), -1, nil)
	chart := ansi.Strip(m.chart([]domain.Object{{"upload": 1, "download": 2}}, 130, 4, "upload", "download"))
	lines := strings.Split(chart, "\n")
	if ansi.StringWidth(lines[1]) != 130 {
		t.Fatal("wide trend panel still stops plotting at 80 columns")
	}
}
