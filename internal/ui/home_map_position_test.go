package ui

import (
	"fmt"
	"math"
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
	"mihomo-tui/internal/domain"
)

func TestHomeMapUsesFilledDiamondsAndUnlocatedLocalSource(t *testing.T) {
	m := routeMapModel()
	m.data["settings"] = domain.Object{"theme": "light", "glyph_mode": "unicode", "color_mode": "auto"}
	view := ansi.Strip(strings.Join(m.homeMap(100, 24), "\n"))
	if !strings.Contains(view, "◆") {
		t.Error("node markers are still indistinct dotted circles")
	}
	if !strings.Contains(view, "本机（未定位）") {
		t.Error("local point still appears to have the old European location")
	}
	if !strings.Contains(ansi.Strip(m.homeMapPathLegend(100)), "地区") {
		t.Error("map does not explain geographic anchors versus expanded nodes")
	}
}

func TestHomeMapKeepsRegionAnchorsFixedWhenNodeCountGrows(t *testing.T) {
	var firstX, firstY float64
	for _, count := range []int{1, 20} {
		rows := []domain.Object{}
		for i := 0; i < count; i++ {
			rows = append(rows, domain.Object{"name": fmt.Sprintf("香港%02d", i), "type": "Trojan", "status": "available", "delay": 150})
		}
		m := mapNodeModel(rows)
		m.data["selected"] = "香港00"
		layout := m.homeMapLayout(100, 24)
		if len(layout.groups) != 0 {
			t.Fatal("geographic nodes are still displayed in remote callout grids")
		}
		x, y := homeProject(114.17, 22.32, 200, layout.geoHeight*4)
		if count == 1 {
			firstX, firstY = x, y
		} else if firstX != x || firstY != y {
			t.Fatal("adding same-region nodes moves the geographic point")
		}
		total, current := 0, 0
		for _, marker := range layout.markers {
			total += marker.count
			if marker.anchorX != x || marker.anchorY != y || marker.country != "HK" {
				t.Fatal("expanded node has lost its original region anchor")
			}
			if marker.selected {
				current++
				if marker.count != 1 || marker.radius != 3 {
					t.Fatal("current node lost independent 1.5 scale")
				}
			}
		}
		if total != count || current != 1 {
			t.Fatal("region group lost actual nodes or the current marker")
		}
		if layout.sourceRow < layout.geoHeight || layout.sourceRow >= 24 {
			t.Fatal("unlocated local point still falls inside the geographic map")
		}
	}
}

func TestHomeMapDiamondFillsEveryStatusWithoutCircularOutline(t *testing.T) {
	for _, level := range []int{0, 1, 6} {
		marker := homeMapMarker{x: 10, y: 10, radius: 2, level: level}
		cells := homeMarkerCells(marker, 20, 20)
		centerBit := byte(4) // Pixel (10,10) is the third left Braille dot.
		if cells[10/4*20+10/2].fill&centerBit == 0 {
			t.Fatalf("status %d is still a hollow outline", level)
		}
		for key, cell := range cells {
			if cell.outline != 0 {
				t.Fatal("node marker still relies on a faint circular outline")
			}
			for py := 0; py < 4; py++ {
				for px := 0; px < 2; px++ {
					bit := [4][2]byte{{1, 8}, {2, 16}, {4, 32}, {64, 128}}[py][px]
					if cell.fill&bit == 0 {
						continue
					}
					x, y := float64(key%20*2+px), float64(key/20*4+py)
					if math.Abs(x-marker.x)+math.Abs(y-marker.y) > marker.radius {
						t.Fatal("marker does not use the filled diamond geometry")
					}
				}
			}
		}
	}
}

func TestHomeMapDenseRegionFallbackNeverOverwritesOtherContent(t *testing.T) {
	rows := []domain.Object{}
	for _, region := range homeMapRegions {
		name := strings.Split(region.names, "|")[0]
		for i := 0; i < 2; i++ {
			rows = append(rows, domain.Object{"name": fmt.Sprintf("%s-%d", name, i), "type": "Trojan", "status": "available", "delay": 150})
		}
	}
	m := mapNodeModel(rows)
	m.data["selected"] = "英国-1"
	layout := m.homeMapLayout(67, 10)
	occupied := map[int]bool{}
	if len(layout.groups) != 0 {
		t.Fatal("dense layout still creates callout blocks")
	}
	total, current := layout.overflow, 0
	for _, marker := range layout.markers {
		total += marker.count
		if marker.selected {
			current++
			if marker.count != 1 {
				t.Fatal("dense fallback absorbed current node")
			}
		}
		for key := range homeScatterFootprint(marker, 67, 10) {
			if occupied[key] {
				t.Fatalf("dense fallback overwrites a pin, title or node at %d (%s)", key, marker.name)
			}
			occupied[key] = true
		}
	}
	if total != len(rows) || current > 1 || current == 0 && !layout.overflowCurrent {
		t.Fatal("dense fallback silently lost nodes or current identity")
	}
	if layout.overflow > 0 && !strings.Contains(m.homeMapNoteWithLayout(67, layout), "未展开") {
		t.Fatal("hidden dense regions are not reported")
	}
}

func TestHomeMapLowColorAggregationKeepsLatencyDigitUnambiguous(t *testing.T) {
	for _, mode := range []string{"none", "8"} {
		for _, glyph := range []string{"ascii", "unicode"} {
			rows := []domain.Object{}
			for i := 0; i < 100; i++ {
				rows = append(rows, domain.Object{"name": fmt.Sprintf("香港%02d", i), "type": "Trojan", "status": "available", "delay": 150})
			}
			m := mapNodeModel(rows)
			m.data["settings"] = domain.Object{"theme": "dark", "color_mode": mode, "glyph_mode": glyph}
			layout := m.homeMapLayout(100, 24)
			lines := m.homeMapWithLayout(100, 24, layout)
			found := false
			for _, marker := range layout.markers {
				if marker.count <= 1 {
					continue
				}
				found = true
				x, y := int(math.Round(marker.x))/2, int(math.Round(marker.y))/4
				if got := ansi.Cut(ansi.Strip(lines[y]), x, x+1); got != "2" {
					t.Fatalf("%s/%s shows aggregation count instead of latency level: %q", mode, glyph, got)
				}
			}
			if !found {
				t.Fatal("aggregation fixture did not exceed the visible group capacity")
			}
		}
	}
}

func TestHomeMapRealRegionGroupsStayNearAnchorsAcrossMapSizes(t *testing.T) {
	rows := []domain.Object{}
	for _, region := range []struct {
		name  string
		count int
	}{{"香港", 5}, {"新加坡", 6}, {"日本", 4}, {"韩国", 1}, {"美国", 4}} {
		for i := 0; i < region.count; i++ {
			rows = append(rows, domain.Object{"name": fmt.Sprintf("%s%02d", region.name, i), "type": "Trojan", "status": "available", "delay": 250})
		}
	}
	for _, size := range [][2]int{{146, 24}, {75, 18}, {67, 10}} {
		m := mapNodeModel(rows)
		m.data["selected"] = "新加坡00"
		layout := m.homeMapLayout(size[0], size[1])
		for _, marker := range layout.markers {
			dx, dy := math.Abs(marker.x-marker.anchorX)/2, math.Abs(marker.y-marker.anchorY)/4
			if dx > 5.5 || dy > 2.5 {
				t.Fatalf("%s drifted from its region at %v: %.2f/%.2f", marker.name, size, dx, dy)
			}
		}
		if size[0] >= 75 && (len(layout.markers) != 20 || layout.overflow != 0) {
			t.Fatalf("real twenty-node map unnecessarily collapsed nodes at %v: %d, overflow %d", size, len(layout.markers), layout.overflow)
		}
	}
}
