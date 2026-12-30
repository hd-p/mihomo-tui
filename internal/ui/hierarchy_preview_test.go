package ui

import (
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
	"mihomo-tui/internal/domain"
)

func TestHierarchyPreviewCanShowParentAndChildOverlapStates(t *testing.T) {
	s := hierarchyFixture()
	s["preview_navigation"] = domain.Object{"focus": "groups", "cursor": 1}
	group := ansi.Strip(Preview(s, 1, 200, 42))
	if !strings.Contains(group, "策略组预览") || !strings.Contains(group, "GLOBAL / 节点") {
		t.Fatal("group cursor preview does not keep its parent view and preview details")
	}
	s["preview_navigation"] = domain.Object{"focus": "nodes", "cursor": 0}
	node := ansi.Strip(Preview(s, 1, 200, 42))
	if !strings.Contains(node, "> Node A") || !strings.Contains(node, "本组已选") {
		t.Fatal("selected-node focus preview lacks one of its independent states")
	}
}
