package ui

import (
	"fmt"
	"math"
	"sort"
	"strings"

	"github.com/charmbracelet/x/ansi"
	"mihomo-tui/internal/domain"
)

type homeAtlasNode struct {
	name, id, code, region string
	positionSource         string
	lon, lat               float64
	level                  int
	selected, located      bool
	row                    domain.Object
}

type homeAtlasCell struct {
	text, fg, bg string
	bold         bool
}

type homeAtlasView struct {
	width, height int
	bounds        homeMapBounds
	cells         []homeAtlasCell
	occupied      map[int]bool
	placed        []homeAtlasNode
	hidden        []homeAtlasNode
	points        map[string][2]int
}

func (m *Model) homeAtlasNodes() []homeAtlasNode {
	_, selected := m.homeSelectedNode()
	current := domain.Str(selected["name"])
	counts := map[string]int{}
	rows := m.homeMapNodes()
	nodes := make([]homeAtlasNode, 0, len(rows))
	for _, row := range rows {
		name := domain.Str(row["name"])
		region, located, source := homeNodePosition(row)
		code, label, prefix := region.code, m.tr(strings.Split(region.names, "|")[0], region.code), region.code
		if !located {
			code, label, prefix = "?", m.tr("未定位", "Unlocated"), "N"
		}
		switch code {
		case "HK":
			prefix = "H"
		case "SG":
			prefix = "S"
		case "JP":
			prefix = "J"
		case "KR":
			prefix = "K"
		case "US":
			prefix = "U"
		}
		counts[code]++
		nodes = append(nodes, homeAtlasNode{name: name, id: fmt.Sprintf("%s%d", prefix, counts[code]), code: code, region: label, positionSource: source, lon: region.lon, lat: region.lat, level: homeNodeLatencyLevel(row), selected: name == current && current != "", located: located, row: row})
	}
	return nodes
}

func homeAtlasInBounds(node homeAtlasNode, bounds homeMapBounds) bool {
	return node.located && node.lon >= bounds.west && node.lon <= bounds.east && node.lat >= bounds.south && node.lat <= bounds.north
}

func (m *Model) homeAtlasSymbol(node homeAtlasNode) string {
	if node.level == 6 {
		if m.ascii() {
			return "x"
		}
		return "×"
	}
	if node.level == 0 {
		return "?"
	}
	if m.ascii() {
		return "*"
	}
	return "◆"
}

func (m *Model) homeAtlasNewView(width, height int, bounds homeMapBounds) *homeAtlasView {
	v := &homeAtlasView{width: width, height: height, bounds: bounds, cells: make([]homeAtlasCell, width*height), occupied: map[int]bool{}, points: map[string][2]int{}}
	p := m.colors()
	coast, land := "#698D99", "#263E48"
	if p.bg == "#F7F8FC" {
		coast, land = "#527888", "#CADADD"
	}
	if p.primary == "153" || p.primary == "4" || p.plain {
		coast, land = p.text, p.border
	}
	for key, cell := range homeTerrainBounds(width, height, bounds) {
		bits, color := cell.land, land
		if cell.coast != 0 {
			bits, color = cell.coast, coast
		}
		text := " "
		if bits != 0 {
			text = string(rune(0x2800) + rune(bits))
			if m.ascii() {
				text = "."
				if cell.coast != 0 {
					text = ":"
				}
			}
		}
		v.cells[key] = homeAtlasCell{text: text, fg: color}
	}
	return v
}

func (v *homeAtlasView) write(x, y int, text, fg, bg string, bold, reserve bool) {
	if y < 0 || y >= v.height || x < 0 || x >= v.width {
		return
	}
	text = clip(text, v.width-x)
	pos := x
	for _, r := range text {
		ch := string(r)
		size := ansi.StringWidth(ch)
		if size < 1 {
			continue
		}
		if pos+size > v.width {
			break
		}
		v.cells[y*v.width+pos] = homeAtlasCell{ch, fg, bg, bold}
		for off := 0; off < size; off++ {
			if off > 0 {
				v.cells[y*v.width+pos+off] = homeAtlasCell{text: "", fg: fg, bg: bg}
			}
			if reserve {
				v.occupied[y*v.width+pos+off] = true
			}
		}
		pos += size
	}
}

func (m *Model) homeAtlasPlace(v *homeAtlasView, nodes []homeAtlasNode) {
	ordered := append([]homeAtlasNode{}, nodes...)
	sort.SliceStable(ordered, func(i, j int) bool {
		if ordered[i].selected != ordered[j].selected {
			return ordered[i].selected
		}
		return ordered[i].name < ordered[j].name
	})
	for _, node := range ordered {
		if !homeAtlasInBounds(node, v.bounds) {
			continue
		}
		px, py := homeProjectBounds(node.lon, node.lat, v.width*2, v.height*4, v.bounds)
		ax, ay := px/2, py/4
		label := m.homeAtlasSymbol(node) + node.id
		length := ansi.StringWidth(label)
		bestX, bestY, bestScore := -1, -1, math.Inf(1)
		firstY, lastY := max(0, int(math.Floor(ay))-3), min(v.height-1, int(math.Ceil(ay))+3)
		firstX, lastX := max(0, int(math.Floor(ax))-8), min(v.width-length, int(math.Ceil(ax))+8)
		gap := 1
		usBand := false
		if v.bounds == homeWorldBounds && node.code == "US" && v.width >= 50 {
			// The US can hold four labelled points across its real longitudes.
			// Keep them on its latitude band instead of drifting into Canada.
			west, _ := homeProjectBounds(-125, 39, v.width*2, v.height*4, v.bounds)
			east, _ := homeProjectBounds(-67, 39, v.width*2, v.height*4, v.bounds)
			firstX, lastX = max(firstX, int(math.Ceil(west/2))), min(lastX, int(math.Floor(east/2)))
			firstY, lastY = int(math.Round(ay)), int(math.Round(ay))
			gap = 0
			usBand = true
		}
		for y := firstY; y <= lastY; y++ {
			for x := firstX; x <= lastX; x++ {
				if usBand && (x-firstX)%length != 0 {
					continue
				}
				free := true
				for col := max(0, x-gap); col < min(v.width, x+length+gap); col++ {
					if v.occupied[y*v.width+col] {
						free = false
						break
					}
				}
				if node.selected {
					for yy := max(0, y-1); yy <= min(v.height-1, y+1); yy++ {
						if v.occupied[yy*v.width+x] {
							free = false
						}
					}
				}
				if !free {
					continue
				}
				dx, dy := float64(x)-ax, (float64(y)-ay)*2
				score := dx*dx + dy*dy
				// Do not borrow the nearby country's location just to pack labels.
				for _, other := range nodes {
					if other.code == node.code || !homeAtlasInBounds(other, v.bounds) {
						continue
					}
					ox, oy := homeProjectBounds(other.lon, other.lat, v.width*2, v.height*4, v.bounds)
					otherD := math.Pow(float64(x)-ox/2, 2) + math.Pow((float64(y)-oy/4)*2, 2)
					score += max(0, dx*dx+dy*dy-otherD) * 3
				}
				if score < bestScore {
					bestX, bestY, bestScore = x, y, score
				}
			}
		}
		if bestX < 0 {
			v.hidden = append(v.hidden, node)
			continue
		}
		v.points[node.name] = [2]int{bestX, bestY}
		v.placed = append(v.placed, node)
		bg := ""
		if node.selected {
			bg = m.colors().onGreen
		}
		if usBand && bestY+1 < v.height {
			v.write(bestX, bestY, m.homeAtlasSymbol(node), m.homeNodeColor(node.level), bg, node.selected, true)
			v.write(bestX, bestY+1, node.id, m.homeNodeColor(node.level), bg, node.selected, true)
		} else {
			v.write(bestX, bestY, label, m.homeNodeColor(node.level), bg, node.selected, true)
		}
		if node.selected {
			marker := homeMapMarker{x: float64(bestX*2) + .5, y: float64(bestY*4) + 1.5, radius: 3, selected: true, level: node.level}
			for key, paint := range homeMarkerCells(marker, v.width, v.height) {
				if !v.occupied[key] && !m.ascii() && !m.colors().plain {
					v.cells[key] = homeAtlasCell{text: string(rune(0x2800) + rune(paint.fill)), fg: m.homeNodeHaloColor(node.level)}
				}
			}
			for yy := max(0, bestY-1); yy <= min(v.height-1, bestY+1); yy++ {
				v.occupied[yy*v.width+bestX] = true
			}
		}
	}
}

func (m *Model) homeAtlasRegionAnchors(v *homeAtlasView, nodes []homeAtlasNode) {
	groups := map[string][]homeAtlasNode{}
	codes := []string{}
	for _, node := range nodes {
		if homeAtlasInBounds(node, v.bounds) {
			if _, ok := groups[node.code]; !ok {
				codes = append(codes, node.code)
			}
			groups[node.code] = append(groups[node.code], node)
		}
	}
	sort.Strings(codes)
	for _, code := range codes {
		group := groups[code]
		node := group[0]
		px, py := homeProjectBounds(node.lon, node.lat, v.width*2, v.height*4, v.bounds)
		ax, ay := min(v.width-1, int(math.Round(px))/2), min(v.height-1, int(math.Round(py))/4)
		available := 0
		for _, n := range group {
			if n.level > 0 && n.level < 6 {
				available++
			}
		}
		text := fmt.Sprintf("%s %d/%d", node.region, available, len(group))
		if v.bounds == homeEastAsiaBounds {
			prefix := strings.TrimRight(node.id, "0123456789")
			text = node.region + " " + prefix
		}
		length := ansi.StringWidth(text)
		// The label links to the fixed geographic reference, never to a moved
		// representative from another country.
		found := false
		for _, dy := range []int{-1, 1, -2, 2, 0} {
			for _, x := range []int{ax + 2, ax - length - 2} {
				y := ay + dy
				if x < 0 || x+length > v.width || y < 0 || y >= v.height {
					continue
				}
				free := true
				for xx := x; xx < x+length; xx++ {
					if v.occupied[y*v.width+xx] {
						free = false
					}
				}
				if !free {
					continue
				}
				v.write(x, y, text, m.colors().text, "", true, true)
				target := x
				if x < ax {
					target = x + length - 1
				}
				homeAtlasLine(v, ax, ay, target, y, m.colors().muted)
				found = true
				break
			}
			if found {
				break
			}
		}
		if !v.occupied[ay*v.width+ax] {
			v.write(ax, ay, "+", m.colors().primary, "", false, true)
		}
	}
}

func homeAtlasLine(v *homeAtlasView, sx, sy, ex, ey int, color string) {
	steps := max(absInt(ex-sx), absInt(ey-sy))
	for i := 0; i <= steps; i++ {
		t := 0.0
		if steps > 0 {
			t = float64(i) / float64(steps)
		}
		x, y := int(math.Round(float64(sx)+float64(ex-sx)*t)), int(math.Round(float64(sy)+float64(ey-sy)*t))
		key := y*v.width + x
		if x >= 0 && x < v.width && y >= 0 && y < v.height && !v.occupied[key] {
			v.cells[key] = homeAtlasCell{text: "·", fg: color}
		}
	}
}

func (m *Model) homeAtlasViewLines(v *homeAtlasView) []string {
	lines := make([]string, v.height)
	for y := 0; y < v.height; y++ {
		var line strings.Builder
		for x := 0; x < v.width; x++ {
			cell := v.cells[y*v.width+x]
			if cell.text == "" {
				continue
			}
			line.WriteString(m.style(cell.fg, cell.bg).Bold(cell.bold).Render(cell.text))
		}
		lines[y] = pad(line.String(), v.width)
	}
	return lines
}

func (m *Model) homeAtlas(width, height int) ([]string, int) {
	nodes := m.homeAtlasNodes()
	asia, outside := []homeAtlasNode{}, []homeAtlasNode{}
	for _, node := range nodes {
		if homeAtlasInBounds(node, homeEastAsiaBounds) {
			asia = append(asia, node)
		} else if node.located {
			outside = append(outside, node)
		}
	}
	zoom := len(asia) >= 4 && width >= 70 && height >= 18
	if !zoom {
		v := m.homeAtlasNewView(width, max(3, height-4), homeWorldBounds)
		m.homeAtlasPlace(v, nodes)
		m.homeAtlasRegionAnchors(v, nodes)
		m.homeAtlasConnections(v)
		lines := m.homeAtlasViewLines(v)
		lines = append(lines, m.homeAtlasStateLegend(width), m.dim(clip(fmt.Sprintf(m.tr("已显示%d/%d节点 · 地区名称推断 · 连接示意", "Shown%d/%d nodes · Label-based regions · Schematic connections"), len(v.placed), len(nodes)), width)))
		unknown := 0
		for _, node := range nodes {
			if !node.located {
				unknown++
			}
		}
		if unknown > 0 {
			lines[len(lines)-1] = m.dim(clip(fmt.Sprintf(m.tr("已显示%d/%d · 未定位%d · 节点页查看", "Shown%d/%d · %d unlocated · See Nodes"), len(v.placed), len(nodes), unknown), width))
		}
		return lines, len(v.placed)
	}
	leftW := max(30, (width-3)*46/100)
	rightW := width - leftW - 3
	bodyH := max(8, height-3)
	worldH := min(bodyH-5, max(5, int(math.Round(float64(leftW)*.409/2.5))))
	world := m.homeAtlasNewView(leftW, worldH, homeWorldBounds)
	m.homeAtlasPlace(world, outside)
	m.homeAtlasConnections(world)
	m.homeAtlasRegionAnchors(world, asia)
	regional := m.homeAtlasNewView(rightW, bodyH, homeEastAsiaBounds)
	m.homeAtlasPlace(regional, asia)
	m.homeAtlasRegionAnchors(regional, asia)
	m.homeAtlasConnections(regional)
	heading := pad(m.style(m.colors().text, "").Bold(true).Render(m.tr("全球分布 / 地区状态", "World / Region status")), leftW) + "   " + m.style(m.colors().primary, "").Bold(true).Render(m.tr("东亚放大 · 独立节点", "East Asia · Individual nodes"))
	lines := []string{clip(heading, width)}
	left := m.homeAtlasViewLines(world)
	left = append(left, m.style(m.colors().text, "").Bold(true).Render(clip(m.tr("地区可用/总数 · 节点延迟(ms)", "Available/total · Latency(ms)"), leftW)))
	left = append(left, m.homeAtlasStatusLines(nodes, leftW, bodyH-worldH-1)...)
	right := m.homeAtlasViewLines(regional)
	for i := 0; i < bodyH; i++ {
		l := ""
		if i < len(left) {
			l = left[i]
		}
		lines = append(lines, pad(l, leftW)+"   "+pad(right[i], rightW))
	}
	visible := len(world.placed) + len(regional.placed)
	note := fmt.Sprintf(m.tr("已显示 %d/%d 节点 · 地区参考位置；放大图重叠展开 · 连接示意", "Shown %d/%d nodes · Regional overlap offsets · Schematic connections"), visible, len(nodes))
	lines = append(lines, m.homeAtlasStateLegend(width), m.dim(clip(note, width)))
	return lines, visible
}

func (m *Model) homeAtlasStateLegend(width int) string {
	p := m.colors()
	current := m.tr("━ 当前连接", "━ Current")
	for _, node := range m.homeAtlasNodes() {
		if node.selected {
			current += " " + node.id
			break
		}
	}
	text := m.style(p.green, "").Render(current+m.tr("  ◆ 可用", "  ◆ Available")) + "  " + m.style(p.error, "").Render(m.tr("× 失败/超时", "× Failed/timeout")) + "  " + m.dim(m.tr("? 未测/异常", "? Untested/error"))
	for level, threshold := range []string{"≤100", "≤200", "≤500", "≤1000", ">1000"} {
		text += " " + m.style(m.homeNodeColor(level+1), "").Render(threshold)
	}
	text += " ms"
	return clip(text, width)
}

// Preserve the familiar current arc while making its endpoint an actual
// labelled node. The origin stays explicitly unlocated.
func (m *Model) homeAtlasConnections(v *homeAtlasView) {
	for _, node := range v.placed {
		if !node.selected {
			continue
		}
		point := v.points[node.name]
		sx, sy := max(0, v.width/2), v.height-1
		curve := map[int]byte{}
		homeCurveCells(curve, v.width, v.height, float64(sx*2)+.5, float64(sy*4)+1.5, float64(point[0]*2)+.5, float64(point[1]*4)+1.5, float64((sx + point[0])), float64(max(0, min(sy, point[1])-2)*4), 2.0)
		for key, bits := range curve {
			if !v.occupied[key] {
				text := string(rune(0x2800) + rune(bits))
				if m.ascii() {
					text = "."
				}
				v.cells[key] = homeAtlasCell{text: text, fg: m.colors().green}
			}
		}
		text := m.tr("本机（未定位）", "Local (unlocated)")
		length := ansi.StringWidth(text)
		for _, x := range []int{sx + 2, sx - length - 2, 0} {
			if x < 0 || x+length > v.width {
				continue
			}
			free := true
			for xx := x; xx < x+length; xx++ {
				if v.occupied[sy*v.width+xx] {
					free = false
				}
			}
			if free {
				v.write(x, sy, text, m.colors().muted, "", false, true)
				break
			}
		}
		break
	}
}
