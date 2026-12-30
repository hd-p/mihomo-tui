package ui

import (
	"fmt"
	"sort"
	"strings"
	"unicode"

	"github.com/charmbracelet/x/ansi"
	"mihomo-tui/internal/domain"
)

type homeAtlasStatusLine struct {
	text  string
	nodes int
}

// The compact ledger uses the same IDs and status colors as the geographic
// views. A failed node never displays a successful delay left in its history.
func (m *Model) homeAtlasStatusLines(nodes []homeAtlasNode, width, height int) []string {
	if width < 1 || height < 1 {
		return nil
	}
	if len(nodes) == 0 {
		return []string{pad(m.dim(m.tr("暂无节点", "No nodes")), width)}
	}
	groups := map[string][]homeAtlasNode{}
	codes := []string{}
	for _, node := range nodes {
		if _, exists := groups[node.code]; !exists {
			codes = append(codes, node.code)
		}
		groups[node.code] = append(groups[node.code], node)
	}
	sort.Strings(codes)
	makeGroups := func(compact bool) [][]homeAtlasStatusLine {
		out := make([][]homeAtlasStatusLine, 0, len(codes))
		for _, code := range codes {
			rows := groups[code]
			available := 0
			for _, node := range rows {
				if node.level > 0 && node.level < 6 {
					available++
				}
			}
			prefix := strings.TrimRightFunc(rows[0].id, unicode.IsDigit)
			title := fmt.Sprintf(m.tr("%s %s · 可用%d/%d", "%s %s · %d/%d available"), rows[0].region, prefix, available, len(rows))
			if compact || ansi.StringWidth(title) > width {
				title = fmt.Sprintf("%s %d/%d", rows[0].region, available, len(rows))
			}
			lines := []homeAtlasStatusLine{{text: m.style(m.colors().text, "").Bold(true).Render(clip(title, width))}}
			line := homeAtlasStatusLine{}
			for _, node := range rows {
				chip := m.homeAtlasStatusChip(node, compact)
				if ansi.StringWidth(chip) > width {
					chip = m.homeAtlasStatusChip(node, true)
				}
				if ansi.StringWidth(chip) > width {
					// Do not count a clipped identifier or status as a visible node.
					continue
				}
				if line.nodes > 0 && ansi.StringWidth(line.text)+1+ansi.StringWidth(chip) > width {
					lines = append(lines, line)
					line = homeAtlasStatusLine{}
				}
				if line.nodes > 0 {
					line.text += " "
				}
				line.text += clip(chip, width)
				line.nodes++
			}
			if line.nodes > 0 {
				lines = append(lines, line)
			}
			if len(lines) > 1 {
				out = append(out, lines)
			}
		}
		return out
	}
	prepared := makeGroups(false)
	lineCount := func(groups [][]homeAtlasStatusLine) int {
		count := 0
		for _, group := range groups {
			count += len(group)
		}
		return count
	}
	if lineCount(prepared) > height {
		prepared = makeGroups(true)
	}
	preparedNodes := 0
	for _, group := range prepared {
		for _, line := range group {
			preparedNodes += line.nodes
		}
	}
	truncated := lineCount(prepared) > height || preparedNodes < len(nodes)
	capacity := height
	if truncated {
		capacity--
	}
	out := []string{}
	shown := 0
	for _, group := range prepared {
		// Avoid a lonely country heading with no visible node beneath it.
		if capacity-len(out) < 2 {
			break
		}
		for _, line := range group {
			if len(out) >= capacity {
				break
			}
			out = append(out, pad(line.text, width))
			shown += line.nodes
		}
		if len(out) >= capacity {
			break
		}
	}
	if shown < len(nodes) {
		remaining := len(nodes) - shown
		text := fmt.Sprintf(m.tr("另%d节点：节点页查看", "%d more nodes: see Nodes"), remaining)
		out = append(out, pad(m.dim(clip(text, width)), width))
	}
	return out
}

func (m *Model) homeAtlasStatusChip(node homeAtlasNode, compact bool) string {
	value := ""
	switch {
	case node.level == 6:
		if !compact {
			value = m.tr("失败", "failed")
			if domain.Str(node.row["status"]) == "timeout" {
				value = m.tr("超时", "timeout")
			}
		}
	case node.level == 0:
		if !compact {
			value = m.tr("未测", "untested")
			if domain.Str(node.row["status"]) == "error" {
				value = m.tr("异常", "error")
			}
		}
	default:
		if level := homeNodeLatencyLevel(node.row); level > 0 && level < 6 && node.row["delay"] != nil {
			value = fmt.Sprintf("%.0f", domain.Num(node.row["delay"]))
		} else if !compact {
			value = m.tr("可用", "available")
		}
	}
	text := node.id + m.homeAtlasSymbol(node) + value
	bg := ""
	if node.selected {
		prefix := "›"
		if m.ascii() {
			prefix = ">"
		}
		text = prefix + text
		bg = m.colors().onGreen
		if m.colors().bg == "#F7F8FC" {
			bg = "#E0EFE8"
		}
	}
	return m.style(m.homeNodeColor(node.level), bg).Bold(node.selected).Render(text)
}
