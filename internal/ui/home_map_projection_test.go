package ui

import (
	"math"
	"reflect"
	"sync"
	"testing"
)

func TestHomeBoundsWorldProjectionMatchesRetainedWorld(t *testing.T) {
	for _, size := range [][2]int{{1, 1}, {146, 26}, {300, 100}} {
		for _, point := range [][2]float64{{-180, -57}, {180, 84}, {114.17, 22.32}, {138, 36}} {
			x, y := homeProjectBounds(point[0], point[1], size[0], size[1], homeWorldBounds)
			oldX, oldY := homeProject(point[0], point[1], size[0], size[1])
			if math.Abs(x-oldX) > 1e-9 || math.Abs(y-oldY) > 1e-9 {
				t.Fatalf("world coordinate changed: %v at %v", point, size)
			}
		}
	}
}

func TestHomeBoundsEastAsiaSeparatesNamedRegions(t *testing.T) {
	hkx, hky := homeProjectBounds(114.17, 22.32, 160, 60, homeEastAsiaBounds)
	sgx, sgy := homeProjectBounds(103.85, 1.29, 160, 60, homeEastAsiaBounds)
	jpx, jpy := homeProjectBounds(138, 36, 160, 60, homeEastAsiaBounds)
	krx, kry := homeProjectBounds(127.8, 36.3, 160, 60, homeEastAsiaBounds)
	if !(sgx < hkx && sgy > hky && krx < jpx && math.Abs(kry-jpy) < 1) {
		t.Fatal("regional crop reverses East Asia's geographic relationships")
	}
	for _, p := range [][2]float64{{hkx, hky}, {sgx, sgy}, {jpx, jpy}, {krx, kry}} {
		if p[0] < 0 || p[0] >= 160 || p[1] < 0 || p[1] >= 60 {
			t.Fatal("named region outside expected crop")
		}
	}
	wx, wy := homeProjectBounds(114.17, 22.32, 160, 60, homeWorldBounds)
	wsx, wsy := homeProjectBounds(103.85, 1.29, 160, 60, homeWorldBounds)
	if math.Hypot(hkx-sgx, hky-sgy) <= math.Hypot(wx-wsx, wy-wsy) {
		t.Fatal("regional projection does not improve geographic separation")
	}
}

func TestHomeBoundsTerrainIsDistinctAndCachedSafely(t *testing.T) {
	world := homeTerrainBounds(74, 16, homeWorldBounds)
	regional := homeTerrainBounds(74, 16, homeEastAsiaBounds)
	if len(world) != 74*16 || len(regional) != 74*16 || reflect.DeepEqual(world, regional) {
		t.Fatal("regional terrain did not rasterize its own geographic bounds")
	}
	for _, cells := range [][]homeTerrainCell{world, regional} {
		coast := false
		for _, cell := range cells {
			coast = coast || cell.coast != 0
			if cell.sea != 0 {
				t.Fatal("sea noise remains in the clearer terrain raster")
			}
		}
		if !coast {
			t.Fatal("viewport has no coastline")
		}
	}
	var wg sync.WaitGroup
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			cached := homeTerrainBounds(74, 16, homeEastAsiaBounds)
			if &cached[0] != &regional[0] || !reflect.DeepEqual(cached, regional) {
				t.Error("concurrent cache read changed immutable regional raster")
			}
		}()
	}
	wg.Wait()
}

func TestHomeBoundsCoastClippingAvoidsFalseBorderLines(t *testing.T) {
	if _, _, visible := homeClipCoastSegment([2]float64{-4, -3}, [2]float64{-1, 8}, 10, 10); visible {
		t.Fatal("entirely offscreen coast became a fake viewport border")
	}
	a, b, visible := homeClipCoastSegment([2]float64{-4, 5}, [2]float64{14, 5}, 10, 10)
	if !visible || a != [2]float64{0, 5} || b != [2]float64{10, 5} {
		t.Fatalf("actual crossing coastline was not correctly cropped: %v/%v", a, b)
	}
}
