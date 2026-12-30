package ui

import (
	"encoding/json"
	"fmt"
	"math"
	"regexp"
	"sort"
	"strings"

	"mihomo-tui/internal/domain"
)

type homeMapRegion struct {
	code, names string
	lon, lat    float64
}

// These are region reference points inferred from node labels, not GeoIP data.
// Text is checked before flags because subscriptions can contain incorrect flags.
var homeMapRegions = []homeMapRegion{
	{"HK", "香港|hong kong|hongkong", 114.17, 22.32},
	{"SG", "新加坡|singapore", 103.85, 1.29},
	{"JP", "日本|japan", 138.0, 36.0},
	{"KR", "韩国|南韩|south korea|korea", 127.8, 36.3},
	{"TW", "台湾|台灣|taiwan", 121.0, 23.7},
	{"MO", "澳门|澳門|macau|macao", 113.55, 22.2},
	{"US", "美国|美國|united states|america", -98.0, 39.0},
	{"GB", "英国|英國|united kingdom|britain|england", -2.5, 54.0},
	{"DE", "德国|德國|germany", 10.5, 51.0},
	{"FR", "法国|法國|france", 2.3, 46.5},
	{"CA", "加拿大|canada", -106.0, 56.0},
	{"AU", "澳大利亚|澳洲|australia", 134.0, -25.0},
	{"NZ", "新西兰|new zealand", 172.0, -41.0},
	{"NL", "荷兰|荷蘭|netherlands", 5.5, 52.0},
	{"RU", "俄罗斯|俄羅斯|russia", 100.0, 60.0},
	{"IN", "印度|india", 79.0, 22.0},
	{"TH", "泰国|泰國|thailand", 101.0, 15.0},
	{"VN", "越南|vietnam", 106.0, 16.0},
	{"MY", "马来西亚|馬來西亞|malaysia", 103.0, 4.0},
	{"ID", "印度尼西亚|印尼|indonesia", 118.0, -3.0},
	{"PH", "菲律宾|菲律賓|philippines", 122.0, 12.0},
	{"TR", "土耳其|turkey|türkiye", 35.0, 39.0},
	{"AE", "阿联酋|阿聯酋|迪拜|united arab emirates|dubai", 54.0, 24.0},
	{"BR", "巴西|brazil", -52.0, -14.0},
	{"AR", "阿根廷|argentina", -64.0, -34.0},
	{"ZA", "南非|south africa", 25.0, -29.0},
	{"CH", "瑞士|switzerland", 8.0, 47.0},
	{"SE", "瑞典|sweden", 15.0, 62.0},
	{"FI", "芬兰|芬蘭|finland", 26.0, 64.0},
	{"NO", "挪威|norway", 10.0, 62.0},
	{"ES", "西班牙|spain", -4.0, 40.0},
	{"IT", "意大利|italy", 12.5, 43.0},
	{"PL", "波兰|波蘭|poland", 19.0, 52.0},
	{"UA", "乌克兰|烏克蘭|ukraine", 32.0, 49.0},
	{"IE", "爱尔兰|愛爾蘭|ireland", -8.0, 53.0},
	{"BE", "比利时|比利時|belgium", 4.5, 50.8},
	{"AT", "奥地利|奧地利|austria", 14.0, 47.5},
	{"DK", "丹麦|丹麥|denmark", 10.0, 56.0},
	{"IS", "冰岛|冰島|iceland", -19.0, 65.0},
	{"PT", "葡萄牙|portugal", -8.0, 39.5},
	{"IL", "以色列|israel", 35.0, 31.5},
	{"MX", "墨西哥|mexico", -102.0, 24.0},
	{"CL", "智利|chile", -71.0, -33.0},
	{"SA", "沙特|沙烏地|saudi arabia", 45.0, 24.0},
	{"CN", "中国|中國|china", 104.0, 35.0},
}

var homeMapMetadata = regexp.MustCompile(`(?i)^(剩余流量|距离下次重置|套餐到期|建议[:：]|[放防]丢失官网|(?:流量|到期|订阅|官网|客服)[:：]|(?:traffic|expire|expiry|quota|reset|website|account|remaining)\s*[:：])`)

func homeNodeRegion(name string) (homeMapRegion, bool) {
	lower := strings.ToLower(name)
	best, length := homeMapRegion{}, 0
	for _, region := range homeMapRegions {
		for _, word := range strings.Split(region.names, "|") {
			if strings.Contains(lower, word) && len(word) > length {
				best, length = region, len(word)
			}
		}
	}
	if length != 0 {
		return best, true
	}
	letters := []rune(name)
	for i := 0; i+1 < len(letters); i++ {
		if letters[i] < 0x1F1E6 || letters[i] > 0x1F1FF || letters[i+1] < 0x1F1E6 || letters[i+1] > 0x1F1FF {
			continue
		}
		code := string([]rune{letters[i] - 0x1F1E6 + 'A', letters[i+1] - 0x1F1E6 + 'A'})
		for _, region := range homeMapRegions {
			if region.code == code {
				return region, true
			}
		}
	}
	return homeMapRegion{}, false
}

func (m *Model) homeMapNodes() []domain.Object {
	raw, complete := m.data["all_nodes"]
	if !complete {
		if domain.Str(m.data["all_nodes_error"]) != "" {
			return nil
		}
		raw = m.data["nodes"] // Compatibility for saved previews before all_nodes.
	}
	rows, seen := []domain.Object{}, map[string]bool{}
	for _, row := range domain.Rows(raw) {
		name := domain.Str(row["name"])
		if name == "" || seen[name] || domain.Bool(row["group"]) || homeMapMetadata.MatchString(name) || strings.Contains(name, "://") {
			continue
		}
		if _, group := row["all"]; group {
			continue
		}
		typ := strings.ToLower(strings.NewReplacer("-", "", "_", "", " ", "").Replace(domain.Str(row["type"])))
		switch typ {
		case "direct", "reject", "rejectdrop", "pass", "passrule", "compatible", "selector", "select", "fallback", "urltest", "loadbalance", "relay":
			continue
		}
		seen[name] = true
		rows = append(rows, row)
	}
	sort.Slice(rows, func(i, j int) bool { return domain.Str(rows[i]["name"]) < domain.Str(rows[j]["name"]) })
	return rows
}

func homeNodeLatencyLevel(row domain.Object) int {
	if row["alive"] == false {
		return 6
	}
	switch domain.Str(row["status"]) {
	case "failed", "unavailable", "timeout":
		return 6
	case "error", "untested":
		return 0
	}
	var valid bool
	switch row["delay"].(type) {
	case int, int64, int32, uint64, float64, float32:
		valid = true
	case json.Number:
		n, err := row["delay"].(json.Number).Float64()
		valid = err == nil && !math.IsNaN(n) && !math.IsInf(n, 0)
	}
	if !valid {
		return 0
	}
	delay := domain.Num(row["delay"])
	// Num normalizes nonfinite floats, so check the original values as well.
	if n, ok := row["delay"].(float64); ok && (math.IsNaN(n) || math.IsInf(n, 0)) {
		return 0
	}
	if n, ok := row["delay"].(float32); ok && (math.IsNaN(float64(n)) || math.IsInf(float64(n), 0)) {
		return 0
	}
	if delay < 0 {
		return 0
	}
	for i, threshold := range []float64{100, 200, 500, 1000} {
		if delay <= threshold {
			return i + 1
		}
	}
	return 5
}

func (m *Model) homeNodeColor(level int) string {
	colors := []string{"#849AA9", "#80C8A0", "#AFC783", "#D5C16F", "#D4A06D", "#CB7F84", "#B86C78"}
	if m.colors().bg == "#F7F8FC" {
		colors = []string{"#6C7D87", "#278F59", "#6B8C30", "#A28723", "#B97630", "#B55458", "#A64355"}
	}
	switch domain.Str(domain.Obj(m.data["settings"])["color_mode"]) {
	case "256":
		colors = []string{"245", "78", "112", "220", "215", "210", "168"}
	case "8":
		colors = []string{"7", "2", "2", "3", "3", "1", "1"}
	}
	return colors[max(0, min(level, len(colors)-1))]
}

func (m *Model) homeNodeHaloColor(level int) string {
	colors := []string{"#34434E", "#295445", "#40543D", "#5A5337", "#5B4538", "#57383D", "#51343F"}
	if m.colors().bg == "#F7F8FC" {
		colors = []string{"#BDC6CE", "#A8CDB9", "#BDCCA9", "#D6CFB1", "#D8C4B4", "#D4B6BE", "#CEB1BB"}
	}
	return colors[max(0, min(level, len(colors)-1))]
}

// Map labels identify the node; protocol and subscription decorations belong
// in the connection panel rather than on the geographic illustration.
func homeMapNodeLabel(name string) string {
	original := label(name)
	text := original
	for strings.HasPrefix(text, "【") {
		_, tail, ok := strings.Cut(text, "】")
		if !ok {
			break
		}
		text = strings.TrimSpace(tail)
	}
	text, _, _ = strings.Cut(text, "丨")
	text, _, _ = strings.Cut(text, "|")
	if base, _, ok := strings.Cut(text, "【"); ok {
		text = base
	}
	text = strings.TrimSpace(text)
	if text == "" {
		return original
	}
	return text
}

type homeMapMarker struct {
	name, country    string
	x, y, radius     float64
	anchorX, anchorY float64
	level, count     int
	selected         bool
	located          bool
}

type homeNodeMapLayout struct {
	markers                           []homeMapMarker
	total, unlocated, collapsed       int
	geoHeight, unknownRow, captionRow int
	sourceRow                         int
	groups                            []homeMapGroup
	overflow                          int
	overflowCurrent                   bool
}

type homeMapGroup struct {
	code, title         string
	x, y, width, height int
	anchorX, anchorY    float64
}

type homeMarkerCell struct{ fill, outline byte }

func homeMarkerCells(marker homeMapMarker, width, height int) map[int]homeMarkerCell {
	cells := map[int]homeMarkerCell{}
	dots := [4][2]byte{{1, 8}, {2, 16}, {4, 32}, {64, 128}}
	for y := max(0, int(math.Ceil(marker.y-marker.radius))); y <= min(height*4-1, int(math.Floor(marker.y+marker.radius))); y++ {
		for x := max(0, int(math.Ceil(marker.x-marker.radius))); x <= min(width*2-1, int(math.Floor(marker.x+marker.radius))); x++ {
			distance := math.Abs(float64(x)-marker.x) + math.Abs(float64(y)-marker.y)
			if distance > marker.radius {
				continue
			}
			key, bit := y/4*width+x/2, dots[y%4][x%2]
			cell := cells[key]
			cell.fill |= bit
			if cell.fill|cell.outline != 0 {
				cells[key] = cell
			}
		}
	}
	return cells
}

func absInt(n int) int {
	if n < 0 {
		return -n
	}
	return n
}

func (m *Model) homeMapLegend(width int) string {
	dot := "◆"
	if m.ascii() {
		dot = "*"
	}
	parts := []string{}
	numericBands := m.colors().plain || domain.Str(domain.Obj(m.data["settings"])["color_mode"]) == "8"
	for level, text := range []string{"≤100", "≤200", "≤500", "≤1000", ">1000"} {
		marker := dot
		if numericBands {
			marker = fmt.Sprint(level + 1)
		}
		parts = append(parts, m.style(m.homeNodeColor(level+1), "").Render(marker)+text)
	}
	parts = append(parts, "ms", m.style(m.homeNodeColor(6), "").Render("×")+m.tr("失败/超时", "Failed/timeout"), m.style(m.homeNodeColor(0), "").Render("·")+m.tr("未测/异常", "Untested/error"))
	return pad(clip(strings.Join(parts, " "), width), width)
}

func (m *Model) homeMapNote(width, height int) string {
	layout := m.homeMapLayout(width, height)
	return m.homeMapNoteWithLayout(width, layout)
}

func (m *Model) homeMapNoteWithLayout(width int, layout homeNodeMapLayout) string {
	if domain.Str(m.data["all_nodes_error"]) != "" && !domain.Bool(m.data["all_nodes_cached"]) && layout.total == 0 {
		return clip(m.tr("节点列表暂不可用", "Node list unavailable"), width)
	}
	text := fmt.Sprintf(m.tr("%d节点 · 地区参考位置，重叠轻微展开", "%d nodes · region references, nearby overlap offsets"), layout.total)
	if layout.overflow > 0 {
		text = fmt.Sprintf(m.tr("%d节点 · 未展开%d", "%d nodes · %d not expanded"), layout.total, layout.overflow)
		if layout.overflowCurrent {
			text += m.tr(" · 当前未展开", " · Current not expanded")
		}
		text += m.tr(" · 地区示意", " · Regional schematic")
	}
	text += m.tr(" · 连接示意", " · schematic connections")
	if layout.unlocated > 0 {
		text += fmt.Sprintf(m.tr(" · 未定位%d", " · %d unlocated"), layout.unlocated)
	}
	if layout.collapsed > 0 {
		text += fmt.Sprintf(m.tr(" · 聚合%d", " · %d clustered"), layout.collapsed)
	}
	if domain.Bool(m.data["all_nodes_cached"]) {
		text += m.tr(" · 旧数据", " · Cached")
	}
	return clip(text, width)
}
