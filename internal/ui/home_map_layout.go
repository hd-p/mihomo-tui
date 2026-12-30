package ui

import (
	"math"
	"sort"

	"mihomo-tui/internal/domain"
)

type homeLayoutRegionNodes struct {
	region homeMapRegion
	rows   []domain.Object
	x, y   float64
}

// The map places actual nodes beside their country reference point. A bounded
// scatter keeps overlapping locations legible without turning them into remote
// callout grids or inventing a server city.
func (m *Model) homeMapLayout(width, height int) homeNodeMapLayout {
	width, height = max(2, width), max(2, height)
	rows := m.homeMapNodes()
	layout := homeNodeMapLayout{total: len(rows), geoHeight: height, unknownRow: -1, captionRow: -1, sourceRow: -1}
	_, currentNode := m.homeSelectedNode()
	current := domain.Str(currentNode["name"])
	byCountry := map[string]*homeLayoutRegionNodes{}
	unknown := []domain.Object{}
	for _, row := range rows {
		region, located := homeNodeRegion(domain.Str(row["name"]))
		if !located {
			unknown = append(unknown, row)
			continue
		}
		group := byCountry[region.code]
		if group == nil {
			group = &homeLayoutRegionNodes{region: region}
			byCountry[region.code] = group
		}
		group.rows = append(group.rows, row)
	}
	layout.unlocated = len(unknown)
	if height >= 8 {
		layout.geoHeight, layout.sourceRow = height-2, height-1
		if len(unknown) > 0 {
			layout.geoHeight, layout.captionRow, layout.unknownRow = height-5, height-5, height-4
		}
	} else if len(unknown) > 0 && height >= 6 {
		layout.geoHeight, layout.captionRow, layout.unknownRow = height-3, height-3, height-2
	}
	groups := make([]*homeLayoutRegionNodes, 0, len(byCountry))
	largest := 0
	for _, group := range byCountry {
		group.x, group.y = homeProject(group.region.lon, group.region.lat, width*2, layout.geoHeight*4)
		homeLayoutCurrentFirst(group.rows, current)
		groups = append(groups, group)
		largest = max(largest, len(group.rows))
	}
	sort.Slice(groups, func(i, j int) bool { return groups[i].region.code < groups[j].region.code })
	occupied := map[int]bool{}
	centers := map[int]bool{}
	overflow := []homeMapMarker{}
	add := func(marker homeMapMarker) {
		layout.markers = append(layout.markers, marker)
		for key := range homeScatterFootprint(marker, width, height) {
			occupied[key] = true
		}
		centers[homeScatterCenter(marker, width)] = true
	}
	// Current gets its geographic point first. Then each region gets a first
	// visible node before any one dense subscription uses the nearby cells.
	for _, group := range groups {
		for i, row := range group.rows {
			if domain.Str(row["name"]) != current || current == "" {
				continue
			}
			marker := homeScatterNode(row, current, group)
			if placed, ok := homeScatterFind(marker, width, layout.geoHeight, groups, i, occupied, centers); ok {
				add(placed)
			} else {
				layout.overflow++
				layout.overflowCurrent = true
			}
		}
	}
	for index := 0; index < largest; index++ {
		for _, group := range groups {
			if index >= len(group.rows) {
				continue
			}
			row := group.rows[index]
			if domain.Str(row["name"]) == current && current != "" {
				continue
			}
			marker := homeScatterNode(row, current, group)
			if placed, ok := homeScatterFind(marker, width, layout.geoHeight, groups, index, occupied, centers); ok {
				add(placed)
			} else {
				overflow = append(overflow, marker)
			}
		}
	}
	// Capacity is geographically bounded. Count only with a nearby ordinary
	// node of the same region; the current node always remains independent.
	for _, marker := range overflow {
		best, distance := -1, math.Inf(1)
		for i, existing := range layout.markers {
			if existing.country != marker.country || existing.selected {
				continue
			}
			d := math.Pow((existing.x-marker.anchorX)/2, 2) + math.Pow((existing.y-marker.anchorY)/2, 2)
			if d < distance {
				best, distance = i, d
			}
		}
		if best >= 0 {
			layout.markers[best].count++
			layout.markers[best].level = max(layout.markers[best].level, marker.level)
		} else {
			layout.overflow++
		}
	}
	if len(unknown) > 0 {
		homeLayoutCurrentFirst(unknown, current)
		firstRow, lastRow := 0, height-1
		if layout.unknownRow >= 0 {
			firstRow = layout.unknownRow
		}
		if layout.sourceRow >= 0 {
			lastRow = height - 3
		}
		unknownOverflow, unknownOverflowLevel := 0, 0
		for _, row := range unknown {
			marker := homeMapMarker{name: domain.Str(row["name"]), radius: 2, count: 1, level: homeNodeLatencyLevel(row)}
			marker.selected = marker.name == current && current != ""
			if marker.selected {
				marker.radius = 3
			}
			yOffset := 2.0
			if marker.selected {
				yOffset = 3
			}
			found := false
			for y := firstRow; y <= lastRow && !found; y++ {
				for x := 1; x < width-1 && !found; x += 2 {
					candidate := marker
					candidate.x, candidate.y = float64(x*2)+.5, float64(y*4)+yOffset
					if homeScatterFree(candidate, width, height, firstRow, lastRow, occupied, centers) {
						add(candidate)
						found = true
					}
				}
			}
			if !found {
				if marker.selected {
					layout.overflow++
					layout.overflowCurrent = true
				} else {
					unknownOverflow++
					unknownOverflowLevel = max(unknownOverflowLevel, marker.level)
				}
			}
		}
		if unknownOverflow > 0 {
			merged := false
			for i := len(layout.markers) - 1; i >= 0; i-- {
				if !layout.markers[i].located && !layout.markers[i].selected {
					layout.markers[i].count += unknownOverflow
					layout.markers[i].level = max(layout.markers[i].level, unknownOverflowLevel)
					merged = true
					break
				}
			}
			if !merged {
				layout.overflow += unknownOverflow
			}
		}
	}
	layout.collapsed = layout.total - layout.overflow - len(layout.markers)
	return layout
}

func homeLayoutCurrentFirst(rows []domain.Object, current string) {
	sort.SliceStable(rows, func(i, j int) bool {
		ic, jc := current != "" && domain.Str(rows[i]["name"]) == current, current != "" && domain.Str(rows[j]["name"]) == current
		if ic != jc {
			return ic
		}
		return domain.Str(rows[i]["name"]) < domain.Str(rows[j]["name"])
	})
}

func homeScatterNode(row domain.Object, current string, group *homeLayoutRegionNodes) homeMapMarker {
	name := domain.Str(row["name"])
	marker := homeMapMarker{name: name, country: group.region.code, x: group.x, y: group.y, anchorX: group.x, anchorY: group.y, radius: 2, count: 1, level: homeNodeLatencyLevel(row), selected: name == current && current != "", located: true}
	if marker.selected {
		marker.radius = 3
	}
	return marker
}

func homeScatterCenter(marker homeMapMarker, width int) int {
	return int(math.Round(marker.y))/4*width + int(math.Round(marker.x))/2
}

// Use what is actually painted: ordinary markers have one diamond cell; the
// larger current marker also protects its subdued silhouette.
func homeScatterFootprint(marker homeMapMarker, width, height int) map[int]bool {
	cells := map[int]bool{}
	if marker.selected {
		for key := range homeMarkerCells(marker, width, height) {
			cells[key] = true
		}
	}
	key := homeScatterCenter(marker, width)
	if key >= 0 && key < width*height {
		cells[key] = true
	}
	return cells
}

func homeScatterFree(marker homeMapMarker, width, height, firstRow, lastRow int, occupied, centers map[int]bool) bool {
	cx, cy := int(math.Round(marker.x))/2, int(math.Round(marker.y))/4
	if cx < 0 || cx >= width || cy < firstRow || cy > lastRow {
		return false
	}
	if marker.selected && (math.Ceil(marker.x-marker.radius) < 0 || math.Floor(marker.x+marker.radius) >= float64(width*2) || math.Ceil(marker.y-marker.radius) < float64(firstRow*4) || math.Floor(marker.y+marker.radius) >= float64((lastRow+1)*4)) {
		return false
	}
	for key := range homeScatterFootprint(marker, width, height) {
		if key/width < firstRow || key/width > lastRow || occupied[key] {
			return false
		}
	}
	// Horizontal neighbors need a quiet cell between them. Vertical distance
	// naturally has twice the physical pitch in the terminal font profile.
	for _, x := range []int{cx - 1, cx, cx + 1} {
		if x >= 0 && x < width && centers[cy*width+x] {
			return false
		}
	}
	return true
}

func homeScatterFind(marker homeMapMarker, width, height int, groups []*homeLayoutRegionNodes, index int, occupied, centers map[int]bool) (homeMapMarker, bool) {
	ax, ay := marker.anchorX/2, marker.anchorY/4
	desiredX, desiredY := ax, ay
	if index > 0 && !marker.selected {
		seed := 0
		for _, r := range marker.country {
			seed = seed*31 + int(r)
		}
		angle := float64(seed%360)*math.Pi/180 + float64(index)*2.399963229728653
		radius := min(3.1, math.Sqrt(float64(index))*.95)
		desiredX += math.Cos(angle) * radius * 1.45
		desiredY += math.Sin(angle) * radius * .65
	}
	best, bestScore, found := marker, math.Inf(1), false
	for y := max(0, int(math.Floor(ay))-2); y <= min(height-1, int(math.Ceil(ay))+2); y++ {
		for x := max(0, int(math.Floor(ax))-5); x <= min(width-1, int(math.Ceil(ax))+5); x++ {
			if math.Abs(float64(x)-ax) > 5 || math.Abs(float64(y)-ay) > 2 {
				continue
			}
			candidate := marker
			candidate.x, candidate.y = float64(x*2)+.5, float64(y*4)+1.5
			if !homeScatterFree(candidate, width, height, 0, height-1, occupied, centers) {
				continue
			}
			own := math.Pow(float64(x)-ax, 2) + math.Pow((float64(y)-ay)*2, 2)
			target := math.Pow(float64(x)-desiredX, 2) + math.Pow((float64(y)-desiredY)*2, 2)
			score := own*.35 + target
			// A nearby region's territory is expensive to borrow: this keeps
			// Singapore below Hong Kong, and Korea west of Japan.
			for _, group := range groups {
				if group.region.code == marker.country {
					continue
				}
				other := math.Pow(float64(x)-group.x/2, 2) + math.Pow((float64(y)-group.y/4)*2, 2)
				score += max(0, own-other) * 4
			}
			if marker.selected {
				score = own
			}
			if score < bestScore {
				best, bestScore, found = candidate, score, true
			}
		}
	}
	return best, found
}
