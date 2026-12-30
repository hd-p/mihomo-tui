package ui

import (
	"fmt"
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
	"mihomo-tui/internal/domain"
)

func profilesTrafficModel(page, width, height int) *Model {
	m := NewModel(nil)
	m.applySnapshot(fixture(), -1, nil)
	m.page, m.width, m.height = page, width, height
	m.viewport.Height = max(2, height-10)
	return m
}

func workspaceBounds(t *testing.T, m *Model, body string) {
	t.Helper()
	lines := strings.Split(body, "\n")
	if len(lines) > m.viewport.Height {
		t.Fatalf("body has %d lines for height %d", len(lines), m.viewport.Height)
	}
	for _, line := range lines {
		if ansi.StringWidth(line) > m.bodyWidth() {
			t.Fatalf("body exceeds width %d", m.bodyWidth())
		}
	}
}

func TestWorkspaceProfilesSeparateListAndReadOnlyDetails(t *testing.T) {
	m := profilesTrafficModel(2, 200, 42)
	m.data["profiles"] = []domain.Object{
		{"id": "one", "name": "机场订阅", "source": "url", "node_count": 20, "active": true},
		{"id": "two", "name": "本地备用", "source": "local", "node_count": 8},
	}
	m.cursors[2] = 1
	body := ansi.Strip(m.renderProfiles())
	for _, want := range []string{"已保存的订阅", "所选订阅", "本地备用", "来源", "节点数", "上次更新", "使用中"} {
		if !strings.Contains(body, want) {
			t.Errorf("missing %q", want)
		}
	}
	for _, repeated := range []string{"[Enter]", "[U]", "[D]", "导入新订阅", "按 A"} {
		if strings.Contains(body, repeated) {
			t.Errorf("body repeats action %q", repeated)
		}
	}
	if !strings.Contains(body, "> 本地备用") {
		t.Fatal("profile cursor is not independent of the active subscription")
	}
	workspaceBounds(t, m, m.renderProfiles())
}

func TestWorkspaceProfilesPreserveLastCursorAcrossSizes(t *testing.T) {
	for _, size := range [][2]int{{200, 42}, {150, 30}, {120, 36}, {85, 24}, {80, 24}, {60, 15}, {36, 12}} {
		t.Run(fmt.Sprint(size), func(t *testing.T) {
			m := profilesTrafficModel(2, size[0], size[1])
			rows := []domain.Object{}
			for i := 0; i < 40; i++ {
				rows = append(rows, domain.Object{"id": fmt.Sprint(i), "name": fmt.Sprintf("订阅%02d", i), "source": "url"})
			}
			m.data["profiles"], m.cursors[2] = rows, 39
			body := m.renderProfiles()
			workspaceBounds(t, m, body)
			if !strings.Contains(ansi.Strip(body), "> 订阅39") {
				t.Fatal("last profile cursor is outside the visible list")
			}
		})
	}
}

func TestWorkspaceProfileDetailsMaskCredentialsAndDoNotInventQuota(t *testing.T) {
	m := profilesTrafficModel(2, 200, 42)
	m.data["profiles"] = []domain.Object{{"id": "a", "name": "私有订阅", "url": "https://user:PRIVATE@host/sub?token=SECRET", "source": "url", "last_error": "token=ERRORSECRET failed"}}
	body := ansi.Strip(m.renderProfiles())
	for _, secret := range []string{"PRIVATE", "SECRET", "ERRORSECRET"} {
		if strings.Contains(body, secret) {
			t.Fatal("profile credentials leaked")
		}
	}
	if strings.Contains(body, "0 B / 0 B") {
		t.Fatal("unknown subscription quota is painted as zero")
	}
}

func TestWorkspaceSearchEmptyIsDistinctFromMissingData(t *testing.T) {
	m := profilesTrafficModel(2, 200, 42)
	m.searches[2] = "missing"
	body := ansi.Strip(m.renderProfiles())
	if !strings.Contains(body, "没有匹配的订阅") || strings.Contains(body, "尚未保存订阅") {
		t.Fatal("a filtered list is described as no saved subscriptions")
	}
	m.page, m.searches[3], m.data["stats"] = 3, "missing", trafficWorkspaceStats()
	body = ansi.Strip(m.renderTraffic())
	if !strings.Contains(body, "没有匹配的排行") {
		t.Fatal("a filtered ranking is described as no collected data")
	}
}

func trafficWorkspaceStats() domain.Object {
	return domain.Object{
		"total": 4096, "upload": 1024, "download": 3072, "date": "2026-12-28", "coverage": 63.25,
		"paths":       domain.Object{"proxy": 2048, "direct": 1024, "unclassified": 1024},
		"timeline":    []domain.Object{{"upload": 1024, "download": 3072}},
		"rankings":    []domain.Object{{"name": "Firefox", "total": 2048}, {"name": "Docker", "total": 1024}},
		"rankings_by": domain.Object{"app": []domain.Object{{"name": "Firefox", "total": 2048}}, "domain": []domain.Object{{"name": "example.net", "total": 1024}}, "node": []domain.Object{{"name": "出口一", "total": 3072}}},
		"gaps":        []domain.Object{{"start": 1, "end": 2}},
	}
}

func TestWorkspaceTrafficUsesRealThreeRankingsAndOneCursor(t *testing.T) {
	m := profilesTrafficModel(3, 200, 42)
	m.data["stats"] = trafficWorkspaceStats()
	body := ansi.Strip(m.renderTraffic())
	for _, want := range []string{"周期总量", "流量趋势", "应用排行", "域名排行", "节点排行", "Firefox", "example.net", "出口一", "63.2%"} {
		if !strings.Contains(body, want) {
			t.Errorf("missing actual traffic field %q", want)
		}
	}
	if strings.Count(body, "> ") != 1 || strings.Contains(body, "[ ] 前") {
		t.Fatal("rank focus or body action hints are duplicated")
	}
	workspaceBounds(t, m, m.renderTraffic())
}

func TestWorkspaceTrafficKeepsFinalRankVisibleAtAllSizes(t *testing.T) {
	for _, size := range [][2]int{{200, 42}, {150, 30}, {120, 36}, {85, 24}, {80, 24}, {60, 15}, {36, 12}} {
		t.Run(fmt.Sprint(size), func(t *testing.T) {
			m := profilesTrafficModel(3, size[0], size[1])
			s := trafficWorkspaceStats()
			rows := []domain.Object{}
			for i := 0; i < 40; i++ {
				rows = append(rows, domain.Object{"name": fmt.Sprintf("应用%02d", i), "total": 40 - i})
			}
			s["rankings"] = rows
			m.data["stats"], m.cursors[3] = s, 39
			body := m.renderTraffic()
			workspaceBounds(t, m, body)
			if !strings.Contains(ansi.Strip(body), "> 应用39") {
				t.Fatal("last ranking cursor is outside the visible panel")
			}
		})
	}
}

func TestWorkspaceTrafficSevenLineBodyKeepsFocusedRank(t *testing.T) {
	m := profilesTrafficModel(3, 60, 17)
	m.viewport.Height = 7
	m.data["stats"] = trafficWorkspaceStats()
	m.cursors[3] = 1
	body := m.renderTraffic()
	workspaceBounds(t, m, body)
	if !strings.Contains(ansi.Strip(body), "> Docker") {
		t.Fatal("summary and panel header displaced the focused ranking")
	}
}

func TestWorkspaceTrafficUnknownSamplesStayUnknown(t *testing.T) {
	m := profilesTrafficModel(3, 200, 42)
	m.data["stats"] = domain.Object{"empty_reason": "首次采集尚无可靠区间", "timeline_reason": "尚无可靠样本"}
	body := ansi.Strip(m.renderTraffic())
	if !strings.Contains(body, "尚无可靠样本") || !strings.Contains(body, "暂无已采集排行") || strings.Contains(body, "0 B") || strings.Contains(body, "0.0%") {
		t.Fatal("missing history is presented as a fabricated zero")
	}
}

func TestWorkspaceProfilesTrafficModesKeepBoundsAndActiveState(t *testing.T) {
	for _, language := range []string{"zh", "en"} {
		for _, glyph := range []string{"ascii", "unicode"} {
			for _, mode := range []string{"auto", "256", "8", "none"} {
				t.Run(language+"/"+glyph+"/"+mode, func(t *testing.T) {
					for _, page := range []int{2, 3} {
						m := profilesTrafficModel(page, 200, 42)
						cfg := domain.Obj(m.data["settings"])
						cfg["language"], cfg["glyph_mode"], cfg["color_mode"] = language, glyph, mode
						if page == 2 {
							m.data["profiles"] = []domain.Object{{"id": "a", "name": strings.Repeat("Long subscription / ", 8), "active": true, "source": "url"}}
							body := m.renderProfiles()
							workspaceBounds(t, m, body)
							if !strings.Contains(ansi.Strip(body), m.tr("使用中", "In use")) {
								t.Fatal("active profile has no independent text marker")
							}
						} else {
							m.data["stats"] = trafficWorkspaceStats()
							body := m.renderTraffic()
							workspaceBounds(t, m, body)
							if !strings.Contains(ansi.Strip(body), "> Firefox") || !strings.Contains(ansi.Strip(body), "63.2%") {
								t.Fatal("traffic cursor or actual coverage disappeared in a color mode")
							}
						}
					}
				})
			}
		}
	}
}
