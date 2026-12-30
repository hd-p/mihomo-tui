package ui

import (
	_ "embed"
	"encoding/json"
	"math"
	"sort"
	"strings"
	"sync"

	"github.com/charmbracelet/x/ansi"
	"mihomo-tui/internal/domain"
)

// homeLand is the retained Natural Earth public-domain geographic outline.
// It contains no live host or node coordinates.
//
//go:embed assets/home_land.json
var homeLand []byte

type homeTerrainCell struct{ coast, land, sea byte }

var homeTerrainCache sync.Map

func homeProject(lon, lat float64, width, height int) (float64, float64) {
	return (lon + 180) / 360 * float64(width-1), (84 - lat) / 141 * float64(height-1)
}

func homeTerrain(width, height int) []homeTerrainCell {
	key := [2]int{width, height}
	if cached, found := homeTerrainCache.Load(key); found {
		return cached.([]homeTerrainCell)
	}
	pw, ph := width*2, height*4
	land, coast := make([]bool, pw*ph), make([]bool, pw*ph)
	var polygons [][][][2]float64
	_ = json.Unmarshal(homeLand, &polygons)
	for _, polygon := range polygons {
		for ringIndex, ring := range polygon {
			points := make([][2]float64, len(ring))
			for i, point := range ring {
				points[i][0], points[i][1] = homeProject(point[0], point[1], pw, ph)
			}
			for y := 0; y < ph; y++ {
				scanY, intersections := float64(y)+.5, []float64{}
				for i := 0; i+1 < len(points); i++ {
					a, b := points[i], points[i+1]
					if (a[1] <= scanY && b[1] > scanY) || (b[1] <= scanY && a[1] > scanY) {
						intersections = append(intersections, a[0]+(scanY-a[1])/(b[1]-a[1])*(b[0]-a[0]))
					}
				}
				sort.Float64s(intersections)
				for i := 0; i+1 < len(intersections); i += 2 {
					for x := max(0, int(math.Ceil(intersections[i]))); x <= min(pw-1, int(intersections[i+1])); x++ {
						land[y*pw+x] = ringIndex == 0
					}
				}
			}
			// A spaced coastline matches the approved terminal dot rhythm.
			remaining := 1.9
			for i := 0; i+1 < len(points); i++ {
				a, b := points[i], points[i+1]
				dx, dy := b[0]-a[0], b[1]-a[1]
				length := math.Hypot(dx, dy)
				if length == 0 {
					continue
				}
				position := 0.0
				for length-position >= remaining {
					position += remaining
					t := position / length
					x, y := int(math.Round(a[0]+dx*t)), int(math.Round(a[1]+dy*t))
					if x >= 0 && x < pw && y >= 0 && y < ph {
						coast[y*pw+x] = true
					}
					remaining = 1.9
				}
				remaining -= length - position
			}
		}
	}
	cells := make([]homeTerrainCell, width*height)
	dots := [4][2]byte{{1, 8}, {2, 16}, {4, 32}, {64, 128}}
	for y := 0; y < ph; y++ {
		for x := 0; x < pw; x++ {
			cell, bit := &cells[y/4*width+x/2], dots[y%4][x%2]
			if coast[y*pw+x] {
				cell.coast |= bit
			}
			if land[y*pw+x] && x%4 == 0 && y%4 == 0 {
				cell.land |= bit
			} else if !land[y*pw+x] && x%20 == 0 && y%16 == 0 {
				cell.sea |= bit
			}
		}
	}
	value, _ := homeTerrainCache.LoadOrStore(key, cells)
	return value.([]homeTerrainCell)
}

func (m *Model) homeMap(width, height int) []string {
	width, height = max(2, width), max(2, height)
	return m.homeMapWithLayout(width, height, m.homeMapLayout(width, height))
}

func (m *Model) homeMapWithLayout(width, height int, layout homeNodeMapLayout) []string {
	width, height = max(2, width), max(2, height)
	p := m.colors()
	cells := homeTerrain(width, layout.geoHeight)
	scene := m.homeMapScene(width, height, layout)
	routeColor := "#708E96"
	leaderColor := "#2A414A"
	if p.bg == "#F7F8FC" {
		routeColor = "#6F8995"
		leaderColor = "#BBCDD2"
	}
	if p.primary == "153" || p.primary == "4" || p.plain {
		routeColor = p.muted
		leaderColor = p.border
	}
	coastColor, landColor, seaColor := "#36505A", "#203239", "#17252B"
	if p.bg == "#F7F8FC" {
		coastColor, landColor, seaColor = "#95B3BB", "#CBDADB", "#E2E9EC"
	}
	if p.primary == "153" || p.primary == "4" || p.plain {
		coastColor, landColor, seaColor = p.border, p.muted, p.border
	}
	markerCells := map[int]homeMarkerCell{}
	markerOwners := map[int]homeMapMarker{}
	centers := map[int]string{}
	numericBands := p.plain || domain.Str(domain.Obj(m.data["settings"])["color_mode"]) == "8"
	// Current markers are reserved first and deliberately painted last.
	for pass := 0; pass < 2; pass++ {
		for _, marker := range layout.markers {
			if marker.selected != (pass == 1) {
				continue
			}
			geometry := homeMarkerCells(marker, width, height)
			for key := range homeScatterFootprint(marker, width, height) {
				markerCells[key], markerOwners[key] = geometry[key], marker
			}
			key := int(math.Round(marker.y))/4*width + int(math.Round(marker.x))/2
			if key < 0 || key >= width*height {
				continue
			}
			if numericBands {
				centers[key] = string(rune('0' + min(marker.level, 5)))
				if marker.level == 0 {
					centers[key] = "?"
				} else if marker.level == 6 {
					centers[key] = "×"
					if m.ascii() {
						centers[key] = "x"
					}
				}
			} else if marker.count > 1 {
				centers[key] = "#"
			} else if m.ascii() {
				centers[key] = "*"
				if marker.level == 0 {
					centers[key] = "?"
				} else if marker.level == 6 {
					centers[key] = "x"
				}
			} else {
				centers[key] = "◆"
			}
			if marker.selected && (m.ascii() || numericBands) {
				centers[key] = "@"
			}
		}
	}
	lines := make([]string, height)
	for y := range lines {
		if y == layout.captionRow {
			lines[y] = pad(m.dim(clip(m.tr("未定位区", "Unlocated"), width)), width)
			continue
		}
		var line strings.Builder
		for x := 0; x < width; x++ {
			key := y*width + x
			captionWritten := false
			for _, caption := range scene.captions {
				if caption.x == x && caption.y == y {
					fg, bg := p.muted, p.bg
					if caption.local {
						fg = p.text
					} else if caption.current {
						fg, bg = p.green, p.onGreen
						if p.bg == "#F7F8FC" {
							bg = "#E0EFE8"
						}
					}
					line.WriteString(m.style(fg, bg).Bold(caption.current).Render(caption.text))
					x += ansi.StringWidth(caption.text) - 1
					captionWritten = true
					break
				}
			}
			if captionWritten {
				continue
			}
			cell := homeTerrainCell{}
			if y < layout.geoHeight {
				cell = cells[key]
			}
			bits, color := cell.sea, seaColor
			if cell.coast != 0 {
				bits, color = cell.coast|cell.land, coastColor
			} else if cell.land != 0 {
				bits, color = cell.land, landColor
			}
			if route := scene.leaders[key]; route != 0 {
				bits, color = route, leaderColor
			}
			if route := scene.other[key]; route != 0 {
				bits, color = route, routeColor
			}
			if route := scene.active[key]; route != 0 {
				bits, color = route, p.green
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
			if marker, exists := markerOwners[key]; exists {
				paint := markerCells[key]
				if center := centers[key]; center != "" {
					color = m.homeNodeColor(marker.level)
					text = center
				} else if marker.selected && !m.ascii() && !numericBands {
					// Only the current node receives the larger, quiet silhouette.
					// Ordinary nodes stay a clean single-cell diamond.
					color = m.homeNodeHaloColor(marker.level)
					text = string(rune(0x2800) + rune(paint.fill|paint.outline))
				}
			}
			if selected, pin := scene.pins[key]; pin {
				text, color = "+", leaderColor
				if selected {
					color = p.green
				}
			}
			if key == scene.sourceKey {
				text, color = "▣", p.text
				if m.ascii() {
					text = "H"
				}
			}
			line.WriteString(m.style(color, "").Render(text))
		}
		lines[y] = line.String()
	}
	return lines
}
