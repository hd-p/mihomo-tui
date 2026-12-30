package ui

import (
	"encoding/json"
	"math"
	"strings"

	"mihomo-tui/internal/domain"
)

func homeMapCoordinate(value any) (float64, bool) {
	var number float64
	switch value := value.(type) {
	case json.Number:
		var err error
		number, err = value.Float64()
		if err != nil {
			return 0, false
		}
	case float64:
		number = value
	case float32:
		number = float64(value)
	case int:
		number = float64(value)
	case int64:
		number = float64(value)
	default:
		return 0, false
	}
	return number, !math.IsNaN(number) && !math.IsInf(number, 0)
}

// A name is a reference only. An offline IP result has priority, including
// when its country disagrees with a subscription's label or flag.
func homeNodePosition(row domain.Object) (homeMapRegion, bool, string) {
	location := domain.Obj(row["location"])
	code := strings.ToUpper(domain.Str(location["country_code"]))
	if len(code) != 2 || code[0] < 'A' || code[0] > 'Z' || code[1] < 'A' || code[1] > 'Z' {
		code = ""
	}
	region, countryKnown := homeMapRegion{}, false
	for _, candidate := range homeMapRegions {
		if candidate.code == code {
			region, countryKnown = candidate, true
			break
		}
	}
	lon, validLon := homeMapCoordinate(location["longitude"])
	lat, validLat := homeMapCoordinate(location["latitude"])
	if location["source"] == "ip-offline" && location["status"] == "located" && validLon && validLat && lon >= -180 && lon <= 180 && lat >= -90 && lat <= 90 {
		if !countryKnown {
			if code == "" {
				code = "IP"
			}
			region = homeMapRegion{code: code, names: code}
		}
		region.lon, region.lat = lon, lat
		return region, true, "ip-offline"
	}
	if location["source"] == "ip-offline" && location["precision"] == "country-only" && countryKnown {
		return region, true, "country-reference"
	}
	region, located := homeNodeRegion(domain.Str(row["name"]))
	return region, located, "name-reference"
}

func (m *Model) homeLocationDescription(row domain.Object) (string, string) {
	// The chosen group list is intentionally small; reuse the complete map's
	// location projection when it has already been read on the home page.
	for _, node := range domain.Rows(m.data["all_nodes"]) {
		if node["name"] == row["name"] && node["location"] != nil {
			row = node
			break
		}
	}
	region, located, source := homeNodePosition(row)
	if !located {
		return m.tr("未定位", "Unlocated"), m.tr("暂无本地位置数据", "No local location data")
	}
	name := m.tr(strings.Split(region.names, "|")[0], region.code)
	if source == "ip-offline" {
		if city := domain.Str(domain.Obj(row["location"])["city"]); city != "" {
			name += " · " + label(city)
		}
		return name, m.tr("服务器IP离线估计", "Offline server IP estimate")
	}
	if source == "country-reference" {
		return name, m.tr("仅国家参考位置", "Country reference only")
	}
	return name, m.tr("节点名称参考", "Node name reference")
}
