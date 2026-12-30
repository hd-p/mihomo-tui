package ui

import (
	"fmt"
	"math"
	"reflect"
	"sort"
	"testing"

	"mihomo-tui/internal/domain"
)

func cityFixtureNode(id, code, city, source string, lon, lat float64, selected bool) homeAtlasNode {
	return homeAtlasNode{
		name: id, id: id, code: code, region: map[string]string{"HK": "香港", "JP": "日本", "KR": "韩国", "SG": "新加坡", "US": "美国", "CA": "加拿大"}[code],
		positionSource: source, lon: lon, lat: lat, selected: selected, located: true,
		row: domain.Object{"name": id, "location": domain.Object{"city": city, "longitude": lon, "latitude": lat, "source": source}},
	}
}

func cityFixtureTwenty() []homeAtlasNode {
	nodes := []homeAtlasNode{
		cityFixtureNode("H2", "HK", "Hong Kong", "ip-offline", 114.16899871826172, 22.319299697875977, false),
		cityFixtureNode("H1", "HK", "Central", "ip-offline", 114.16000366210938, 22.283599853515625, false),
		cityFixtureNode("H3", "HK", "Central", "ip-offline", 114.16000366210938, 22.283599853515625, false),
		cityFixtureNode("J1", "JP", "Shibuya City", "ip-offline", 139.64999389648438, 35.67639923095703, false),
		cityFixtureNode("K1", "KR", "Incheon", "ip-offline", 126.63099670410156, 37.47520065307617, false),
	}
	for i := 0; i < 3; i++ {
		nodes = append(nodes, cityFixtureNode(fmt.Sprintf("S%d", i), "SG", "Singapore", "ip-offline", 103.81999969482422, 1.35207998752594, false))
		nodes = append(nodes, cityFixtureNode(fmt.Sprintf("U%d", i), "US", "Los Angeles", "ip-offline", -118.24369812011719, 34.05220031738281, false))
	}
	for _, country := range []struct {
		code string
		n    int
		lon  float64
		lat  float64
	}{{"HK", 2, 114.17, 22.32}, {"JP", 3, 138, 36}, {"SG", 3, 103.85, 1.29}, {"US", 1, -98, 39}} {
		for i := 0; i < country.n; i++ {
			nodes = append(nodes, cityFixtureNode(fmt.Sprintf("%s-ref%d", country.code, i), country.code, "", "name-reference", country.lon, country.lat, country.code == "SG" && i == 2))
		}
	}
	return nodes
}

func TestHomeCityGroupsKeepLocatedCitiesSeparateFromReferences(t *testing.T) {
	nodes := cityFixtureTwenty()
	groups := homeCityGroups(nodes)
	if len(groups) != 9 {
		t.Fatalf("20 nodes should form five city and four reference groups, got %d", len(groups))
	}
	wantCounts := map[string]int{"city:HK:hong-kong-display": 3, "city:JP:shibuya city": 1, "city:KR:incheon": 1, "city:SG:singapore": 3, "city:US:los angeles": 3, "pending:HK": 2, "pending:JP": 3, "pending:SG": 3, "pending:US": 1}
	seen := map[string]bool{}
	for _, group := range groups {
		if len(group.nodes) != wantCounts[group.key] || seen[group.key] {
			t.Errorf("unexpected group %q with %d nodes", group.key, len(group.nodes))
		}
		seen[group.key] = true
		if group.key == "city:HK:hong-kong-display" && (group.title != "香港" || group.subtitle != "中环 / 市区") {
			t.Errorf("Hong Kong display roll-up lost district subtitle: %+v", group)
		}
		for _, node := range group.nodes {
			if node.selected && (group.key != "pending:SG" || !group.reference || group.nodes[0].name != node.name) {
				t.Fatal("current reference node inherited the nearby Singapore city")
			}
		}
	}
	if len(seen) != len(wantCounts) {
		t.Fatal("missing city or reference group")
	}
}

func TestHomeCityGroupsUseCaseInsensitiveCountryCityKeys(t *testing.T) {
	nodes := []homeAtlasNode{
		cityFixtureNode("city-a", "us", " Portland ", "ip-offline", -122.67, 45.52, false),
		cityFixtureNode("city-b", "US", "portland", "ip-offline", -122.68, 45.51, false),
		cityFixtureNode("canada", "CA", "Portland", "ip-offline", -76.19, 44.72, false),
		cityFixtureNode("reference", "US", "Portland", "name-reference", -98, 39, true),
		cityFixtureNode("country-only", "US", "Portland", "country-reference", -98, 39, false),
	}
	groups := homeCityGroups(nodes)
	want := map[string]int{"city:US:portland": 2, "city:CA:portland": 1, "pending:US": 2}
	if len(groups) != len(want) {
		t.Fatalf("country/city key separation failed: %+v", groups)
	}
	for _, group := range groups {
		if len(group.nodes) != want[group.key] {
			t.Errorf("group %s has %d nodes", group.key, len(group.nodes))
		}
	}
	copyNodes := append([]homeAtlasNode(nil), nodes...)
	for i, j := 0, len(copyNodes)-1; i < j; i, j = i+1, j-1 {
		copyNodes[i], copyNodes[j] = copyNodes[j], copyNodes[i]
	}
	if !reflect.DeepEqual(groups, homeCityGroups(copyNodes)) {
		t.Fatal("reordering rows changed deterministic city groups")
	}
}

func TestHomeCityLayoutRetainsIdentityRawLocationsAndAllTwentyNodes(t *testing.T) {
	nodes := cityFixtureTwenty()
	before := append([]homeAtlasNode(nil), nodes...)
	for _, size := range [][2]int{{148, 23}, {110, 18}, {75, 12}, {55, 9}} {
		t.Run(fmt.Sprint(size), func(t *testing.T) {
			placed := homeCityLayout(homeCityGroups(nodes), size[0], size[1])
			got := map[string]homeAtlasNode{}
			for _, group := range placed {
				for _, point := range group.points {
					if _, exists := got[point.node.id]; exists {
						t.Fatalf("duplicate identity %s", point.node.id)
					}
					got[point.node.id] = point.node
					if point.x < 0 || point.x > float64(size[0]*2-1) || point.y < 0 || point.y > float64(size[1]*4-1) {
						t.Errorf("point %s outside Braille canvas: %.2f %.2f", point.node.id, point.x, point.y)
					}
				}
			}
			if len(got) != 20 {
				t.Fatalf("displayed %d/20 nodes at %v", len(got), size)
			}
			for _, node := range before {
				if !reflect.DeepEqual(got[node.id], node) {
					t.Errorf("node %s lost raw identity or location", node.id)
				}
			}
		})
	}
	if !reflect.DeepEqual(nodes, before) {
		t.Fatal("city grouping or placement mutated input rows")
	}
}

func TestHomeCityLayoutKeepsCompactCirclesApartAndCurrentLarger(t *testing.T) {
	for _, size := range [][2]int{{148, 23}, {110, 18}, {75, 12}, {55, 9}} {
		placed := homeCityLayout(homeCityGroups(cityFixtureTwenty()), size[0], size[1])
		var points []homeCityPoint
		for _, group := range placed {
			if math.Hypot((group.cx-group.ax)*.82, group.cy-group.ay) > 14.01 {
				t.Errorf("group %s drifted beyond its geographic neighborhood at %v", group.group.key, size)
			}
			for i, point := range group.points {
				if point.node.selected && math.Abs(point.radius/1.5-1.5) > 1e-9 {
					t.Fatal("current point must be 1.5 times the normal radius")
				}
				for _, other := range group.points[i+1:] {
					if math.Hypot((point.x-other.x)*.82, point.y-other.y) > 8.01 {
						t.Errorf("same city nodes spread too far apart in %s", group.group.key)
					}
				}
			}
			points = append(points, group.points...)
		}
		for i, point := range points {
			for _, other := range points[i+1:] {
				distance := math.Hypot((point.x-other.x)*.82, point.y-other.y)
				if distance < point.radius+other.radius+1-1e-6 {
					t.Errorf("circles %s and %s touch at %v: gap %.3f", point.node.id, other.node.id, size, distance-point.radius-other.radius)
				}
			}
		}
	}
}

func TestHomeCityLayoutGrowsDenseCitiesWithoutDroppingNodes(t *testing.T) {
	for _, count := range []int{1, 2, 3, 4, 7, 12, 30, 64} {
		var nodes []homeAtlasNode
		for i := 0; i < count; i++ {
			nodes = append(nodes, cityFixtureNode(fmt.Sprintf("node-%02d", i), "US", "Los Angeles", "ip-offline", -118.24, 34.05, i == count-1))
		}
		placed := homeCityLayout(homeCityGroups(nodes), 148, 23)
		if len(placed) != 1 || len(placed[0].points) != count {
			t.Fatalf("dense city showed fewer than %d nodes", count)
		}
		points := placed[0].points
		if !points[0].node.selected {
			t.Fatal("selected node was not assigned first")
		}
		for i, point := range points {
			for _, other := range points[i+1:] {
				if math.Hypot((point.x-other.x)*.82, point.y-other.y) < point.radius+other.radius+1-1e-6 {
					t.Fatalf("dense city with %d nodes has touching circles", count)
				}
			}
		}
		shuffled := append([]homeAtlasNode(nil), nodes...)
		sort.Slice(shuffled, func(i, j int) bool { return shuffled[i].id > shuffled[j].id })
		if !reflect.DeepEqual(placed, homeCityLayout(homeCityGroups(shuffled), 148, 23)) {
			t.Fatal("row reordering changed dense city layout")
		}
	}
}

func TestHomeCityGroupsLeaveUnknownAndOffMapNodesForFallback(t *testing.T) {
	known := cityFixtureNode("known", "US", "Los Angeles", "ip-offline", -118.24, 34.05, false)
	unknown := cityFixtureNode("unknown", "?", "", "name-reference", 0, 0, false)
	unknown.located = false
	offMap := cityFixtureNode("offmap", "US", "Antarctic", "ip-offline", 0, -80, false)
	if groups := homeCityGroups([]homeAtlasNode{known, unknown, offMap}); len(groups) != 1 || len(groups[0].nodes) != 1 {
		t.Fatal("unknown/off-map rows should remain available to the explicit fallback")
	}
	if homeCityLayout(homeCityGroups([]homeAtlasNode{known}), 0, 10) != nil || homeCityLayout(homeCityGroups([]homeAtlasNode{known}), 20, 0) != nil {
		t.Fatal("invalid canvas produced placement")
	}
}
