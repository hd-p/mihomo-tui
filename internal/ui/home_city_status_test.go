package ui

import (
	"strings"
	"testing"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/muesli/termenv"
	"mihomo-tui/internal/domain"
)

func TestHomeCityStatusKeepsEveryControlVisibleAndWithinSidebar(t *testing.T) {
	labels := []string{"代理核心", "系统代理", "虚拟网卡", "规则模式", "全局模式", "直连模式", "测试全部节点", "Node 00", "下载", "延迟", "局域网代理"}
	for _, size := range [][2]int{{33, 28}, {39, 30}, {33, 16}} {
		for index, label := range labels {
			m := NewModel(nil)
			m.applySnapshot(fixture(), -1, nil)
			m.cursors[0] = index
			lines, focused := m.homeCityStatusLines(size[0], size[1])
			if focused < 0 || focused >= len(lines) {
				t.Fatalf("control %d has no scroll target", index)
			}
			selected := ansi.Strip(lines[focused])
			if !strings.HasPrefix(selected, "› ") || !strings.Contains(selected, label) {
				t.Fatalf("control %d focused the wrong row: %q", index, selected)
			}
			if size[1] >= 28 && len(lines) > size[1] {
				t.Fatalf("control %d needs %d rows in %v", index, len(lines), size)
			}
			for _, line := range lines {
				if ansi.StringWidth(line) > size[0] {
					t.Fatalf("control %d exceeds %d columns: %q", index, size[0], ansi.Strip(line))
				}
			}
			start, end := visibleNodeRange(len(lines), focused, max(1, size[1]-2))
			if !strings.Contains(ansi.Strip(strings.Join(lines[start:end], "\n")), "› "+strings.TrimPrefix(strings.TrimRight(selected, " "), "› ")) {
				t.Fatalf("control %d disappears when the sidebar scrolls", index)
			}
		}
	}
}

func TestHomeCityStatusCollapsesModesUntilTheirControlsAreSelected(t *testing.T) {
	m := NewModel(nil)
	s := fixture()
	s["mode"] = "global"
	m.applySnapshot(s, -1, nil)
	m.cursors[0] = 1
	lines, _ := m.homeCityStatusLines(35, 28)
	body := ansi.Strip(strings.Join(lines, "\n"))
	if !strings.Contains(body, "网络模式") || !strings.Contains(body, "全局") || strings.Contains(body, "规则模式") || strings.Contains(body, "测试全部节点") {
		t.Fatalf("inactive controls expand the sidebar: %s", body)
	}
	m.cursors[0] = 4
	lines, focused := m.homeCityStatusLines(35, 28)
	body = ansi.Strip(strings.Join(lines, "\n"))
	for _, mode := range []string{"规则模式", "全局模式", "直连模式"} {
		if !strings.Contains(body, mode) {
			t.Fatalf("mode navigation lost %q", mode)
		}
	}
	if !strings.Contains(ansi.Strip(lines[focused]), "使用中") {
		t.Fatal("active mode's state is cropped")
	}
}

func TestHomeCityStatusUsesObservedPositionAndTraffic(t *testing.T) {
	for _, tc := range []struct {
		name, source, position string
		location               domain.Object
	}{
		{"新加坡02", "节点名称参考", "新加坡", nil},
		{"新加坡02", "服务器IP离线估计", "美国 · Seattle", domain.Object{"source": "ip-offline", "status": "located", "country_code": "US", "city": "Seattle", "longitude": -122.33, "latitude": 47.60}},
		{"Opaque node", "暂无本地位置数据", "未定位", nil},
	} {
		m := NewModel(nil)
		s := fixture()
		s["selected"] = tc.name
		s["groups"] = []domain.Object{{"name": "PROXY", "now": tc.name, "manual": true}}
		s["nodes"] = []domain.Object{{"name": tc.name, "type": "Trojan", "status": "failed", "delay": 123, "location": tc.location}}
		s["realtime"] = domain.Object{}
		m.applySnapshot(s, -1, nil)
		lines, _ := m.homeCityStatusLines(39, 28)
		body := ansi.Strip(strings.Join(lines, "\n"))
		for _, want := range []string{tc.name, tc.source, tc.position, "测试失败", "下载", "上传"} {
			if !strings.Contains(body, want) {
				t.Fatalf("sidebar lost %q: %s", want, body)
			}
		}
		for _, stale := range []string{"123 ms", "0 B/s", "今日用量"} {
			if strings.Contains(body, stale) {
				t.Fatalf("sidebar invents %q: %s", stale, body)
			}
		}
		for _, line := range lines {
			plain := ansi.Strip(line)
			if (strings.Contains(plain, "下载") || strings.Contains(plain, "上传")) && !strings.Contains(plain, "—") {
				t.Fatal("missing realtime data is shown as a measured rate")
			}
		}
	}
}

func TestHomeCityStatusFocusUsesApprovedSurface(t *testing.T) {
	previous := lipgloss.ColorProfile()
	lipgloss.SetColorProfile(termenv.TrueColor)
	t.Cleanup(func() { lipgloss.SetColorProfile(previous) })
	m := NewModel(nil)
	m.applySnapshot(fixture(), -1, nil)
	m.cursors[0] = 1
	lines, focused := m.homeCityStatusLines(35, 28)
	if !strings.Contains(lines[focused], "48;2;23;60;67") {
		t.Fatalf("selected control lost the approved teal surface: %q", lines[focused])
	}
	m.focus = 1
	lines, focused = m.homeCityStatusLines(35, 28)
	if strings.Contains(ansi.Strip(lines[focused]), "› ") {
		t.Fatal("sidebar indicates keyboard focus while another region is active")
	}
}
