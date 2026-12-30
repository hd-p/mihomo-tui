package ui

import (
	"encoding/json"
	"math"
	"sort"
	"sync"
)

// Bounds select a geographic viewport, rather than enlarging an already
// rasterized world map. The regional view uses the same retained coast data.
type homeMapBounds struct {
	west, east, south, north float64
}

var (
	homeWorldBounds    = homeMapBounds{-180, 180, -57, 84}
	homeEastAsiaBounds = homeMapBounds{90, 150, -8, 50}
)

func homeProjectBounds(lon, lat float64, width, height int, bounds homeMapBounds) (float64, float64) {
	bounds = homeValidBounds(bounds)
	return (lon - bounds.west) / (bounds.east - bounds.west) * float64(max(0, width-1)),
		(bounds.north - lat) / (bounds.north - bounds.south) * float64(max(0, height-1))
}

func homeValidBounds(bounds homeMapBounds) homeMapBounds {
	for _, value := range []float64{bounds.west, bounds.east, bounds.south, bounds.north} {
		if math.IsNaN(value) || math.IsInf(value, 0) {
			return homeWorldBounds
		}
	}
	if bounds.west >= bounds.east || bounds.south >= bounds.north {
		return homeWorldBounds
	}
	return bounds
}

type homeTerrainBoundsKey struct {
	width, height int
	bounds        homeMapBounds
}

var (
	homeBoundsTerrainCache sync.Map
	homeBoundsLandOnce     sync.Once
	homeBoundsLandPolygons [][][][2]float64
)

// homeTerrainBounds returns an immutable cached raster of the selected coast.
// Cropping original coastline segments avoids drawing a false rectangular
// shoreline along the edges of a regional view.
func homeTerrainBounds(width, height int, bounds homeMapBounds) []homeTerrainCell {
	if width <= 0 || height <= 0 {
		return nil
	}
	bounds = homeValidBounds(bounds)
	key := homeTerrainBoundsKey{width, height, bounds}
	if cached, found := homeBoundsTerrainCache.Load(key); found {
		return cached.([]homeTerrainCell)
	}
	homeBoundsLandOnce.Do(func() { _ = json.Unmarshal(homeLand, &homeBoundsLandPolygons) })
	pw, ph := width*2, height*4
	land, coast := make([]bool, pw*ph), make([]bool, pw*ph)
	for _, polygon := range homeBoundsLandPolygons {
		for ringIndex, ring := range polygon {
			if len(ring) < 2 {
				continue
			}
			points := make([][2]float64, len(ring))
			minY, maxY := math.Inf(1), math.Inf(-1)
			for i, point := range ring {
				points[i][0], points[i][1] = homeProjectBounds(point[0], point[1], pw, ph, bounds)
				minY, maxY = min(minY, points[i][1]), max(maxY, points[i][1])
			}
			for y := max(0, int(math.Ceil(minY-.5))); y <= min(ph-1, int(math.Floor(maxY-.5))); y++ {
				scanY, intersections := float64(y)+.5, []float64{}
				for i := 0; i+1 < len(points); i++ {
					a, b := points[i], points[i+1]
					if (a[1] <= scanY && b[1] > scanY) || (b[1] <= scanY && a[1] > scanY) {
						intersections = append(intersections, a[0]+(scanY-a[1])/(b[1]-a[1])*(b[0]-a[0]))
					}
				}
				sort.Float64s(intersections)
				for i := 0; i+1 < len(intersections); i += 2 {
					for x := max(0, int(math.Ceil(intersections[i]))); x <= min(pw-1, int(math.Floor(intersections[i+1]))); x++ {
						land[y*pw+x] = ringIndex == 0
					}
				}
			}
			for i := 0; i+1 < len(points); i++ {
				// A longitude wrap is not a coast crossing the whole world.
				if math.Abs(ring[i+1][0]-ring[i][0]) > 180 {
					continue
				}
				a, b, visible := homeClipCoastSegment(points[i], points[i+1], float64(pw-1), float64(ph-1))
				if !visible {
					continue
				}
				dx, dy := b[0]-a[0], b[1]-a[1]
				steps := max(1, int(math.Ceil(max(math.Abs(dx), math.Abs(dy)))))
				for step := 0; step <= steps; step++ {
					t := float64(step) / float64(steps)
					x, y := int(math.Round(a[0]+dx*t)), int(math.Round(a[1]+dy*t))
					if x >= 0 && x < pw && y >= 0 && y < ph {
						coast[y*pw+x] = true
					}
				}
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
			}
		}
	}
	value, _ := homeBoundsTerrainCache.LoadOrStore(key, cells)
	return value.([]homeTerrainCell)
}

// Clip each real segment independently. Never clamp its endpoints separately:
// that would turn an offscreen coastline into a spurious line at the border.
func homeClipCoastSegment(a, b [2]float64, maxX, maxY float64) ([2]float64, [2]float64, bool) {
	dx, dy := b[0]-a[0], b[1]-a[1]
	first, last := 0.0, 1.0
	for _, edge := range [][2]float64{{-dx, a[0]}, {dx, maxX - a[0]}, {-dy, a[1]}, {dy, maxY - a[1]}} {
		p, q := edge[0], edge[1]
		if p == 0 {
			if q < 0 {
				return a, b, false
			}
			continue
		}
		ratio := q / p
		if p < 0 {
			first = max(first, ratio)
		} else {
			last = min(last, ratio)
		}
		if first > last {
			return a, b, false
		}
	}
	// Fused floating point operations on ARM can leave a clipped endpoint a
	// fraction below zero. Clamp the already-clipped segment to its contract.
	clippedA := [2]float64{max(0, min(maxX, a[0]+first*dx)), max(0, min(maxY, a[1]+first*dy))}
	clippedB := [2]float64{max(0, min(maxX, a[0]+last*dx)), max(0, min(maxY, a[1]+last*dy))}
	return clippedA, clippedB, true
}
