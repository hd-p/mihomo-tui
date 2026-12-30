package ui

import (
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
	"mihomo-tui/internal/domain"
)

func TestNodeTestFeedbackDistinguishesProbeFailureFromTestErrors(t *testing.T) {
	m := NewModel(nil)
	m.applySnapshot(nodeHierarchyFixture(), -1, nil)
	for _, tc := range []struct {
		status, label string
	}{
		{"failed", "失败"},
		{"unavailable", "失败"},
		{"timeout", "超时"},
		{"error", "测试异常"},
	} {
		t.Run(tc.status, func(t *testing.T) {
			label, latency := m.nodeState(domain.Object{"name": "SG-03", "status": tc.status, "delay": 123})
			if label != tc.label || latency != "—" {
				t.Fatalf("test status %q displayed as %q/%q", tc.status, label, latency)
			}
			label, latency = m.nodeState(domain.Object{"name": "JP-02", "status": tc.status, "delay": 123})
			if label != "本组已选" || latency != "—" {
				t.Fatalf("test result overwrote independent selection or showed stale latency: %q/%q", label, latency)
			}
		})
	}
}

func TestHomeTestFeedbackDoesNotDescribeInterfaceErrorsAsNodeFailure(t *testing.T) {
	for _, tc := range []struct {
		status, label string
	}{
		{"failed", "测试失败"},
		{"timeout", "测试超时"},
		{"error", "测试异常"},
	} {
		t.Run(tc.status, func(t *testing.T) {
			s := fixture()
			s["selected"] = "Probe node"
			s["groups"] = []domain.Object{{"name": "PROXY", "now": "Probe node", "manual": true}}
			s["nodes"] = []domain.Object{{"name": "Probe node", "status": tc.status, "delay": 123}}
			m := NewModel(nil)
			m.applySnapshot(s, -1, nil)
			lines, _ := m.homeStatusLines(39, false)
			body := ansi.Strip(strings.Join(lines, "\n"))
			if !strings.Contains(body, tc.label) || strings.Contains(body, "123 ms") {
				t.Fatalf("home conflates %q or displays stale success: %s", tc.status, body)
			}
		})
	}
}

func TestNodeDetailsShowSafeTestReasonWithinExistingPanel(t *testing.T) {
	s := nodeHierarchyFixture()
	s["nodes"] = []domain.Object{{"name": "JP-02", "status": "error", "error": "控制接口认证失败"}}
	m := NewModel(nil)
	m.applySnapshot(s, -1, nil)
	m.page, m.width, m.height = 1, 200, 42
	panel := m.nodeDetails(44, 20)
	body := ansi.Strip(panel)
	for _, want := range []string{"本组已选", "测试说明", "控制接口认证失败"} {
		if !strings.Contains(body, want) {
			t.Fatalf("node details omit %q: %s", want, body)
		}
	}
	if len(strings.Split(panel, "\n")) > 20 {
		t.Fatal("test explanation grew beyond its panel")
	}
	for _, line := range strings.Split(panel, "\n") {
		if ansi.StringWidth(line) > 44 {
			t.Fatal("test explanation exceeds its existing panel")
		}
	}
}
