package ui

import (
	"math"
	"sort"
	"strings"

	"mihomo-tui/internal/domain"
)

type homeCityGroup struct {
	key, code, title, subtitle string
	reference                  bool
	nodes                      []homeAtlasNode
	lon, lat                   float64
}

type homeCityPoint struct {
	node   homeAtlasNode
	x, y   float64
	radius float64
}

type homeCityPlacedGroup struct {
	group          homeCityGroup
	ax, ay, cx, cy float64
	points         []homeCityPoint
}

// homeCityGroups changes only the display grouping. In particular, a country
// reference never acquires a city from a nearby IP result or a stale row field.
func homeCityGroups(nodes []homeAtlasNode) []homeCityGroup {
	byKey := map[string]*homeCityGroup{}
	for _, node := range nodes {
		if !homeAtlasInBounds(node, homeWorldBounds) {
			continue
		}
		code := strings.ToUpper(strings.TrimSpace(node.code))
		city := ""
		if node.positionSource == "ip-offline" {
			city = strings.TrimSpace(domain.Str(domain.Obj(node.row["location"])["city"]))
		}
		cityKey := strings.ToLower(city)
		key, title, subtitle := "pending:"+code, node.region+"·参考", ""
		if cityKey != "" {
			if code == "HK" && (cityKey == "central" || cityKey == "hong kong") {
				cityKey, city, subtitle = "hong-kong-display", "香港", "中环 / 市区"
			}
			switch code + ":" + cityKey {
			case "JP:shibuya city":
				city = "涩谷"
			case "KR:incheon":
				city = "仁川"
			case "SG:singapore":
				city = "新加坡"
			case "US:los angeles":
				city = "洛杉矶"
			}
			key, title = "city:"+code+":"+cityKey, city
			if code != "HK" && code != "SG" && node.region != "" {
				title = node.region + "·" + city
			}
		}
		group := byKey[key]
		if group == nil {
			group = &homeCityGroup{key: key, code: code, title: title, subtitle: subtitle, reference: cityKey == ""}
			byKey[key] = group
		}
		group.nodes = append(group.nodes, node)
	}
	groups := make([]homeCityGroup, 0, len(byKey))
	for _, group := range byKey {
		homeCitySortNodes(group.nodes)
		// Use the ordered rows for a stable mean, including its final bits.
		for _, node := range group.nodes {
			group.lon += node.lon
			group.lat += node.lat
		}
		group.lon /= float64(len(group.nodes))
		group.lat /= float64(len(group.nodes))
		// The first ordered row determines generic spelling, rather than the
		// order in which differently capitalized city names arrived.
		if !group.reference && group.subtitle == "" {
			first := group.nodes[0]
			city := strings.TrimSpace(domain.Str(domain.Obj(first.row["location"])["city"]))
			switch group.code + ":" + strings.ToLower(city) {
			case "JP:shibuya city":
				city = "涩谷"
			case "KR:incheon":
				city = "仁川"
			case "SG:singapore":
				city = "新加坡"
			case "US:los angeles":
				city = "洛杉矶"
			}
			group.title = city
			if group.code != "HK" && group.code != "SG" && first.region != "" {
				group.title = first.region + "·" + city
			}
		}
		groups = append(groups, *group)
	}
	sort.Slice(groups, func(i, j int) bool {
		if groups[i].reference != groups[j].reference {
			return !groups[i].reference
		}
		return groups[i].key < groups[j].key
	})
	return groups
}

func homeCitySortNodes(nodes []homeAtlasNode) {
	sort.SliceStable(nodes, func(i, j int) bool {
		a, b := nodes[i], nodes[j]
		if a.selected != b.selected {
			return a.selected
		}
		if a.name != b.name {
			return a.name < b.name
		}
		if a.id != b.id {
			return a.id < b.id
		}
		if a.lon != b.lon {
			return a.lon < b.lon
		}
		return a.lat < b.lat
	})
}

const homeCityDotAspect = .82

// All positions and radii use the map's 2 by 4 Braille dot grid. Normal
// centers fit a single terminal cell; the selected center has a 1.5x radius.
// The grid grows with city size instead of truncating a crowded group.
func homeCityLayout(groups []homeCityGroup, width, geoH int) []homeCityPlacedGroup {
	if width < 1 || geoH < 1 {
		return nil
	}
	placed := make([]homeCityPlacedGroup, len(groups))
	for i, group := range groups {
		group.nodes = append([]homeAtlasNode(nil), group.nodes...)
		homeCitySortNodes(group.nodes)
		ax, ay := homeProjectBounds(group.lon, group.lat, width*2, geoH*4, homeWorldBounds)
		placed[i] = homeCityPlacedGroup{group: group, ax: ax, ay: ay, points: homeCityPack(group.nodes)}
	}
	order := make([]int, len(placed))
	for i := range order {
		order[i] = i
	}
	sort.SliceStable(order, func(i, j int) bool {
		a, b := placed[order[i]].group, placed[order[j]].group
		aCurrent, bCurrent := len(a.nodes) > 0 && a.nodes[0].selected, len(b.nodes) > 0 && b.nodes[0].selected
		if aCurrent != bCurrent {
			return aCurrent
		}
		if a.reference != b.reference {
			return !a.reference
		}
		return a.key < b.key
	})
	var occupied []homeCityPoint
	cellOwners := map[int]bool{}
	for _, index := range order {
		group := &placed[index]
		if len(group.points) == 0 {
			continue
		}
		dx, dy := 0.0, 0.0
		if group.group.reference {
			switch group.group.code {
			case "HK":
				dx, dy = -8, -5
			case "SG":
				dx, dy = -10, -1
			case "JP":
				dx, dy = 6, 6
			}
		}
		group.cx, group.cy = homeCityPlaceCenter(*group, group.ax+dx, group.ay+dy, width, geoH, occupied, cellOwners)
		for i := range group.points {
			point := &group.points[i]
			point.x += group.cx
			point.y += group.cy
			occupied = append(occupied, *point)
			for key := range homeCityPointCells(*point, width, geoH) {
				cellOwners[key] = true
			}
		}
	}
	return placed
}

func homeCityPack(nodes []homeAtlasNode) []homeCityPoint {
	points := make([]homeCityPoint, len(nodes))
	positions := make([][2]float64, len(nodes))
	switch len(nodes) {
	case 0, 1:
	case 2:
		positions[1] = [2]float64{6, 0}
	case 3:
		positions[1], positions[2] = [2]float64{-4, 4}, [2]float64{4, 4}
	default:
		columns := int(math.Ceil(math.Sqrt(float64(len(nodes)))))
		stepY := 4.0
		if nodes[0].selected {
			stepY = 8
		}
		for i := range positions {
			row := i / columns
			positions[i] = [2]float64{float64((i%columns)*6 + (row%2)*2), float64(row) * stepY}
		}
	}
	meanX, meanY := 0.0, 0.0
	for _, point := range positions {
		meanX += point[0]
		meanY += point[1]
	}
	if len(nodes) > 0 {
		meanX /= float64(len(nodes))
		meanY /= float64(len(nodes))
	}
	if len(nodes) > 3 {
		sort.SliceStable(positions, func(i, j int) bool {
			a, b := positions[i], positions[j]
			da := math.Hypot((a[0]-meanX)*homeCityDotAspect, a[1]-meanY)
			db := math.Hypot((b[0]-meanX)*homeCityDotAspect, b[1]-meanY)
			if math.Abs(da-db) > 1e-9 {
				return da < db
			}
			if a[1] != b[1] {
				return a[1] < b[1]
			}
			return a[0] < b[0]
		})
	}
	for i, node := range nodes {
		radius := 1.5
		if node.selected {
			radius *= 1.5
		}
		points[i] = homeCityPoint{node: node, x: positions[i][0] - meanX, y: positions[i][1] - meanY, radius: radius}
	}
	return points
}

func homeCityPlaceCenter(group homeCityPlacedGroup, preferredX, preferredY float64, width, geoH int, occupied []homeCityPoint, cells map[int]bool) (float64, float64) {
	// Translating the first center onto a cell midpoint translates every
	// center onto that same dot lattice, retaining separate status colors.
	origin := group.points[0]
	baseX := math.Round((preferredX+origin.x-.5)/2)*2 + .5 - origin.x
	baseY := math.Round((preferredY+origin.y-1.5)/4)*4 + 1.5 - origin.y
	bestX, bestY, bestScore := baseX, baseY, math.Inf(1)
	for gy := -4; gy <= 4; gy++ {
		for gx := -9; gx <= 9; gx++ {
			cx, cy := baseX+float64(gx*2), baseY+float64(gy*4)
			if math.Hypot((cx-group.ax)*homeCityDotAspect, cy-group.ay) > 14 {
				continue
			}
			score := math.Pow((cx-preferredX)*homeCityDotAspect, 2) + math.Pow(cy-preferredY, 2)
			score += .05 * (math.Pow((cx-group.ax)*homeCityDotAspect, 2) + math.Pow(cy-group.ay, 2))
			for _, local := range group.points {
				point := local
				point.x += cx
				point.y += cy
				left, right := point.radius/homeCityDotAspect-point.x, point.x+point.radius/homeCityDotAspect-float64(width*2-1)
				top, bottom := point.radius-point.y, point.y+point.radius-float64(geoH*4-1)
				score += 1e7 * (max(0, left) + max(0, right) + max(0, top) + max(0, bottom))
				for _, other := range occupied {
					gap := math.Hypot((point.x-other.x)*homeCityDotAspect, point.y-other.y) - point.radius - other.radius
					if gap < 1-1e-9 {
						score += 1e6 * (1 - gap)
					}
				}
				for key := range homeCityPointCells(point, width, geoH) {
					if cells[key] {
						score += 1e5
					}
				}
			}
			if score < bestScore {
				bestX, bestY, bestScore = cx, cy, score
			}
		}
	}
	// Extremely small frames can have no room for the complete footprint.
	// Keep every identity available to the renderer, with its center in view.
	if math.IsInf(bestScore, 1) {
		return max(0, min(float64(width*2-1), group.ax)), max(0, min(float64(geoH*4-1), group.ay))
	}
	return bestX, bestY
}

func homeCityPointCells(point homeCityPoint, width, geoH int) map[int]bool {
	cells := map[int]bool{}
	for y := max(0, int(math.Floor(point.y-point.radius))); y <= min(geoH*4-1, int(math.Ceil(point.y+point.radius))); y++ {
		for x := max(0, int(math.Floor(point.x-point.radius/homeCityDotAspect))); x <= min(width*2-1, int(math.Ceil(point.x+point.radius/homeCityDotAspect))); x++ {
			if math.Abs(float64(x)-point.x)*homeCityDotAspect+math.Abs(float64(y)-point.y) <= point.radius+1e-9 {
				cells[y/4*width+x/2] = true
			}
		}
	}
	return cells
}
