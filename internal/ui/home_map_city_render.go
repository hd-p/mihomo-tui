package ui

import (
	"fmt"
	"math"
	"math/bits"
	"sort"
	"strings"
	"sync"

	"github.com/charmbracelet/x/ansi"
)

var homeCityLandCache sync.Map

// Keep the sea empty and the continents continuous. The original geographic
// polygons are rasterized at Braille resolution, rather than enlarged cells.
func homeCityLand(width, height int) []byte {
	key := [2]int{width, height}
	if cached, ok := homeCityLandCache.Load(key); ok {
		return cached.([]byte)
	}
	_ = homeTerrainBounds(width, height, homeWorldBounds)
	pw, ph := width*2, height*4
	land := make([]bool, pw*ph)
	for _, polygon := range homeBoundsLandPolygons {
		for ri, ring := range polygon {
			points := make([][2]float64, len(ring))
			lo, hi := math.Inf(1), math.Inf(-1)
			for i, point := range ring {
				points[i][0], points[i][1] = homeProjectBounds(point[0], point[1], pw, ph, homeWorldBounds)
				lo, hi = min(lo, points[i][1]), max(hi, points[i][1])
			}
			for y := max(0, int(math.Ceil(lo-.5))); y <= min(ph-1, int(math.Floor(hi-.5))); y++ {
				intersections := []float64{}
				for i := 0; i+1 < len(points); i++ {
					a, b, sy := points[i], points[i+1], float64(y)+.5
					if (a[1] <= sy && b[1] > sy) || (b[1] <= sy && a[1] > sy) {
						intersections = append(intersections, a[0]+(sy-a[1])/(b[1]-a[1])*(b[0]-a[0]))
					}
				}
				sort.Float64s(intersections)
				for i := 0; i+1 < len(intersections); i += 2 {
					for x := max(0, int(math.Ceil(intersections[i]))); x <= min(pw-1, int(math.Floor(intersections[i+1]))); x++ {
						land[y*pw+x] = ri == 0
					}
				}
			}
		}
	}
	mask := make([]byte, width*height)
	for y := 0; y < ph; y++ {
		for x := 0; x < pw; x++ {
			if land[y*pw+x] {
				mask[y/4*width+x/2] |= homeCityDot(x, y)
			}
		}
	}
	result, _ := homeCityLandCache.LoadOrStore(key, mask)
	return result.([]byte)
}

func homeCityDot(x, y int) byte {
	return [4][2]byte{{1, 8}, {2, 16}, {4, 32}, {64, 128}}[y%4][x%2]
}

func (m *Model) homeCityView(width, geoH int) *homeAtlasView {
	v := &homeAtlasView{width: width, height: geoH + 1, bounds: homeWorldBounds, cells: make([]homeAtlasCell, width*(geoH+1)), occupied: map[int]bool{}, points: map[string][2]int{}}
	p := m.colors()
	land, coast := "#192C35", "#48636E"
	if p.bg == "#F7F8FC" {
		land, coast = "#D5DFE4", "#718C9B"
	} else if p.primary == "153" || p.primary == "4" || p.plain {
		land, coast = p.low, p.muted
	}
	for key := range v.cells {
		v.cells[key] = homeAtlasCell{text: " "}
	}
	fill := homeCityLand(width, geoH)
	for key, terrain := range homeTerrainBounds(width, geoH, homeWorldBounds) {
		cell := homeAtlasCell{text: " "}
		if bits.OnesCount8(fill[key]) >= 5 && !p.plain && !m.ascii() {
			cell.bg = land
		} else if fill[key] != 0 {
			cell.text, cell.fg = string(rune(0x2800)+rune(fill[key])), land
		}
		if terrain.coast != 0 {
			cell.text, cell.fg = string(rune(0x2800)+rune(terrain.coast)), coast
		}
		if m.ascii() || p.plain {
			cell.text, cell.bg = " ", ""
			if fill[key] != 0 {
				cell.text, cell.fg = ".", p.border
			}
			if terrain.coast != 0 {
				cell.text, cell.fg = ":", p.muted
			}
		}
		v.cells[key] = cell
	}
	return v
}

func homeCityMarker(point homeCityPoint, width, height int) map[int]byte {
	paint := map[int]byte{}
	for y := max(0, int(math.Ceil(point.y-point.radius))); y <= min(height*4-1, int(math.Floor(point.y+point.radius))); y++ {
		for x := max(0, int(math.Ceil(point.x-point.radius))); x <= min(width*2-1, int(math.Floor(point.x+point.radius))); x++ {
			dx, dy := math.Abs(float64(x)-point.x), math.Abs(float64(y)-point.y)
			inside := dx+dy <= point.radius
			if point.node.level == 6 {
				inside = math.Abs(dx-dy) < .65 && max(dx, dy) <= point.radius
			} else if point.node.level == 0 {
				inside = dx+dy <= point.radius && dx+dy >= point.radius-.9
			}
			if inside {
				paint[y/4*width+x/2] |= homeCityDot(x, y)
			}
		}
	}
	return paint
}

// Reserve all marker cells before placing any text. A city label cannot
// erase a neighbouring node, even when many countries share a small region.
func (m *Model) homeCityReserve(v *homeAtlasView, groups []homeCityPlacedGroup) {
	for _, group := range groups {
		for _, point := range group.points {
			marker := homeCityMarker(point, v.width, v.height-1)
			if len(marker) == 0 || point.x < 0 || point.y < 0 || point.x >= float64(v.width*2) || point.y >= float64((v.height-1)*4) {
				v.hidden = append(v.hidden, point.node)
				continue
			}
			v.placed = append(v.placed, point.node)
			v.points[point.node.name] = [2]int{int(point.x / 2), int(point.y / 4)}
			for key := range marker {
				v.occupied[key] = true
			}
		}
	}
}

func (m *Model) homeCityRoute(v *homeAtlasView, groups []homeCityPlacedGroup) {
	for _, group := range groups {
		for _, point := range group.points {
			if !point.node.selected {
				continue
			}
			sx, sy := float64(v.width)*1.40, float64(v.height-1)*4+1
			curve := map[int]byte{}
			homeCurveCells(curve, v.width, v.height, sx, sy, point.x, point.y, max(sx, point.x)+float64(v.width)*.14, (sy+point.y)/2, .65)
			m.homeCityPaintLine(v, curve, m.colors().green)
			text := m.tr("◆ 本机 · 未定位", "* Local · Unlocated")
			if m.ascii() {
				text = m.tr("* 本机 · 未定位", "* Local · Unlocated")
			}
			x := min(max(0, int(sx/2)-1), max(0, v.width-ansi.StringWidth(text)))
			v.write(x, v.height-1, text, m.colors().green, m.colors().bg, false, true)
			return
		}
	}
}

func (m *Model) homeCityPaintLine(v *homeAtlasView, curve map[int]byte, color string) {
	for key, mask := range curve {
		if v.occupied[key] {
			continue
		}
		text := string(rune(0x2800) + rune(mask))
		if m.ascii() || m.colors().plain {
			text = "."
		}
		v.cells[key] = homeAtlasCell{text: text, fg: color}
	}
}

func (m *Model) homeCityPaint(v *homeAtlasView, groups []homeCityPlacedGroup) {
	// Different colours cannot share a terminal cell; the layout separates
	// marker cells. Same-colour contributions are combined at dot resolution.
	paint := map[int]byte{}
	for _, group := range groups {
		for _, point := range group.points {
			for key, mask := range homeCityMarker(point, v.width, v.height-1) {
				paint[key] |= mask
				bg := ""
				if point.node.selected {
					bg = m.colors().onGreen
				}
				v.cells[key] = homeAtlasCell{text: string(rune(0x2800) + rune(paint[key])), fg: m.homeNodeColor(point.node.level), bg: bg, bold: point.node.selected}
			}
			// A crisp single-cell diamond/cross is readable in SSH fonts;
			// dot-level geometry provides the larger current-node surround.
			bg := ""
			if point.node.selected {
				bg = m.colors().onGreen
			}
			v.write(int(point.x/2), int(point.y/4), m.homeAtlasSymbol(point.node), m.homeNodeColor(point.node.level), bg, point.node.selected, true)
		}
	}
}

type homeCityLabel struct {
	x, y, width, height int
	group               homeCityPlacedGroup
	text                string
}

func (m *Model) homeCityLabels(v *homeAtlasView, groups []homeCityPlacedGroup) []homeCityLabel {
	labels := []homeCityLabel{}
	for _, group := range groups {
		available := 0
		for _, node := range group.group.nodes {
			if node.level > 0 && node.level < 6 {
				available++
			}
		}
		title := group.group.title
		if m.tr("zh", "en") == "en" {
			title = group.group.code
			if group.group.reference {
				title += " Ref"
			} else if group.group.subtitle != "" {
				title += " " + group.group.subtitle
			}
		}
		text := fmt.Sprintf("%s %d/%d", title, available, len(group.group.nodes))
		length := ansi.StringWidth(text)
		h := 1
		if group.group.subtitle != "" && group.group.code == "HK" && !group.group.reference {
			h = 2
		}
		ax, ay := int(math.Round(group.cx/2)), int(math.Round(group.cy/4))
		bestX, bestY, best := -1, -1, math.Inf(1)
		for y := 0; y < v.height-h-1; y++ {
			for x := 1; x+length < v.width; x++ {
				if !homeSingleFreeLabel(v, x, y, length, h) {
					continue
				}
				nx := max(float64(x), min(float64(x+length-1), float64(ax)))
				score := math.Pow(nx-float64(ax), 2) + math.Pow(float64(y-ay)*2.44, 2)
				// In crowded East Asia, explicit side preferences keep the
				// labels readable while their short leaders retain geography.
				if group.group.code == "KR" && x > ax || group.group.code == "JP" && x < ax || group.group.code == "HK" && !group.group.reference && x < ax || group.group.code == "SG" && !group.group.reference && x < ax {
					score += 40
				}
				if group.group.reference && y > ay {
					score += 12
				}
				if group.group.code == "US" && !group.group.reference && y < ay {
					score += 12
				}
				if score < best {
					bestX, bestY, best = x, y, score
				}
			}
		}
		if bestX < 0 {
			continue
		}
		color := m.colors().text
		if group.group.reference {
			color = m.colors().muted
		}
		v.write(bestX, bestY, text, color, m.colors().bg, false, true)
		if h == 2 {
			v.write(bestX, bestY+1, group.group.subtitle, m.colors().muted, m.colors().bg, false, true)
		}
		labels = append(labels, homeCityLabel{bestX, bestY, length, h, group, text})
	}
	return labels
}

func (m *Model) homeCityLeaders(v *homeAtlasView, labels []homeCityLabel) {
	for _, label := range labels {
		group := label.group
		tx := max(float64(label.x*2), min(float64((label.x+label.width)*2), group.cx))
		ty := float64(label.y*4 + 2)
		curve := map[int]byte{}
		homeCurveCells(curve, v.width, v.height-1, group.cx, group.cy, tx, ty, (group.cx+tx)/2, (group.cy+ty)/2, .45)
		m.homeCityPaintLine(v, curve, m.homeSingleLeadColor())
	}
}

func (m *Model) homeCityCurrentLabel(v *homeAtlasView, groups []homeCityPlacedGroup) {
	for _, group := range groups {
		for _, point := range group.points {
			if !point.node.selected {
				continue
			}
			text := " " + m.nodeEllipsis(homeMapNodeLabel(point.node.name), min(22, max(8, v.width/5))) + m.tr(" · 使用中 ", " · Active ")
			width := ansi.StringWidth(text)
			px, py := int(point.x/2), int(point.y/4)
			for _, dy := range []int{-2, 2, -3, 3, 0} {
				for _, x := range []int{px - width - 3, px + 3} {
					if homeSingleFreeLabel(v, x, py+dy, width, 1) {
						v.write(x, py+dy, text, m.colors().green, m.colors().onGreen, true, true)
						return
					}
				}
			}
		}
	}
}

func (m *Model) homeCityMap(width, height int) ([]string, int) {
	if width < 1 || height < 1 {
		return nil, 0
	}
	if height < 4 {
		return []string{clip(m.tr("世界地图 · 空间不足", "World map · More space needed"), width)}, 0
	}
	nodes := m.homeAtlasNodes()
	geoH := max(1, min(height-3, max(5, int(math.Round(float64(width)*.409/2.55)))))
	v := m.homeCityView(width, geoH)
	groups := homeCityLayout(homeCityGroups(nodes), width, geoH)
	m.homeCityReserve(v, groups)
	m.homeCityRoute(v, groups)
	m.homeCityCurrentLabel(v, groups)
	labels := m.homeCityLabels(v, groups)
	m.homeCityLeaders(v, labels)
	m.homeCityPaint(v, groups)
	lines := m.homeAtlasViewLines(v)
	blank := strings.Repeat(" ", width)
	spare := max(0, height-2-len(lines))
	top := make([]string, spare/2)
	for i := range top {
		top[i] = blank
	}
	lines = append(top, lines...)
	for i := spare / 2; i < spare; i++ {
		lines = append(lines, blank)
	}
	lines = append(lines, m.homeSingleLegend(width), m.homeSingleSourceNote(nodes, len(v.placed), width))
	return lines, len(v.placed)
}
