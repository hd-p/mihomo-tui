package ui

import (
	"fmt"
	"math"
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
	"mihomo-tui/internal/domain"
)

func routeMapModel() *Model {
	m := mapNodeModel([]domain.Object{
		{"name": "新加坡02", "type": "Trojan", "status": "untested"},
		{"name": "日本01", "type": "Trojan", "status": "available", "delay": 180},
		{"name": "美国01", "type": "Trojan", "status": "available", "delay": 850},
	})
	m.data["selected"] = "新加坡02"
	return m
}

func TestHomeMapRestoresLocalAndFeaturedNodeLabels(t *testing.T) {
	m := routeMapModel()
	view := ansi.Strip(strings.Join(m.homeMap(100, 24), "\n"))
	for _, text := range []string{"本机", "新加坡02", "日本01", "美国01"} {
		if !strings.Contains(view, text) {
			t.Errorf("approved connection map omitted label %q", text)
		}
	}
	if strings.Count(view, "@") != 1 {
		t.Fatal("restored map lost its distinct current node")
	}
}

func TestHomeMapRestoresPathLegendWithoutInventingNodes(t *testing.T) {
	m := routeMapModel()
	m.page, m.width, m.height = 0, 200, 42
	view := ansi.Strip(m.renderHome())
	for _, text := range []string{"当前连接", "可用", "失败/超时", "示意", "≤100"} {
		if !strings.Contains(view, text) {
			t.Errorf("restored map omitted legend %q", text)
		}
	}
	for _, invented := range []string{"JP-02", "US-01", "SG-03", "38 ms", "2.4 MB/s"} {
		if strings.Contains(view, invented) {
			t.Errorf("restored map includes old illustrative node or traffic %q", invented)
		}
	}
}

func TestHomeMapCurvesReachMovedMarkersAndCaptionsNeverCoverNodes(t *testing.T) {
	for _, count := range []int{20, 100, 200} {
		for _, size := range [][2]int{{100, 24}, {60, 14}} {
			t.Run(fmt.Sprintf("%d/%dx%d", count, size[0], size[1]), func(t *testing.T) {
				rows := []domain.Object{}
				for i := 0; i < count; i++ {
					region := []string{"香港", "新加坡", "日本", "韩国", "美国"}[i%5]
					rows = append(rows, domain.Object{"name": fmt.Sprintf("%s%03d", region, i), "type": "Trojan", "status": "available", "delay": 100 + i})
				}
				m := mapNodeModel(rows)
				m.data["selected"] = "新加坡001"
				w, h := size[0], size[1]
				layout := m.homeMapLayout(w, h)
				scene := m.homeMapScene(w, h, layout)
				if scene.sourceKey < 0 || len(scene.active) < 10 || len(scene.other) < 10 {
					t.Fatalf("source or actual route dots missing: %d/%d/%d", scene.sourceKey, len(scene.active), len(scene.other))
				}
				occupied := map[int]bool{}
				for _, marker := range layout.markers {
					for cell := range homeScatterFootprint(marker, w, h) {
						occupied[cell] = true
					}
					if marker.selected {
						cell := int(math.Round(marker.y))/4*w + int(math.Round(marker.x))/2
						if scene.active[cell] == 0 {
							t.Fatal("current curve missed the relocated current marker")
						}
					}
				}
				if occupied[scene.sourceKey] {
					t.Fatal("illustrated source covers an actual node")
				}
				occupied[scene.sourceKey] = true
				otherCaptions := 0
				for _, caption := range scene.captions {
					if !caption.current && !caption.local && !caption.region {
						otherCaptions++
					}
					length := ansi.StringWidth(caption.text)
					limit := layout.geoHeight
					if caption.local {
						limit = h
						if caption.y < layout.geoHeight {
							t.Fatal("unlocated source caption is inside geographic world")
						}
					}
					if caption.x < 0 || caption.x+length > w || caption.y < 0 || caption.y >= limit {
						t.Fatal("caption extends outside map")
					}
					for x := caption.x; x < caption.x+length; x++ {
						cell := caption.y*w + x
						if occupied[cell] {
							t.Fatal("caption covers a node, local point or another caption")
						}
						occupied[cell] = true
					}
				}
				if otherCaptions > 2 {
					t.Fatal("too many secondary regions clutter the map")
				}
				for _, line := range m.homeMapWithLayout(w, h, layout) {
					if ansi.StringWidth(line) != w {
						t.Fatal("caption broke terminal-cell alignment")
					}
				}
			})
		}
	}
}
