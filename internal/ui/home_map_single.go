package ui

import (
	"fmt"
	"math"
	"sort"

	"github.com/charmbracelet/x/ansi"
)

type homeSinglePoint struct {
	node   homeAtlasNode
	x, y   int
	ax, ay float64
}

type homeSingleGroup struct {
	code, name string
	nodes      []homeAtlasNode
	ax, ay     float64
}

// homeSingleMap keeps one geographic viewport. The last map row is a source
// strip outside the projection, so an unlocated computer is never a map pin.
func (m *Model) homeSingleMap(width, height int) ([]string, int) {
	return m.homeCityMap(width, height)
}

func (m *Model) homeSingleView(width, geoH int) *homeAtlasView {
	v := &homeAtlasView{width: width, height: geoH + 1, bounds: homeWorldBounds, cells: make([]homeAtlasCell, width*(geoH+1)), occupied: map[int]bool{}, points: map[string][2]int{}}
	p := m.colors()
	coast, land := "#476673", "#20323D"
	if p.bg == "#F7F8FC" {
		coast, land = "#718C9B", "#D5DFE4"
	}
	if p.primary == "153" || p.primary == "4" || p.plain {
		coast, land = p.muted, p.border
	}
	for key := range v.cells {
		v.cells[key] = homeAtlasCell{text: " "}
	}
	for key, cell := range homeTerrainBounds(width, geoH, v.bounds) {
		bits, color := cell.coast, coast
		if bits == 0 && (key%width+2*(key/width))%3 == 0 {
			bits, color = cell.land, land
		}
		if bits == 0 {
			continue
		}
		text := string(rune(0x2800) + rune(bits))
		if m.ascii() {
			text = "."
			if cell.coast != 0 {
				text = ":"
			}
		}
		v.cells[key] = homeAtlasCell{text: text, fg: color}
	}
	return v
}

func homeSingleProject(node homeAtlasNode, width, geoH int) (float64, float64) {
	x, y := homeProjectBounds(node.lon, node.lat, width*2, geoH*4, homeWorldBounds)
	return min(float64(width-1), x/2), min(float64(geoH-1), y/4)
}

func homeSingleGroups(nodes []homeAtlasNode, width, geoH int) []homeSingleGroup {
	byCode := map[string]*homeSingleGroup{}
	for _, node := range nodes {
		if !homeAtlasInBounds(node, homeWorldBounds) {
			continue
		}
		group := byCode[node.code]
		if group == nil {
			group = &homeSingleGroup{code: node.code, name: node.region}
			byCode[node.code] = group
		}
		x, y := homeSingleProject(node, width, geoH)
		group.ax, group.ay = group.ax+x, group.ay+y
		group.nodes = append(group.nodes, node)
	}
	groups := make([]homeSingleGroup, 0, len(byCode))
	for _, group := range byCode {
		group.ax /= float64(len(group.nodes))
		group.ay /= float64(len(group.nodes))
		groups = append(groups, *group)
	}
	sort.Slice(groups, func(i, j int) bool {
		if groups[i].ay != groups[j].ay {
			return groups[i].ay < groups[j].ay
		}
		return groups[i].ax < groups[j].ax
	})
	return groups
}

func (m *Model) homeSinglePlace(v *homeAtlasView, nodes []homeAtlasNode, groups []homeSingleGroup) []homeSinglePoint {
	ordered := append([]homeAtlasNode{}, nodes...)
	sort.SliceStable(ordered, func(i, j int) bool {
		if ordered[i].selected != ordered[j].selected {
			return ordered[i].selected
		}
		return ordered[i].name < ordered[j].name
	})
	points := make([]homeSinglePoint, 0, len(ordered))
	for _, node := range ordered {
		if !homeAtlasInBounds(node, v.bounds) {
			continue
		}
		ax, ay := homeSingleProject(node, v.width, v.height-1)
		bestX, bestY, best := -1, -1, math.Inf(1)
		for y := max(0, int(math.Round(ay))-2); y <= min(v.height-2, int(math.Round(ay))+2); y++ {
			for x := max(0, int(math.Round(ax))-4); x <= min(v.width-1, int(math.Round(ax))+4); x++ {
				free := true
				for yy := max(0, y-1); yy <= min(v.height-2, y+1); yy++ {
					for xx := max(0, x-1); xx <= min(v.width-1, x+1); xx++ {
						if v.occupied[yy*v.width+xx] {
							free = false
						}
					}
				}
				if !free {
					continue
				}
				dx, dy := float64(x)-ax, (float64(y)-ay)*2
				distance := dx*dx + dy*dy
				score := distance
				// Penalize crossing a nearby country's anchor while retaining
				// the actual IP point as the origin of any small displacement.
				for _, group := range groups {
					if group.code == node.code {
						continue
					}
					other := math.Pow(float64(x)-group.ax, 2) + math.Pow((float64(y)-group.ay)*2, 2)
					score += max(0, distance-other) * 3
				}
				if score < best {
					bestX, bestY, best = x, y, score
				}
			}
		}
		if bestX < 0 {
			v.hidden = append(v.hidden, node)
			continue
		}
		v.occupied[bestY*v.width+bestX] = true
		v.points[node.name] = [2]int{bestX, bestY}
		v.placed = append(v.placed, node)
		points = append(points, homeSinglePoint{node: node, x: bestX, y: bestY, ax: ax, ay: ay})
	}
	return points
}

func (m *Model) homeSingleLeadColor() string {
	p := m.colors()
	if p.bg == "#F7F8FC" || p.primary == "153" || p.primary == "4" || p.plain {
		return p.border
	}
	return "#526D7A"
}

func (m *Model) homeSingleConnections(v *homeAtlasView, points []homeSinglePoint) {
	for _, point := range points {
		if !point.node.selected {
			continue
		}
		sx, sy := v.width*46/100, v.height-1
		curve := map[int]byte{}
		homeCurveCells(curve, v.width, v.height, float64(sx*2)+.5, float64(sy*4)+1.5, float64(point.x*2)+.5, float64(point.y*4)+1.5, float64(sx+point.x), float64(max(0, point.y-3)*4), 1.25)
		for key, bits := range curve {
			if v.occupied[key] {
				continue
			}
			text := string(rune(0x2800) + rune(bits))
			if m.ascii() {
				text = "."
			}
			v.cells[key] = homeAtlasCell{text: text, fg: m.colors().green, bold: true}
		}
		caption := m.tr("◎ 本机 · 未定位", "◎ Local · Unlocated")
		if m.ascii() {
			caption = m.tr("o 本机 · 未定位", "o Local · Unlocated")
		}
		start := max(0, min(v.width-ansi.StringWidth(caption), sx-ansi.StringWidth(caption)/2))
		v.write(start, sy, caption, m.colors().green, m.colors().bg, false, true)
		break
	}
}

func (m *Model) homeSinglePaintPoints(v *homeAtlasView, points []homeSinglePoint) {
	for _, point := range points {
		if !point.node.selected || m.ascii() || m.colors().plain {
			continue
		}
		marker := homeMapMarker{x: float64(point.x*2) + .5, y: float64(point.y*4) + 1.5, radius: 3, selected: true, level: point.node.level}
		for key, paint := range homeMarkerCells(marker, v.width, v.height-1) {
			if !v.occupied[key] {
				v.cells[key] = homeAtlasCell{text: string(rune(0x2800) + rune(paint.fill)), fg: m.homeNodeColor(point.node.level), bold: true}
			}
		}
	}
	for _, point := range points {
		v.write(point.x, point.y, m.homeAtlasSymbol(point.node), m.homeNodeColor(point.node.level), "", point.node.selected, true)
	}
}

func homeSingleFreeLabel(v *homeAtlasView, x, y, width, height int) bool {
	if x < 1 || y < 0 || x+width >= v.width || y+height > v.height-1 {
		return false
	}
	for yy := max(0, y-1); yy <= min(v.height-2, y+height); yy++ {
		for xx := max(0, x-1); xx <= min(v.width-1, x+width); xx++ {
			if v.occupied[yy*v.width+xx] {
				return false
			}
		}
	}
	return true
}

func (m *Model) homeSingleCurrentCaption(v *homeAtlasView, points []homeSinglePoint) {
	for _, point := range points {
		if !point.node.selected {
			continue
		}
		text := " " + clip(homeMapNodeLabel(point.node.name), min(20, max(6, v.width/5))) + " "
		length := ansi.StringWidth(text)
		for _, dy := range []int{0, -2, 2, -3, 3} {
			for _, x := range []int{point.x + 3, point.x - length - 3} {
				y := point.y + dy
				if !homeSingleFreeLabel(v, x, y, length, 1) {
					continue
				}
				v.write(x, y, text, m.colors().green, m.colors().onGreen, true, true)
				return
			}
		}
		return
	}
}

func (m *Model) homeSingleRegionLabels(v *homeAtlasView, groups []homeSingleGroup) {
	terrain := homeTerrainBounds(v.width, v.height-1, v.bounds)
	for _, group := range groups {
		available := 0
		for _, node := range group.nodes {
			if node.level > 0 && node.level < 6 {
				available++
			}
		}
		text := fmt.Sprintf("%s %d/%d", group.name, available, len(group.nodes))
		length := max(ansi.StringWidth(text), min(12, len(group.nodes)))
		bestX, bestY, best := -1, -1, math.Inf(1)
		ax, ay := int(math.Round(group.ax)), int(math.Round(group.ay))
		for y := max(0, ay-5); y <= min(v.height-3, ay+5); y++ {
			for x := max(1, ax-length-12); x <= min(v.width-length-1, ax+12); x++ {
				if !homeSingleFreeLabel(v, x, y, length, 2) {
					continue
				}
				nearX := max(float64(x), min(float64(x+length-1), group.ax))
				score := 2 * (math.Pow(nearX-group.ax, 2) + math.Pow((float64(y)-group.ay)*2, 2))
				for yy := y; yy < y+2; yy++ {
					for xx := x; xx < x+length; xx++ {
						if cell := terrain[yy*v.width+xx]; cell.land != 0 || cell.coast != 0 {
							score += 3
						}
					}
				}
				// Prefer different sides for the close East Asian anchors.
				if group.code == "JP" && x < ax || group.code == "KR" && x > ax || group.code == "HK" && x > ax || group.code == "SG" && y < ay {
					score += 18
				}
				if score < best {
					bestX, bestY, best = x, y, score
				}
			}
		}
		if bestX < 0 {
			continue
		}
		targetX := max(bestX, min(bestX+length-1, ax))
		homeAtlasLine(v, ax, ay, targetX, bestY, m.homeSingleLeadColor())
		v.write(bestX, bestY, pad(text, length), m.colors().text, m.colors().bg, true, true)
		for i, node := range group.nodes {
			if i >= 12 {
				break
			}
			grain := "▪"
			if m.ascii() {
				grain = "-"
			}
			v.write(bestX+i, bestY+1, grain, m.homeNodeColor(node.level), m.colors().bg, false, true)
		}
	}
}

func (m *Model) homeSingleLegend(width int) string {
	p := m.colors()
	line, available, failed, grain := "━", "◆", "×", "▪"
	if m.ascii() {
		line, available, failed, grain = "-", "*", "x", "#"
	}
	text := m.style(p.green, "").Render(line+" "+m.tr("当前连接（示意）", "Current (diagram)")) + "  " + m.style(p.text, "").Render(available+" "+m.tr("可用", "Available")) + "  " + m.style(m.homeNodeColor(6), "").Render(failed+" "+m.tr("失败/超时", "Failed/timeout")) + "  " + m.dim(m.tr("? 未测", "? Untested"))
	if width < 100 {
		text += "  " + m.dim(m.tr("低 ", "Low "))
		for level := 1; level <= 5; level++ {
			text += m.style(m.homeNodeColor(level), "").Render(grain)
		}
		return clip(text+" "+m.dim(m.tr("高", "High")), width)
	}
	for level, threshold := range []string{"≤100", "≤200", "≤500", "≤1000", ">1000"} {
		text += " " + m.style(m.homeNodeColor(level+1), "").Render(threshold)
	}
	return clip(text+" ms", width)
}

func (m *Model) homeSingleSourceNote(nodes []homeAtlasNode, visible, width int) string {
	unknown, ip, country, names := 0, 0, 0, 0
	for _, node := range nodes {
		if !homeAtlasInBounds(node, homeWorldBounds) {
			unknown++
			continue
		}
		switch node.positionSource {
		case "ip-offline":
			ip++
		case "country-reference":
			country++
		default:
			names++
		}
	}
	note := fmt.Sprintf(m.tr("已显示 %d/%d · IP离线估计 %d", "Shown %d/%d · Offline IP estimates %d"), visible, len(nodes), ip)
	if names > 0 {
		note += fmt.Sprintf(m.tr(" · 名称参考 %d", " · Name references %d"), names)
	}
	if country > 0 {
		note += fmt.Sprintf(m.tr(" · 国家参考 %d", " · Country references %d"), country)
	}
	if unknown > 0 {
		note += fmt.Sprintf(m.tr(" · 未定位 %d", " · Unlocated %d"), unknown)
	}
	if hidden := len(nodes) - visible - unknown; hidden > 0 {
		note += fmt.Sprintf(m.tr(" · 重叠未展开 %d", " · Unexpanded %d"), hidden)
	}
	return m.dim(clip(note, width))
}
