package ui

import (
	"math"
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
	"mihomo-tui/internal/domain"
)

func TestSingleWorldIPPositionOverridesMisleadingSubscriptionName(t *testing.T) {
	row := domain.Object{"name": "🇯🇵 日本01", "type": "Trojan", "location": domain.Object{"source": "ip-offline", "status": "located", "country_code": "US", "longitude": -122.33, "latitude": 47.60}}
	region, located, source := homeNodePosition(row)
	if !located || source != "ip-offline" || region.code != "US" || region.lon != -122.33 || region.lat != 47.60 {
		t.Fatalf("IP coordinates were discarded: %v %v %s", region, located, source)
	}
	for _, location := range []domain.Object{
		{"source": "ip-offline", "status": "located", "country_code": "US"},
		{"source": "ip-offline", "status": "located", "longitude": math.NaN(), "latitude": 47.60},
		{"source": "ip-offline", "status": "located", "longitude": 181., "latitude": 47.60},
	} {
		row["location"] = location
		region, _, source = homeNodePosition(row)
		if source != "name-reference" || region.code != "JP" {
			t.Fatal("invalid IP coordinates were silently plotted as real")
		}
	}
}

func TestSingleWorldTwentyNodesRetainGeographicAnchors(t *testing.T) {
	m := mapNodeModel(scatterTwentyNodes())
	m.data["selected"] = "新加坡00"
	m.data["settings"] = domain.Object{"theme": "dark", "glyph_mode": "unicode", "color_mode": "auto"}
	for _, size := range [][2]int{{146, 30}, {75, 24}} {
		lines, visible := m.homeSingleMap(size[0], size[1])
		if len(lines) > size[1] || visible != 20 {
			t.Errorf("single world %v showed %d/20, lines %d", size, visible, len(lines))
		}
		for _, line := range lines {
			if ansi.StringWidth(line) > size[0] {
				t.Fatal("map overflows terminal columns")
			}
		}
		view := ansi.Strip(strings.Join(lines, "\n"))
		if strings.Contains(view, "东亚放大") || strings.Contains(view, "全球分布") {
			t.Fatal("obsolete dual map returned")
		}
		if !strings.Contains(view, "当前连接") || !strings.Contains(view, "本机") {
			t.Fatal("current route or source missing")
		}
		geoH := min(size[1]-3, max(5, int(math.Round(float64(size[0])*.409/2.55))))
		v := m.homeSingleView(size[0], geoH)
		nodes := m.homeAtlasNodes()
		points := m.homeSinglePlace(v, nodes, homeSingleGroups(nodes, size[0], geoH))
		for _, point := range points {
			if math.Abs(float64(point.x)-math.Round(point.ax)) > 4 || math.Abs(float64(point.y)-math.Round(point.ay)) > 2 {
				t.Fatal("map point drifted beyond its geographic neighborhood")
			}
			for _, other := range points {
				if point.node.name != other.node.name && point.x == other.x && point.y == other.y {
					t.Fatal("two nodes collapsed into one pin")
				}
			}
		}
	}
}
