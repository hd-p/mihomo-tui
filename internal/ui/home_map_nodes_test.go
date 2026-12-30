package ui

import (
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/muesli/termenv"
	"mihomo-tui/internal/domain"
)

func mapNodeModel(rows []domain.Object) *Model {
	m := NewModel(nil)
	s := fixture()
	s["settings"] = domain.Object{"theme": "dark", "glyph_mode": "ascii", "color_mode": "none"}
	s["all_nodes"], s["nodes"] = rows, []domain.Object{}
	s["selected"] = ""
	s["groups"] = []domain.Object{}
	m.applySnapshot(s, -1, nil)
	return m
}

func TestHomeMapSnapshotRefreshClearsOnlySupersededMetadata(t *testing.T) {
	rows := []domain.Object{{"name": "日本01", "type": "Trojan", "status": "available", "delay": 80}}
	for _, tc := range []struct {
		name   string
		update domain.Object
		cached bool
		error  string
	}{
		{"fresh nodes", domain.Object{"all_nodes": rows}, false, ""},
		{"fresh empty registry", domain.Object{"all_nodes": []domain.Object{}}, false, ""},
		{"cached nodes", domain.Object{"all_nodes": rows, "all_nodes_cached": true}, true, ""},
		{"failed refresh", domain.Object{"all_nodes": rows, "all_nodes_cached": true, "all_nodes_error": "新错误"}, true, "新错误"},
		{"unrelated snapshot", domain.Object{"mode": "rule"}, true, "旧错误"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := mapNodeModel(rows)
			m.applySnapshot(domain.Object{"all_nodes": rows, "all_nodes_cached": true, "all_nodes_error": "旧错误"}, -1, nil)
			m.applySnapshot(tc.update, -1, nil)
			if got := domain.Bool(m.data["all_nodes_cached"]); got != tc.cached {
				t.Fatalf("cached marker = %v, want %v after %s", got, tc.cached, tc.name)
			}
			if got := domain.Str(m.data["all_nodes_error"]); got != tc.error {
				t.Fatalf("map error = %q, want %q after %s", got, tc.error, tc.name)
			}
		})
	}
}

func TestHomeMapDrawsAllNodesOutsideViewedGroup(t *testing.T) {
	rows := []domain.Object{}
	for i := 0; i < 20; i++ {
		rows = append(rows, domain.Object{"name": fmt.Sprintf("香港%02d", i), "type": "Trojan", "status": "available", "delay": 120})
	}
	m := mapNodeModel(rows)
	m.data["selected"] = "香港07"
	view := ansi.Strip(strings.Join(m.homeMap(100, 24), "\n"))
	total := 0
	for _, marker := range m.homeMapLayout(100, 24).markers {
		total += marker.count
	}
	if total != 20 || !strings.Contains(view, "香港 20") {
		t.Fatalf("map lost complete-list nodes or the region count: total=%d", total)
	}
	if strings.Count(view, "@") != 1 {
		t.Fatal("current node is not independently visible")
	}
}

func TestHomeMapUsesRegionTextBeforeConflictingFlag(t *testing.T) {
	view := func(name string) string {
		m := mapNodeModel([]domain.Object{{"name": name, "type": "Trojan", "status": "available", "delay": 120}})
		return ansi.Strip(strings.Join(m.homeMap(100, 24), "\n"))
	}
	if view("🇯🇵 新加坡02") != view("🇸🇬 新加坡02") {
		t.Fatal("an incorrect flag changes the region named by the node")
	}
	if view("🇯🇵 新加坡02") == view("🇯🇵 日本02") {
		t.Fatal("Singapore and Japan are not placed in distinct regions")
	}
	unknown := view("Unknown node")
	if !strings.Contains(unknown, "未定位") || !strings.Contains(unknown, "2") {
		t.Fatal("unlocated node is lost or silently placed in a country")
	}
}

func TestHomeMapUsesLatencyColorsAndRejectsOldFailureDelay(t *testing.T) {
	previous := lipgloss.ColorProfile()
	lipgloss.SetColorProfile(termenv.TrueColor)
	t.Cleanup(func() { lipgloss.SetColorProfile(previous) })
	for _, tc := range []struct {
		status string
		delay  int
		color  string
	}{
		{"available", 100, "38;2;128;200;160"},
		{"available", 200, "38;2;175;199;131"},
		{"available", 500, "38;2;213;193;111"},
		{"available", 1000, "38;2;211;160;109"},
		{"available", 1001, "38;2;203;127;131"},
		{"timeout", 20, "38;2;184;108;120"},
		{"failed", 20, "38;2;184;108;120"},
		{"error", 20, "38;2;131;154;169"},
		{"untested", 20, "38;2;131;154;169"},
	} {
		t.Run(fmt.Sprintf("%s/%d", tc.status, tc.delay), func(t *testing.T) {
			m := mapNodeModel([]domain.Object{{"name": "日本01", "type": "Trojan", "status": tc.status, "delay": tc.delay}})
			m.data["settings"] = domain.Object{"theme": "dark", "glyph_mode": "unicode", "color_mode": "auto"}
			view := strings.Join(m.homeMap(100, 24), "\n")
			if !strings.Contains(view, tc.color) {
				colors := map[string]bool{}
				for _, part := range strings.Split(view, "\x1b[") {
					if end := strings.IndexByte(part, 'm'); end >= 0 {
						colors[part[:end]] = true
					}
				}
				t.Fatalf("map did not draw %s node with its latency/status color %q: %v", tc.status, tc.color, colors)
			}
			if tc.status != "available" && strings.Contains(view, "38;2;128;200;160") {
				t.Fatal("stale successful delay painted failed/untested node green")
			}
		})
	}
}

func TestHomeSelectedNodeUsesGlobalExitAndAllNodes(t *testing.T) {
	m := mapNodeModel([]domain.Object{{"name": "Actual Japan", "type": "Trojan", "status": "available", "delay": 80}})
	m.data["mode"], m.data["selected"] = "global", "Other group node"
	m.data["nodes"] = []domain.Object{{"name": "Other group node", "delay": 900}}
	m.data["groups"] = []domain.Object{{"name": "GLOBAL", "now": "PROXY"}, {"name": "PROXY", "now": "Actual Japan"}, {"name": "Other", "now": "Other group node"}}
	name, node := m.homeSelectedNode()
	if name != "Actual Japan" || domain.Int(node["delay"]) != 80 {
		t.Fatalf("global homepage used viewed-group selection %q/%v", name, node)
	}
}

func TestHomeMapMarkerScaleAndDistinctCharacterCells(t *testing.T) {
	rows := []domain.Object{}
	for i := 0; i < 20; i++ {
		country := []string{"香港", "新加坡", "日本", "韩国"}[i%4]
		rows = append(rows, domain.Object{"name": fmt.Sprintf("%s%02d", country, i), "type": "Trojan", "status": "available", "delay": 100 + i*70})
	}
	m := mapNodeModel(rows)
	m.data["selected"] = "香港08"
	layout := m.homeMapLayout(100, 24)
	if len(layout.markers) != 20 || layout.total != 20 || layout.collapsed != 0 {
		t.Fatalf("neighboring regions lost individual markers: %d/%d clustered=%d", len(layout.markers), layout.total, layout.collapsed)
	}
	owners := map[int]string{}
	selected := 0
	for _, marker := range layout.markers {
		if marker.selected {
			selected++
			if marker.radius/2 != 1.5 {
				t.Fatalf("current marker radius ratio is %v", marker.radius/2)
			}
		} else if marker.radius != 2 {
			t.Fatalf("ordinary marker radius changed to %v", marker.radius)
		}
		for cell := range homeScatterFootprint(marker, 100, 24) {
			if previous, found := owners[cell]; found {
				t.Fatalf("different node colors share character cell %d: %s/%s", cell, previous, marker.name)
			}
			owners[cell] = marker.name
		}
	}
	if selected != 1 {
		t.Fatal("current marker was lost or duplicated")
	}
}

func TestHomeMapUnlocatedNodesStayInLabeledSeparateArea(t *testing.T) {
	rows := []domain.Object{}
	for i := 0; i < 20; i++ {
		rows = append(rows, domain.Object{"name": fmt.Sprintf("Opaque node %02d", i), "type": "Trojan", "status": "available", "delay": 130})
	}
	m := mapNodeModel(rows)
	layout := m.homeMapLayout(100, 24)
	if len(layout.markers) != 20 || layout.unlocated != 20 || layout.collapsed != 0 {
		t.Fatalf("unlocated markers were lost or collapsed unnecessarily: %+v", layout)
	}
	for _, marker := range layout.markers {
		if marker.located || marker.country != "" || marker.y-marker.radius < float64(layout.unknownRow*4) {
			t.Fatalf("unknown node silently acquired geographic location: %+v", marker)
		}
	}
	if !strings.Contains(strings.Join(m.homeMap(100, 24), "\n"), "未定位区") {
		t.Fatal("unlocated strip is not labeled")
	}
}

func TestHomeMapRejectsInvalidDelayValues(t *testing.T) {
	for _, bad := range []any{nil, "oops", true, domain.Object{}, -1, math.NaN(), math.Inf(1), json.Number("oops"), json.Number("NaN"), json.Number("Inf")} {
		if level := homeNodeLatencyLevel(domain.Object{"status": "available", "delay": bad}); level != 0 {
			t.Fatalf("invalid latency %v was given a measured band %d", bad, level)
		}
	}
	for _, valid := range []any{json.Number("100"), float64(100), int(100), int64(100), uint64(100)} {
		if level := homeNodeLatencyLevel(domain.Object{"status": "available", "delay": valid}); level != 1 {
			t.Fatalf("valid latency %v was not accepted", valid)
		}
	}
	m := mapNodeModel(nil)
	for level, color := range []string{"#849AA9", "#80C8A0", "#AFC783", "#D5C16F", "#D4A06D", "#CB7F84", "#B86C78"} {
		if got := m.homeNodeColor(level); got != color {
			t.Fatalf("band %d palette changed to %s", level, got)
		}
	}
}

func TestHomeMapUnavailableCompleteListDoesNotBecomeViewedGroup(t *testing.T) {
	m := mapNodeModel(nil)
	delete(m.data, "all_nodes")
	m.data["nodes"] = []domain.Object{{"name": "日本01", "type": "Trojan", "delay": 50}}
	m.data["all_nodes_error"] = "节点列表读取失败"
	if rows := m.homeMapNodes(); len(rows) != 0 {
		t.Fatal("failed full list fell back to unrelated viewed-group members")
	}
	if !strings.Contains(m.homeMapNote(100, 24), "暂不可用") {
		t.Fatal("unavailable complete data was not explained")
	}
	delete(m.data, "all_nodes_error")
	if len(m.homeMapNodes()) != 1 {
		t.Fatal("old snapshots no longer support nodes fallback")
	}
}

func TestHomeMapSevenSizesAndColorModesStayWithinHomePanels(t *testing.T) {
	for _, size := range [][2]int{{200, 42}, {150, 30}, {120, 36}, {85, 24}, {80, 24}, {60, 15}, {36, 12}} {
		for _, glyph := range []string{"ascii", "unicode"} {
			for _, color := range []string{"auto", "256", "8", "none"} {
				t.Run(fmt.Sprintf("%v/%s/%s", size, glyph, color), func(t *testing.T) {
					m := mapNodeModel([]domain.Object{{"name": "香港01", "type": "Trojan", "status": "available", "delay": 80}, {"name": "新加坡02", "type": "Trojan", "status": "timeout", "delay": 80}, {"name": "Opaque", "type": "Trojan", "status": "untested"}})
					m.data["selected"] = "香港01"
					m.data["settings"] = domain.Object{"theme": "dark", "glyph_mode": glyph, "color_mode": color}
					m.page, m.width, m.height = 0, size[0], size[1]
					m.syncViewport()
					view := m.renderHome()
					if len(strings.Split(view, "\n")) > m.workspaceHeight() {
						t.Fatal("home map increased panel height")
					}
					for _, line := range strings.Split(view, "\n") {
						if ansi.StringWidth(line) > m.bodyWidth() {
							t.Fatal("home map or legend increased panel width")
						}
					}
				})
			}
		}
	}
}

func TestHomeMapCurrentMarkerKeepsLatencyColorAndFilledDiamond(t *testing.T) {
	previous := lipgloss.ColorProfile()
	lipgloss.SetColorProfile(termenv.TrueColor)
	t.Cleanup(func() { lipgloss.SetColorProfile(previous) })
	m := mapNodeModel([]domain.Object{{"name": "日本01", "type": "Trojan", "status": "available", "delay": 80}})
	m.data["selected"] = "日本01"
	m.data["settings"] = domain.Object{"theme": "dark", "glyph_mode": "unicode", "color_mode": "auto"}
	view := strings.Join(m.homeMap(100, 24), "\n")
	for _, color := range []string{m.homeNodeColor(1)} {
		prefix := strings.SplitN(m.style(color, "").Render("X"), "m", 2)[0] + "m"
		if !strings.Contains(view, prefix) {
			t.Fatalf("current marker omitted its own latency color %s", color)
		}
	}
	if !strings.Contains(view, "◆") {
		t.Fatal("current node omitted its filled diamond")
	}
}

func TestHomeMapCurrentNodeUsesOriginalIdentity(t *testing.T) {
	m := mapNodeModel([]domain.Object{{"name": "🇯🇵 01", "type": "Trojan", "status": "available", "delay": 80}, {"name": "🇺🇸 01", "type": "Trojan", "status": "available", "delay": 900}})
	m.data["selected"] = "🇯🇵 01"
	selected := []string{}
	for _, marker := range m.homeMapLayout(100, 24).markers {
		if marker.selected {
			selected = append(selected, marker.name)
		}
	}
	if len(selected) != 1 || selected[0] != "🇯🇵 01" {
		t.Fatalf("distinct names with identical display labels were highlighted together: %v", selected)
	}
}

func TestHomeMapUnlocatedCurrentNodePreservesSizeAndBounds(t *testing.T) {
	rows := []domain.Object{}
	for i := 0; i < 20; i++ {
		rows = append(rows, domain.Object{"name": fmt.Sprintf("Opaque node %02d", i), "type": "Trojan", "status": "available", "delay": 130})
	}
	m := mapNodeModel(rows)
	m.data["selected"] = "Opaque node 03"
	layout := m.homeMapLayout(100, 24)
	if layout.collapsed != 0 || len(layout.markers) != 20 {
		t.Fatal("current unlocated marker was unnecessarily clustered")
	}
	found := false
	for _, marker := range layout.markers {
		if !marker.selected {
			continue
		}
		found = true
		if marker.radius != 3 || marker.y-marker.radius < float64(layout.unknownRow*4) || marker.y+marker.radius > float64(24*4-1) {
			t.Fatalf("unlocated current marker was resized or clipped: %+v", marker)
		}
	}
	if !found {
		t.Fatal("unlocated current node has no enlarged marker")
	}
}

func TestHomeMapLargeUnlocatedListsClusterWithoutLosingCurrentNode(t *testing.T) {
	for _, count := range []int{100, 200} {
		t.Run(fmt.Sprint(count), func(t *testing.T) {
			rows := []domain.Object{}
			for i := 0; i < count; i++ {
				rows = append(rows, domain.Object{"name": fmt.Sprintf("Opaque node %03d", i), "type": "Trojan", "status": "available", "delay": 130})
			}
			m := mapNodeModel(rows)
			m.data["selected"] = "Opaque node 000"
			start := time.Now()
			layout := m.homeMapLayout(100, 24)
			t.Logf("%d-node layout took %s", count, time.Since(start))
			total, selected := 0, 0
			for _, marker := range layout.markers {
				total += marker.count
				if marker.selected {
					selected++
					if marker.count != 1 || marker.radius != 3 {
						t.Errorf("current node became a cluster or changed size: %+v", marker)
					}
				}
			}
			if total != count || selected != 1 || layout.collapsed != count-len(layout.markers) {
				t.Fatalf("large list lost nodes or miscounted aggregation: total=%d selected=%d clustered=%d markers=%d", total, selected, layout.collapsed, len(layout.markers))
			}
		})
	}
}

func TestHomeMapLowColorAndPlainModesKeepFiveBandsReadable(t *testing.T) {
	for _, mode := range []string{"none", "8"} {
		for _, glyph := range []string{"ascii", "unicode"} {
			t.Run(mode+"/"+glyph, func(t *testing.T) {
				for level, latency := range []int{100, 200, 500, 1000, 1001} {
					m := mapNodeModel([]domain.Object{{"name": "香港01", "type": "Trojan", "status": "available", "delay": latency}})
					m.data["settings"] = domain.Object{"theme": "dark", "color_mode": mode, "glyph_mode": glyph}
					view := ansi.Strip(strings.Join(m.homeMap(100, 24), "\n"))
					if !strings.Contains(view, fmt.Sprint(level+1)) {
						t.Fatalf("%s %s loses latency band %d", mode, glyph, level+1)
					}
					legend := ansi.Strip(m.homeMapLegend(100))
					if !strings.Contains(legend, fmt.Sprint(level+1)+[]string{"≤100", "≤200", "≤500", "≤1000", ">1000"}[level]) {
						t.Fatalf("%s %s legend has no matching band %d: %s", mode, glyph, level+1, legend)
					}
				}
			})
		}
	}
}
