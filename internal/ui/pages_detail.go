package ui

import (
	"fmt"
	"strings"

	"github.com/charmbracelet/x/ansi"
	"mihomo-tui/internal/domain"
)

func detailIndent(text string, width int) string {
	return "  " + strings.ReplaceAll(ansi.Wrap(text, max(1, width-2), ""), "\n", "\n  ")
}

func detailLabelValue(m *Model, name, value string, labelWidth, width int) string {
	return pad(m.dim(name), labelWidth) + clip(value, max(0, width-labelWidth))
}

func detailRight(text string, width int) string {
	text = clip(text, width)
	return strings.Repeat(" ", max(0, width-ansi.StringWidth(text))) + text
}

func detailTimestamp(value any) string {
	text := domain.Redact(value)
	if text == "" || strings.HasPrefix(text, "0001-01-01") {
		return "—"
	}
	if len(text) >= 19 && text[10] == 'T' {
		return text[:10] + " " + text[11:19]
	}
	return text
}

func detailProfileSource(m *Model, value any) string {
	source := domain.Str(value)
	switch source {
	case "url", "remote", "subscription":
		return m.tr("订阅链接", "Subscription URL")
	case "local", "file":
		return m.tr("本地 YAML", "Local YAML")
	case "":
		return "—"
	default:
		return domain.Redact(source)
	}
}

func detailLogLevel(m *Model, level string) string {
	switch strings.ToLower(level) {
	case "all":
		return m.tr("全部", "All")
	case "error":
		return m.tr("错误", "Error")
	case "warning", "warn":
		return m.tr("警告", "Warning")
	case "info":
		return m.tr("信息", "Info")
	case "debug":
		return m.tr("调试", "Debug")
	case "":
		return "—"
	default:
		return domain.Redact(level)
	}
}

func detailLogSeverity(m *Model, level string) string {
	color := m.colors().muted
	if level == "error" {
		color = m.colors().error
	}
	text := strings.ToUpper(domain.Redact(level))
	if text == "" {
		text = "—"
	}
	if level == "warning" {
		text = "WARN"
	}
	return m.style(color, "").Bold(level == "error" || level == "warning" || level == "warn").Render(text)
}

func detailSettingLabel(m *Model, row domain.Object) string {
	switch domain.Str(row["key"]) {
	case "test_timeout_ms":
		return m.tr("测试超时", "Test timeout")
	case "stats_sample_seconds":
		return m.tr("采样间隔", "Sample interval")
	case "stats_minute_days":
		return m.tr("保留期限", "Detailed retention")
	default:
		return domain.Str(row["name"])
	}
}

func detailSettingValue(m *Model, cfg domain.Object, key string) string {
	if key == "control_token" {
		return m.tr("[已隐藏]", "[hidden]")
	}
	if cfg[key] == nil {
		return "—"
	}
	if enabled, ok := cfg[key].(bool); ok {
		if enabled {
			return m.tr("开启", "On")
		}
		return m.tr("关闭", "Off")
	}
	value := domain.Str(cfg[key])
	switch key {
	case "theme":
		if name, ok := map[string]string{"dark": m.tr("深色", "Dark"), "light": m.tr("浅色", "Light"), "auto": m.tr("跟随终端", "Terminal")}[value]; ok {
			return name
		}
	case "language":
		if name, ok := map[string]string{"zh": "中文", "en": "English"}[value]; ok {
			return name
		}
	case "test_timeout_ms":
		return fmt.Sprintf("%g %s", domain.Num(cfg[key])/1000, m.tr("秒", "s"))
	case "stats_sample_seconds":
		return fmt.Sprintf("%g %s", domain.Num(cfg[key]), m.tr("秒", "s"))
	case "stats_minute_days":
		return fmt.Sprintf("%g %s", domain.Num(cfg[key]), m.tr("天", "days"))
	case "test_url":
		return domain.URLMask(value)
	case "glyph_mode":
		if value == "unicode" {
			return "Unicode"
		}
		if value == "ascii" {
			return "ASCII"
		}
	case "color_mode":
		if name, ok := map[string]string{"auto": m.tr("自动真彩色", "Automatic true color"), "256": m.tr("256 色", "256 colors"), "8": m.tr("8 色", "8 colors"), "none": m.tr("无色", "No colors")}[value]; ok {
			return name
		}
	case "accent":
		if name, ok := map[string]string{"blue": m.tr("蓝色", "Blue"), "green": m.tr("绿色", "Green"), "amber": m.tr("琥珀色", "Amber"), "violet": m.tr("紫色", "Violet")}[value]; ok {
			return name
		}
	}
	return val(cfg, key)
}
