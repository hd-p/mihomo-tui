package ui

import (
	"fmt"
	"strings"
	"testing"

	"github.com/charmbracelet/lipgloss"
	"github.com/charmbracelet/x/ansi"
	"github.com/muesli/termenv"
	"mihomo-tui/internal/domain"
)

func nodeHierarchyFixture() domain.Object {
	s := fixture()
	s["groups"] = []domain.Object{
		{"name": "GLOBAL", "type": "Selector", "now": "JP-02", "manual": true},
		{"name": "Streaming", "type": "URLTest", "now": "SG-03", "manual": false},
	}
	s["group"] = "GLOBAL"
	s["nodes"] = []domain.Object{
		{"name": "JP-02", "type": "Trojan", "delay": 38, "status": "available"},
		{"name": "SG-03", "type": "Trojan", "delay": 158, "status": "available"},
	}
	return s
}

func TestNodeHierarchyShowsParentAndIndependentSelection(t *testing.T) {
	m := NewModel(&fakeBackend{})
	m.applySnapshot(nodeHierarchyFixture(), -1, nil)
	m.page, m.width, m.height, m.cursors[1] = 1, 200, 42, 1
	m.viewport.Width, m.viewport.Height = 200, 30
	body := ansi.Strip(m.renderNodes())
	for _, want := range []string{"策略组", "Streaming", "GLOBAL / 节点", "本组已选", "> SG-03"} {
		if !strings.Contains(body, want) {
			t.Fatalf("hierarchy missing %q", want)
		}
	}
	if strings.Contains(body, "* GLOBAL") || strings.Contains(body, "● GLOBAL") {
		t.Fatal("parent navigation uses a node-active marker")
	}
}

func TestNodeHierarchyAutomaticGroupLabelsItsCurrentExit(t *testing.T) {
	s := nodeHierarchyFixture()
	s["group"] = "Streaming"
	m := NewModel(&fakeBackend{})
	m.applySnapshot(s, -1, nil)
	m.page, m.width, m.height = 1, 200, 42
	m.viewport.Height = 30
	body := ansi.Strip(m.renderNodes())
	if !strings.Contains(body, "当前出口") || strings.Contains(body, "本组已选") {
		t.Fatal("automatic output is described as manual selection")
	}
}

func TestNodeHierarchyBoundsLongListsInsideThePage(t *testing.T) {
	s := nodeHierarchyFixture()
	rows := []domain.Object{}
	for i := 0; i < 50; i++ {
		rows = append(rows, domain.Object{"name": fmt.Sprintf("Node %02d", i), "type": "VLESS"})
	}
	s["nodes"] = rows
	m := NewModel(&fakeBackend{})
	m.applySnapshot(s, -1, nil)
	m.page, m.width, m.height, m.cursors[1] = 1, 200, 42, 49
	m.viewport.Width, m.viewport.Height = 200, 22
	body := ansi.Strip(m.renderNodes())
	lines := strings.Split(body, "\n")
	if len(lines) > 22 || !strings.Contains(body, "> Node 49") || !strings.Contains(lines[0], "GLOBAL") {
		t.Fatalf("long list displaced its parent path or viewport: %d lines", len(lines))
	}
	for _, line := range lines {
		if ansi.StringWidth(line) > m.bodyWidth() {
			t.Fatal("node hierarchy exceeds terminal width")
		}
	}
}

func TestNodeHierarchyGroupCursorDoesNotMoveItsParentPath(t *testing.T) {
	m := NewModel(&fakeBackend{})
	m.applySnapshot(nodeHierarchyFixture(), -1, nil)
	m.page, m.width, m.height, m.focus, m.groupCursor = 1, 200, 42, focusGroups, 1
	m.viewport.Height = 30
	body := ansi.Strip(m.renderNodes())
	if !strings.Contains(body, "GLOBAL / 节点") || !strings.Contains(body, "策略组预览") || !strings.Contains(body, "Streaming") || strings.Contains(body, "> SG-03") {
		t.Fatal("parent focus changed the active child path or left a child cursor")
	}
	if m.group != "GLOBAL" || domain.Str(m.currentGroup()["now"]) != "JP-02" {
		t.Fatal("rendering the parent cursor changed the selected node")
	}
}

func TestNodeHierarchyFocusAndSelectedStatusCanOverlap(t *testing.T) {
	m := NewModel(&fakeBackend{})
	m.applySnapshot(nodeHierarchyFixture(), -1, nil)
	m.page, m.width, m.height, m.cursors[1] = 1, 200, 42, 0
	m.viewport.Height = 30
	body := ansi.Strip(m.renderNodes())
	if !strings.Contains(body, "> JP-02") || !strings.Contains(body, "本组已选") || strings.Contains(body, "> *") {
		t.Fatal("cursor and selected status overlap or lose their meaning")
	}
}

func TestNodeHierarchyGroupNameFocusDoesNotColorItsWholeRow(t *testing.T) {
	lipgloss.SetColorProfile(termenv.TrueColor)
	t.Cleanup(func() { lipgloss.SetColorProfile(termenv.Ascii) })
	m := NewModel(&fakeBackend{})
	m.applySnapshot(nodeHierarchyFixture(), -1, nil)
	m.page, m.width, m.height, m.focus, m.groupCursor = 1, 200, 42, focusGroups, 1
	m.viewport.Height = 30
	groups := m.renderGroups(39, 30, false)
	var focused string
	for _, line := range strings.Split(groups, "\n") {
		if strings.Contains(ansi.Strip(line), "Streaming") {
			focused = line
		}
	}
	if focused == "" || !strings.Contains(focused, "\x1b[") {
		t.Fatal("fixture did not color the parent focus")
	}
	nameEnd := strings.Index(focused, "Streaming") + len("Streaming")
	if reset := strings.Index(focused[nameEnd:], "\x1b[0m"); reset < 0 || reset > 8 {
		t.Fatal("parent focus background extends through the type column")
	}
}

func TestNodeHierarchyFailedSelectedNodeDoesNotShowStaleLatency(t *testing.T) {
	s := nodeHierarchyFixture()
	domain.Rows(s["nodes"])[0]["status"] = "failed"
	m := NewModel(&fakeBackend{})
	m.applySnapshot(s, -1, nil)
	m.page, m.width, m.height = 1, 200, 42
	m.viewport.Height = 30
	body := ansi.Strip(m.renderNodes())
	if strings.Contains(body, "38 ms") || !strings.Contains(body, "本组已选") {
		t.Fatal("failed selected node shows a stale successful latency")
	}
}

func TestNodeHierarchyManyParentsAndLongNameRemainVisible(t *testing.T) {
	s := nodeHierarchyFixture()
	groups := []domain.Object{}
	for i := 0; i < 36; i++ {
		name := fmt.Sprintf("Group %02d", i)
		if i == 35 {
			name = "开发与跨境服务 / International-Developer-Services / Backup"
		}
		groups = append(groups, domain.Object{"name": name, "type": "Selector", "manual": true})
	}
	s["groups"], s["group"] = groups, "Group 00"
	m := NewModel(&fakeBackend{})
	m.applySnapshot(s, -1, nil)
	m.page, m.width, m.height, m.focus, m.groupCursor = 1, 200, 42, focusGroups, 35
	m.viewport.Height = 30
	body := ansi.Strip(m.renderNodes())
	nameParts := []string{}
	for _, line := range strings.Split(ansi.Strip(m.nodeDetails(49, 30)), "\n") {
		nameParts = append(nameParts, strings.ReplaceAll(ansi.Cut(line, 2, 47), " ", ""))
	}
	fullName := strings.ReplaceAll(domain.Str(groups[35]["name"]), " ", "")
	if !strings.Contains(strings.Join(nameParts, ""), fullName) || !strings.Contains(body, "Group 00 / 节点") {
		t.Fatal("long parent preview lost its complete name or active child path")
	}
	if len(strings.Split(body, "\n")) != 30 || strings.Contains(body, "Group 01") {
		t.Fatal("parent list did not independently scroll to its final row")
	}
}

func TestNodeHierarchyASCIILongNamesKeepTheirColumnWidths(t *testing.T) {
	s := nodeHierarchyFixture()
	domain.Rows(s["groups"])[1]["name"] = strings.Repeat("Long group name ", 6)
	m := NewModel(&fakeBackend{})
	m.applySnapshot(s, -1, nil)
	m.page, m.width, m.height, m.focus, m.groupCursor = 1, 200, 42, focusGroups, 1
	m.viewport.Height = 30
	body := ansi.Strip(m.renderGroups(39, 30, false))
	if strings.Contains(body, "…") {
		t.Fatal("Unicode ellipsis will expand after ASCII conversion and shift columns")
	}
	if !strings.Contains(body, "...") {
		t.Fatal("long group names do not visibly indicate truncation")
	}
}

func TestNodeHierarchySmallViewKeepsCurrentRegion(t *testing.T) {
	for _, region := range []int{0, focusGroups} {
		m := NewModel(&fakeBackend{})
		m.applySnapshot(nodeHierarchyFixture(), -1, nil)
		m.page, m.width, m.height, m.focus, m.groupCursor, m.cursors[1] = 1, 60, 15, region, 1, 1
		m.viewport.Height = 6
		body := ansi.Strip(m.renderNodes())
		want := "> SG-03"
		if region == focusGroups {
			want = "Streaming"
		}
		if !strings.Contains(body, want) || !strings.Contains(body, "GLOBAL") || len(strings.Split(body, "\n")) > 6 {
			t.Fatalf("compact region %d lost its path or cursor", region)
		}
	}
}

func TestNodeHierarchyColorModesKeepSelectionAndBounds(t *testing.T) {
	for _, mode := range []string{"", "256", "8", "none"} {
		for _, theme := range []string{"dark", "light"} {
			t.Run(mode+"/"+theme, func(t *testing.T) {
				s := nodeHierarchyFixture()
				cfg := domain.Obj(s["settings"])
				cfg["color_mode"], cfg["theme"] = mode, theme
				m := NewModel(&fakeBackend{})
				m.applySnapshot(s, -1, nil)
				m.page, m.width, m.height, m.focus, m.groupCursor = 1, 200, 42, focusGroups, 0
				m.viewport.Height = 30
				body := ansi.Strip(m.renderNodes())
				if !strings.Contains(body, "本组已选") || !strings.Contains(body, "| GLOBAL") && !strings.Contains(body, "| [GLOBAL]") {
					t.Fatal("color mode removed textual hierarchy markers")
				}
				for _, line := range strings.Split(body, "\n") {
					if ansi.StringWidth(line) != 200 {
						t.Fatal("color mode shifted column widths")
					}
				}
			})
		}
	}
}

func TestNodeHierarchyMissingCurrentNodeIsNeverMarkedSelected(t *testing.T) {
	s := nodeHierarchyFixture()
	delete(domain.Rows(s["groups"])[0], "now")
	m := NewModel(&fakeBackend{})
	m.applySnapshot(s, -1, nil)
	m.page = 1
	status, _ := m.nodeState(domain.Object{})
	if status == "本组已选" || status == "当前出口" {
		t.Fatal("empty node and empty current state were treated as a selected node")
	}
}
