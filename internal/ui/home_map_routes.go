package ui

import (
	"fmt"
	"math"
	"sort"
	"strings"

	"github.com/charmbracelet/x/ansi"
)

type homeMapCaption struct {
	x, y           int
	text           string
	current, local bool
	region         bool
}

type homeMapScene struct {
	active, other map[int]byte
	leaders       map[int]byte
	pins          map[int]bool
	captions      []homeMapCaption
	sourceKey     int
}

// The approved local point and curves are a schematic, not measured geography.
func (m *Model) homeMapScene(width, height int, layout homeNodeMapLayout) homeMapScene {
	scene := homeMapScene{active: map[int]byte{}, other: map[int]byte{}, leaders: map[int]byte{}, pins: map[int]bool{}, sourceKey: -1}
	if width < 24 || layout.geoHeight < 2 {
		return scene
	}
	occupied := map[int]bool{}
	located := []homeMapMarker{}
	for _, marker := range layout.markers {
		for key := range homeScatterFootprint(marker, width, height) {
			occupied[key] = true
		}
		if marker.located {
			located = append(located, marker)
		}
	}
	sx, sy := float64(max(1, width/2)*2)+.5, float64(layout.sourceRow*4)+1.5
	if layout.sourceRow >= 0 {
		scene.sourceKey = layout.sourceRow*width + max(1, width/2)
		occupied[scene.sourceKey] = true
		text := clip(m.tr(" 本机（未定位） ", " Local (unlocated) "), max(1, width/2-2))
		scene.captions = append(scene.captions, homeMapCaption{x: max(1, width/2) + 2, y: layout.sourceRow, text: text, local: true})
	}
	featured := []homeMapMarker{}
	regions := map[string]bool{}
	referenceX := sx
	for _, marker := range located {
		if marker.selected {
			featured = append(featured, marker)
			regions[marker.country] = true
			referenceX = marker.anchorX
			break
		}
	}
	// Retain the sparse composition; every other actual node remains visible.
	sort.SliceStable(located, func(i, j int) bool {
		return math.Abs(located[i].anchorX-referenceX) > math.Abs(located[j].anchorX-referenceX)
	})
	otherCount := 0
	for _, marker := range located {
		if marker.selected || regions[marker.country] || otherCount == 2 {
			continue
		}
		featured = append(featured, marker)
		regions[marker.country] = true
		otherCount++
	}
	for _, marker := range featured {
		endX, endY := marker.x, marker.y
		bendX := (sx + endX) / 2
		bendY := min(sy, endY) - float64(layout.geoHeight*4)*.08
		gap, target := 3.1, scene.other
		if marker.selected {
			bendY = min(sy, endY) - float64(layout.geoHeight*4)*.2
			gap, target = 2.7, scene.active
		}
		bendY = max(0, min(float64(layout.geoHeight*4-1), bendY))
		if scene.sourceKey >= 0 {
			homeCurveCells(target, width, height, sx, sy, endX, endY, bendX, bendY, gap)
		}
	}
	for _, marker := range featured {
		if marker.selected {
			scene.addCaption(width, layout.geoHeight, occupied, marker, clip(homeMapNodeLabel(marker.name), min(26, width/3)), true, false)
		}
	}
	for _, marker := range featured {
		if !marker.selected {
			scene.addCaption(width, layout.geoHeight, occupied, marker, clip(homeMapNodeLabel(marker.name), min(22, width/3)), false, false)
		}
	}
	// Country captions explain the nearby points without introducing callout
	// boxes, a second location pin or long labels on every small node.
	counts, representatives := map[string]int{}, map[string]homeMapMarker{}
	for _, marker := range located {
		counts[marker.country] += marker.count
		if _, found := representatives[marker.country]; !found {
			representatives[marker.country] = marker
		}
	}
	codes := make([]string, 0, len(representatives))
	for code := range representatives {
		codes = append(codes, code)
	}
	sort.Strings(codes)
	for _, code := range codes {
		name := code
		for _, region := range homeMapRegions {
			if region.code == code {
				name = m.tr(strings.Split(region.names, "|")[0], code)
				break
			}
		}
		before := len(scene.captions)
		scene.addCaption(width, layout.geoHeight, occupied, representatives[code], fmt.Sprintf("%s %d", name, counts[code]), false, false)
		if len(scene.captions) > before {
			scene.captions[len(scene.captions)-1].region = true
		}
	}
	return scene
}

func (scene *homeMapScene) addCaption(width, height int, occupied map[int]bool, marker homeMapMarker, text string, current, local bool) {
	if text == "" {
		return
	}
	text = " " + text + " "
	length := ansi.StringWidth(text)
	cx, cy := int(math.Round(marker.x))/2, int(math.Round(marker.y))/4
	separation := int(math.Ceil(marker.radius/2)) + 1
	for _, offset := range []int{1, -1, 0, 2, -2, 3, -3, 4, -4} {
		for _, x := range []int{cx + separation, cx - separation - length} {
			y := cy + offset
			if x < 0 || x+length > width || y < 0 || y >= height {
				continue
			}
			free := true
			for cell := x; cell < x+length; cell++ {
				if occupied[y*width+cell] {
					free = false
					break
				}
			}
			if !free {
				continue
			}
			for cell := x; cell < x+length; cell++ {
				occupied[y*width+cell] = true
			}
			scene.captions = append(scene.captions, homeMapCaption{x: x, y: y, text: text, current: current, local: local})
			return
		}
	}
}

func homeCurveCells(cells map[int]byte, width, height int, sx, sy, ex, ey, bx, by, gap float64) {
	dots := [4][2]byte{{1, 8}, {2, 16}, {4, 32}, {64, 128}}
	put := func(x, y float64) {
		ix, iy := int(math.Round(x)), int(math.Round(y))
		if ix >= 0 && ix < width*2 && iy >= 0 && iy < height*4 {
			cells[iy/4*width+ix/2] |= dots[iy%4][ix%2]
		}
	}
	put(sx, sy)
	px, py, remaining := sx, sy, gap
	for i := 1; i <= 500; i++ {
		t := float64(i) / 500
		x := (1-t)*(1-t)*sx + 2*(1-t)*t*bx + t*t*ex
		y := (1-t)*(1-t)*sy + 2*(1-t)*t*by + t*t*ey
		dx, dy := x-px, y-py
		distance := math.Hypot(dx, dy)
		position := 0.0
		for distance-position >= remaining {
			position += remaining
			put(px+dx*position/distance, py+dy*position/distance)
			remaining = gap
		}
		remaining -= distance - position
		px, py = x, y
	}
	put(ex, ey)
}

func (m *Model) homeMapPathLegend(width int) string {
	p := m.colors()
	active, other, node := "━━", "┄┄", "◆"
	if m.ascii() {
		active, other, node = "--", "..", "*"
	}
	parts := []string{m.dim(m.tr("世界视图", "World view")), m.dim(node + " " + m.tr("节点 · 地区分布", "Nodes · Regions")),
		m.style(p.green, "").Render(active) + m.tr(" 当前连接", " Current"),
		m.style(p.muted, "").Render(other) + m.tr(" 其他节点（示意）", " Other nodes (schematic)")}
	return clip(strings.Join(parts, "   "), width)
}
