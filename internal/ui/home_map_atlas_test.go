package ui

import (
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
	"mihomo-tui/internal/domain"
)

func TestHomeAtlasEveryNodeHasMapIDAndMatchingStatus(t *testing.T) {
	rows := scatterTwentyNodes()
	rows[0]["status"] = "failed"
	rows[0]["delay"] = 10
	m := mapNodeModel(rows)
	m.data["selected"] = "新加坡00"
	m.data["settings"] = domain.Object{"theme": "dark", "glyph_mode": "unicode", "color_mode": "auto"}
	for _, size := range [][2]int{{146, 30}, {75, 24}} {
		lines, visible := m.homeAtlas(size[0], size[1])
		view := ansi.Strip(strings.Join(lines, "\n"))
		if visible != 20 || len(lines) > size[1] {
			t.Fatalf("atlas %v hides nodes or overflows: %d / %d", size, visible, len(lines))
		}
		for _, node := range m.homeAtlasNodes() {
			if !strings.Contains(view, node.id) {
				t.Errorf("%v missing labelled node %s", size, node.id)
			}
		}
		for _, word := range []string{"全球分布", "东亚放大", "地区", "失败/超时", "本机（未定位）"} {
			if !strings.Contains(view, word) {
				t.Errorf("%v missing explanation %q", size, word)
			}
		}
		for _, line := range lines {
			if ansi.StringWidth(line) > size[0] {
				t.Fatal("atlas row exceeds terminal columns")
			}
		}
	}
}

func TestHomeAtlasIdsKeepFailedAndUntestedStateDistinct(t *testing.T) {
	m := mapNodeModel([]domain.Object{{"name": "香港01", "type": "Trojan", "status": "failed", "delay": 30}, {"name": "新加坡01", "type": "Trojan", "status": "untested"}})
	m.data["settings"] = domain.Object{"glyph_mode": "unicode"}
	nodes := m.homeAtlasNodes()
	for _, node := range nodes {
		if node.code == "HK" && m.homeAtlasSymbol(node) != "×" {
			t.Fatal("stale delay hides failed node")
		}
		if node.code == "SG" && m.homeAtlasSymbol(node) != "?" {
			t.Fatal("untested node looks available")
		}
	}
}

func TestHomeAtlasWorldUSLabelsStayInsideItsLongitudeBand(t *testing.T) {
	m := mapNodeModel(scatterTwentyNodes())
	outside := []homeAtlasNode{}
	for _, node := range m.homeAtlasNodes() {
		if node.code == "US" {
			outside = append(outside, node)
		}
	}
	v := m.homeAtlasNewView(66, 11, homeWorldBounds)
	m.homeAtlasPlace(v, outside)
	if len(v.placed) != 4 {
		t.Fatal("real US region cannot show its four labels")
	}
	for _, node := range v.placed {
		point := v.points[node.name]
		if point[1] != 3 || point[0] < 10 || point[0] > 21 {
			t.Fatalf("US label %s drifted outside its geographic band: %v", node.id, point)
		}
		lines := m.homeAtlasViewLines(v)
		if ansi.Cut(ansi.Strip(lines[point[1]]), point[0], point[0]+1) != m.homeAtlasSymbol(node) || !strings.Contains(ansi.Strip(lines[point[1]+1]), node.id) {
			t.Fatal("a US point lost its separate identity or status label")
		}
	}
}
