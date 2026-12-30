package ui

import (
	"fmt"
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
	"mihomo-tui/internal/domain"
)

func logSettingsModel(page, width, height int) *Model {
	m := NewModel(nil)
	m.applySnapshot(fixture(), -1, nil)
	m.page, m.width, m.height = page, width, height
	m.viewport.Height = max(1, height-10)
	return m
}

func assertWorkspaceBounds(t *testing.T, body string, width, height int) {
	t.Helper()
	lines := strings.Split(body, "\n")
	if len(lines) > height {
		t.Fatalf("body displaced the fixed action area: %d > %d rows", len(lines), height)
	}
	for _, line := range lines {
		if ansi.StringWidth(line) > width {
			t.Fatalf("body overflowed terminal cells: %d > %d", ansi.StringWidth(line), width)
		}
	}
}

func TestLogsWorkspaceShowsSeparateDetailAndReportedCounts(t *testing.T) {
	m := logSettingsModel(4, 200, 42)
	m.data["diagnostics"] = domain.Object{
		"logs":       []domain.Object{{"time": "14:32:16", "level": "warning", "source": "DNS", "message": "An observed resolver response is delayed"}},
		"log_counts": domain.Object{"all": 43, "warning": 7, "error": 3, "info": 33},
	}
	body := ansi.Strip(m.renderLogs())
	for _, text := range []string{"日志记录", "选中详情", "DNS", "resolver", "43", "7"} {
		if !strings.Contains(body, text) {
			t.Errorf("missing reported log presentation %q", text)
		}
	}
	if strings.Contains(body, "Enter") || strings.Contains(body, "[L]") {
		t.Fatal("log content repeats keyboard help")
	}
	assertWorkspaceBounds(t, body, m.bodyWidth(), m.viewport.Height)
}

func TestLogsWorkspaceLastRowRemainsVisibleInsideEverySize(t *testing.T) {
	for _, size := range [][2]int{{200, 42}, {150, 30}, {120, 36}, {85, 24}, {80, 24}, {60, 15}, {36, 12}} {
		t.Run(fmt.Sprint(size), func(t *testing.T) {
			m := logSettingsModel(4, size[0], size[1])
			rows := []domain.Object{}
			for i := 0; i < 80; i++ {
				rows = append(rows, domain.Object{"time": "14:32:16", "level": "info", "source": "Core", "message": fmt.Sprintf("Log%02d observed message", i)})
			}
			m.data["diagnostics"] = domain.Object{"logs": rows}
			m.cursors[4] = 79
			body := ansi.Strip(m.renderLogs())
			if !strings.Contains(body, "Log79") || !strings.Contains(body, "> ") {
				t.Fatal("last log cursor is outside the visible content")
			}
			assertWorkspaceBounds(t, body, m.bodyWidth(), m.viewport.Height)
		})
	}
}

func TestLogsWorkspaceDiagnosticResourcesKeepDataAndNoActionHint(t *testing.T) {
	m := logSettingsModel(4, 200, 42)
	m.diagnosticView = "resources"
	m.data["diagnostics"] = domain.Object{"providers": []domain.Object{{"name": "MyRules", "kind": "rule", "count": 123, "status": "available", "updated_at": "2026-12-28T12:34:56"}}}
	body := ansi.Strip(m.renderLogs())
	for _, text := range []string{"MyRules", "123", "规则", "12:34:56"} {
		if !strings.Contains(body, text) {
			t.Errorf("resource value missing %q", text)
		}
	}
	if strings.Contains(body, "Enter") {
		t.Fatal("resource row repeats its update shortcut")
	}
}

func TestSettingsWorkspaceShowsSelectedDescriptionWithoutInventedBackup(t *testing.T) {
	m := logSettingsModel(5, 200, 42)
	domain.Obj(m.data["settings"])["test_timeout_ms"] = 7000
	m.cursors[5] = 3
	body := ansi.Strip(m.renderSettings())
	for _, text := range []string{"基础设置", "流量统计", "所选设置", "测试超时", "7 秒"} {
		if !strings.Contains(body, text) {
			t.Errorf("setting context missing %q", text)
		}
	}
	if strings.Contains(body, "2026-12-28") || strings.Contains(body, "Enter") {
		t.Fatal("settings repeated keyboard hints or invented a saved backup date")
	}
	assertWorkspaceBounds(t, body, m.bodyWidth(), m.viewport.Height)
}

func TestSettingsWorkspaceAdvancedCursorAndSecretsRemainSafeInEverySize(t *testing.T) {
	for _, size := range [][2]int{{200, 42}, {150, 30}, {120, 36}, {85, 24}, {80, 24}, {60, 15}, {36, 12}} {
		t.Run(fmt.Sprint(size), func(t *testing.T) {
			m := logSettingsModel(5, size[0], size[1])
			m.advanced = true
			cfg := domain.Obj(m.data["settings"])
			cfg["control_token"] = "PRIVATE-AUTHENTICATION"
			cfg["test_url"] = "https://probe.example/path?token=PRIVATE-URL"
			m.cursors[5] = len(m.settingRows()) - 1
			body := ansi.Strip(m.renderSettings())
			if !strings.Contains(body, "> ") || !strings.Contains(body, "已隐藏") {
				t.Fatal("advanced authentication setting is hidden below the viewport")
			}
			if strings.Contains(body, "PRIVATE-") || strings.Contains(body, "Enter") {
				t.Fatal("settings leaked a credential or repeated an action hint")
			}
			assertWorkspaceBounds(t, body, m.bodyWidth(), m.viewport.Height)
		})
	}
}

func TestSettingsWorkspaceAllBasicRowsRemainAccessible(t *testing.T) {
	for _, size := range [][2]int{{200, 42}, {150, 30}, {120, 36}, {85, 24}, {60, 15}, {36, 12}} {
		for cursor := 0; cursor < len(basicSettings); cursor++ {
			m := logSettingsModel(5, size[0], size[1])
			m.cursors[5] = cursor
			body := ansi.Strip(m.renderSettings())
			name := detailSettingLabel(m, m.settingRows()[cursor])
			if !strings.Contains(body, name) || !strings.Contains(body, "> ") {
				t.Fatalf("basic setting %q lost its cursor at %v", name, size)
			}
			assertWorkspaceBounds(t, body, m.bodyWidth(), m.viewport.Height)
		}
	}
}

func TestSettingsWorkspaceProbeAddressRemainsMaskedInDetail(t *testing.T) {
	m := logSettingsModel(5, 200, 42)
	m.advanced = true
	domain.Obj(m.data["settings"])["test_url"] = "https://probe.example/secret-path?token=PRIVATE-PROBE"
	for i, row := range m.settingRows() {
		if row["key"] == "test_url" {
			m.cursors[5] = i
			break
		}
	}
	body := ansi.Strip(m.renderSettings())
	if !strings.Contains(body, "probe.example") || strings.Contains(body, "secret-path") || strings.Contains(body, "PRIVATE-PROBE") {
		t.Fatal("test address detail does not preserve the masked source")
	}
}
