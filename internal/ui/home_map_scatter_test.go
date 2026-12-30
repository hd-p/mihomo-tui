package ui

import (
	"fmt"
	"math"
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
	"mihomo-tui/internal/domain"
)

func scatterTwentyNodes() []domain.Object {
	rows := []domain.Object{}
	for _, region := range []struct {
		name  string
		count int
	}{{"香港", 5}, {"新加坡", 6}, {"日本", 4}, {"韩国", 1}, {"美国", 4}} {
		for i := 0; i < region.count; i++ {
			rows = append(rows, domain.Object{"name": fmt.Sprintf("%s%02d", region.name, i), "type": "Trojan", "status": "available", "delay": 100 + i*80})
		}
	}
	return rows
}

func TestHomeScatterShowsEveryRealScaleNodeOnTerrain(t *testing.T) {
	for _, size := range [][2]int{{146, 26}, {100, 24}, {75, 20}} {
		m := mapNodeModel(scatterTwentyNodes())
		m.data["selected"] = "新加坡00"
		m.data["settings"] = domain.Object{"theme": "dark", "glyph_mode": "unicode", "color_mode": "auto"}
		w, h := size[0], size[1]
		layout := m.homeMapLayout(w, h)
		if len(layout.markers) != 20 || layout.collapsed != 0 || layout.overflow != 0 || len(layout.groups) != 0 {
			t.Fatalf("%v does not show twenty separate geographic points: %+v", size, layout)
		}
		lines := m.homeMapWithLayout(w, h, layout)
		if strings.Count(ansi.Strip(strings.Join(lines, "\n")), "◆") != 20 {
			t.Fatalf("%v did not paint all twenty diamonds", size)
		}
		for _, marker := range layout.markers {
			x, y := int(math.Round(marker.x))/2, int(math.Round(marker.y))/4
			if y >= layout.geoHeight || ansi.Cut(ansi.Strip(lines[y]), x, x+1) != "◆" {
				t.Fatalf("%s is hidden or outside terrain at %v", marker.name, size)
			}
		}
	}
}

func TestHomeScatterPreservesRegionalOrderingAndStableIdentity(t *testing.T) {
	rows := scatterTwentyNodes()
	m := mapNodeModel(rows)
	m.data["selected"] = "新加坡00"
	layout := m.homeMapLayout(146, 26)
	points := map[string][2]float64{}
	sums := map[string][3]float64{}
	for _, marker := range layout.markers {
		points[marker.name] = [2]float64{marker.x, marker.y}
		v := sums[marker.country]
		v[0] += marker.x
		v[1] += marker.y
		v[2]++
		sums[marker.country] = v
	}
	mean := func(code string, axis int) float64 { return sums[code][axis] / sums[code][2] }
	if mean("SG", 1) <= mean("HK", 1) || mean("KR", 0) >= mean("JP", 0) || mean("US", 0) >= mean("HK", 0) {
		t.Fatal("node scatter reverses geographic region relationships")
	}
	for i, j := 0, len(rows)-1; i < j; i, j = i+1, j-1 {
		rows[i], rows[j] = rows[j], rows[i]
	}
	other := mapNodeModel(rows)
	other.data["selected"] = "新加坡00"
	for _, marker := range other.homeMapLayout(146, 26).markers {
		if points[marker.name] != [2]float64{marker.x, marker.y} {
			t.Fatalf("%s moves when subscription input order changes", marker.name)
		}
	}
}

func TestHomeScatterUnknownAggregateColorUsesOnlyItsMembers(t *testing.T) {
	rows := []domain.Object{}
	for i := 0; i < 150; i++ {
		rows = append(rows, domain.Object{"name": fmt.Sprintf("Opaque%03d", i), "type": "Trojan", "status": "available", "delay": 150})
	}
	rows[0]["status"] = "failed"
	m := mapNodeModel(rows)
	m.data["selected"] = "Opaque000"
	found := false
	for _, marker := range m.homeMapLayout(100, 24).markers {
		if marker.count > 1 {
			found = true
			if marker.level != 2 {
				t.Fatal("an independent failed node painted the unknown-node aggregate red")
			}
		}
	}
	if !found {
		t.Fatal("unknown-node fixture did not exercise aggregation")
	}
}
