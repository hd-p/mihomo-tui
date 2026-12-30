package ui

import (
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
	"mihomo-tui/internal/domain"
)

func TestCityMapContinentsHaveContinuousQuietFill(t *testing.T) {
	land := homeCityLand(148, 23)
	full, partial := 0, 0
	for _, mask := range land {
		if mask == 255 {
			full++
		} else if mask != 0 {
			partial++
		}
	}
	if full < 400 || partial < 100 {
		t.Fatalf("continent raster is too sparse: %d solid, %d edge", full, partial)
	}
	// The Atlantic remains empty: its maritime location isn't a decorative pin.
	x, y := homeProjectBounds(-30, 0, 296, 92, homeWorldBounds)
	if land[int(y)/4*148+int(x)/2] != 0 {
		t.Fatal("land fill leaked into the Atlantic")
	}
}

func TestCityMapLabelsAndCurrentRouteFitEveryTerminalProfile(t *testing.T) {
	m := mapNodeModel(scatterTwentyNodes())
	m.data["selected"] = "新加坡00"
	for _, profile := range []domain.Object{
		{"theme": "dark", "glyph_mode": "unicode", "color_mode": "auto"},
		{"theme": "light", "glyph_mode": "unicode", "color_mode": "256"},
		{"theme": "dark", "glyph_mode": "ascii", "color_mode": "8"},
		{"theme": "dark", "glyph_mode": "unicode", "color_mode": "none"},
	} {
		m.data["settings"] = profile
		for _, size := range [][2]int{{148, 30}, {110, 24}, {75, 18}} {
			lines, shown := m.homeCityMap(size[0], size[1])
			if shown != 20 || len(lines) > size[1] {
				t.Fatalf("profile %v size %v shows %d nodes in %d rows", profile, size, shown, len(lines))
			}
			for _, line := range lines {
				if ansi.StringWidth(line) > size[0] {
					t.Fatal("city map overflows width")
				}
			}
			text := ansi.Strip(strings.Join(lines, "\n"))
			if !strings.Contains(text, "本机") || !strings.Contains(text, "当前连接") {
				t.Fatal("route or origin missing")
			}
			if size[0] >= 100 && strings.Contains(text, "▪") {
				t.Fatal("duplicated region status strips returned")
			}
		}
	}
}

func TestCityMapTextCannotEraseAnyNode(t *testing.T) {
	m := mapNodeModel(scatterTwentyNodes())
	m.data["selected"] = "新加坡00"
	v := m.homeCityView(148, 23)
	groups := homeCityLayout(homeCityGroups(m.homeAtlasNodes()), 148, 23)
	m.homeCityReserve(v, groups)
	before := map[int]bool{}
	for key := range v.occupied {
		before[key] = true
	}
	m.homeCityRoute(v, groups)
	m.homeCityCurrentLabel(v, groups)
	labels := m.homeCityLabels(v, groups)
	for _, label := range labels {
		for y := label.y; y < label.y+label.height; y++ {
			for x := label.x; x < label.x+label.width; x++ {
				if before[y*v.width+x] {
					t.Fatal("city label covers a node")
				}
			}
		}
	}
	if len(labels) != 5 {
		t.Fatalf("expected five reference groups, got %d labels", len(labels))
	}
	m.homeCityLeaders(v, labels)
	m.homeCityPaint(v, groups)
	if len(v.placed) != 20 {
		t.Fatal("node identities lost")
	}
}

func TestCityMapKnownCitiesAndReferenceLabelsRemainVisible(t *testing.T) {
	m := mapNodeModel(nil)
	m.data["settings"] = domain.Object{"theme": "dark", "glyph_mode": "unicode"}
	v := m.homeCityView(148, 23)
	groups := homeCityLayout(homeCityGroups(cityFixtureTwenty()), 148, 23)
	m.homeCityReserve(v, groups)
	labels := m.homeCityLabels(v, groups)
	if len(labels) != 9 {
		t.Fatalf("only %d/9 city/reference labels fit", len(labels))
	}
	for _, label := range labels {
		if label.group.group.reference && strings.Contains(label.text, "洛杉矶") {
			t.Fatal("reference gained a city")
		}
	}
	seen := map[int]string{}
	for _, group := range groups {
		for _, point := range group.points {
			marker := homeCityMarker(point, 148, 23)
			if len(marker) == 0 {
				t.Fatalf("node %s is not rendered", point.node.name)
			}
			for cell := range marker {
				if other := seen[cell]; other != "" && other != point.node.name {
					t.Fatalf("two node colours share a cell: %s and %s", other, point.node.name)
				}
				seen[cell] = point.node.name
			}
		}
	}
}
