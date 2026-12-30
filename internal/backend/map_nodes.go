package backend

import (
	"context"
	"encoding/json"
	"math"
	"mihomo-tui/internal/domain"
	"sort"
	"time"
)

func validMapDelay(value any) bool {
	var n float64
	switch value := value.(type) {
	case json.Number:
		var err error
		n, err = value.Float64()
		if err != nil {
			return false
		}
	case float64:
		n = value
	case float32:
		n = float64(value)
	case int:
		return value >= 0
	case int64:
		return value >= 0
	case int32:
		return value >= 0
	case int16:
		return value >= 0
	case int8:
		return value >= 0
	case uint, uint64, uint32, uint16, uint8:
		return true
	default:
		return false
	}
	return n >= 0 && !math.IsNaN(n) && !math.IsInf(n, 0) && math.Trunc(n) == n
}

func mapProbeIsLatest(probe, history domain.Object, alive any) bool {
	probeAt, probeErr := time.Parse(time.RFC3339Nano, domain.Str(probe["tested_at"]))
	historyAt, historyErr := time.Parse(time.RFC3339Nano, domain.Str(history["time"]))
	if historyErr == nil {
		if probeErr != nil || probeAt.Before(historyAt) {
			return false
		}
		// Equal timestamps do not establish a later success over core failure.
		return !probeAt.Equal(historyAt) || alive != false || probe["status"] != "available"
	}
	if alive == false && probe["status"] == "available" {
		return false
	}
	return probeErr == nil || len(history) == 0
}

// measuredNode projects public node metadata and the same measurement used by
// the node list. Protocol credentials and server details never enter the map.
func (b *Backend) measuredNode(name string, info domain.Object, provider string) domain.Object {
	b.mu.Lock()
	delay := domain.Clone(b.delays[name])
	b.mu.Unlock()
	history := domain.Rows(info["history"])
	var measured, testedAt, reason any
	status := "untested"
	last := domain.Object{}
	if len(history) > 0 {
		last = history[len(history)-1]
		measured, testedAt = last["delay"], last["time"]
		if validMapDelay(measured) {
			status = "available"
		} else {
			measured, status, reason = nil, "error", "测试未返回有效延迟"
		}
	}
	if info["alive"] == false {
		measured, status, reason = nil, "failed", nil
	}
	if len(delay) > 0 && mapProbeIsLatest(delay, last, info["alive"]) {
		measured, status, testedAt = delay["delay"], domain.Str(delay["status"]), delay["tested_at"]
		reason = delay["error"]
		switch status {
		case "available", "ok":
			if !validMapDelay(measured) {
				measured, status, reason = nil, "error", "测试未返回有效延迟"
			}
		case "failed", "unavailable", "timeout", "error":
			measured = nil
		default:
			measured, status, reason = nil, "untested", nil
		}
	}
	_, isGroup := info["all"]
	typ := normalized(domain.Str(info["type"]))
	return domain.Object{
		"name": name, "type": info["type"], "provider": provider,
		"delay": measured, "status": status, "tested": status != "untested",
		"tested_at": testedAt, "error": reason, "group": isGroup,
		"testable": typ != "direct" && typ != "reject" && typ != "pass",
	}
}

func (b *Backend) allMapNodes(ctx context.Context) ([]domain.Object, error) {
	registry, err := b.testNodes(ctx)
	if err != nil {
		return nil, err
	}
	names := make([]string, 0, len(registry))
	for name := range registry {
		names = append(names, name)
	}
	sort.Strings(names)
	nodes := make([]domain.Object, 0, len(names))
	for _, name := range names {
		info := registry[name]
		nodes = append(nodes, b.measuredNode(name, info, domain.Str(info["provider"])))
	}
	if b.Local() {
		b.mapLocations(nodes)
	}
	return nodes, nil
}

func (b *Backend) addMapNodes(ctx context.Context, out domain.Object, page int) {
	b.mu.Lock()
	previous := domain.Clone(b.cache)
	b.mu.Unlock()
	if page == 0 {
		nodes, err := b.allMapNodes(ctx)
		if err == nil {
			out["all_nodes"] = nodes
			return
		}
		out["all_nodes_error"] = b.Safe(err)
	} else if message := domain.Str(previous["all_nodes_error"]); message != "" {
		out["all_nodes_error"] = message
	}
	if nodes, found := previous["all_nodes"]; found {
		out["all_nodes"], out["all_nodes_cached"] = nodes, true
	}
}
