package backend

import (
	"context"
	"encoding/json"
	"math"
	"mihomo-tui/internal/domain"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
)

type mapSnapshotCore struct {
	mu                       sync.Mutex
	failedConfig, failedList bool
	requests                 []string
}

func mapSnapshotBackend(t *testing.T) (*Backend, *mapSnapshotCore) {
	t.Helper()
	b, _ := testBackend(t)
	c := &mapSnapshotCore{}
	history := func(delay int) []domain.Object {
		return []domain.Object{{"delay": delay, "time": "2026-12-28T12:00:00Z"}}
	}
	proxies := domain.Object{
		"PROXY":     domain.Object{"type": "Selector", "now": "Alpha", "all": []string{"Alpha", "🇯🇵 日本01"}},
		"Other":     domain.Object{"type": "Selector", "now": "🇺🇸 美国01", "all": []string{"🇺🇸 美国01"}},
		"Alpha":     domain.Object{"type": "VLESS", "alive": true, "history": history(75)},
		"Dormant":   domain.Object{"type": "Trojan", "alive": true},
		"DIRECT":    domain.Object{"type": "Direct"},
		"PASS-RULE": domain.Object{"type": "PassRule"},
		"套餐到期: 明天":  domain.Object{"type": "Trojan"},
	}
	providers := domain.Object{
		"a subscription": domain.Object{"proxies": []domain.Object{
			{"name": "🇯🇵 日本01", "type": "Trojan", "alive": true, "history": history(200), "server": "PRIVATE-MAP-HOST", "password": "PRIVATE-MAP-SECRET"},
			{"name": "Alpha", "type": "Trojan", "alive": true, "history": history(999)},
			{"name": "REJECT", "type": "Reject"},
			{"name": "剩余流量: 10GB", "type": "Trojan"},
		}},
		"b subscription": domain.Object{"proxies": []domain.Object{
			{"name": "🇺🇸 美国01", "type": "VLESS", "alive": false, "history": history(900)},
			{"name": "🇯🇵 日本01", "type": "Trojan", "alive": true, "history": history(800)},
			{"name": "Fallback", "type": "Fallback"},
			{"name": "https://example.test/", "type": "Trojan"},
		}},
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c.mu.Lock()
		defer c.mu.Unlock()
		c.requests = append(c.requests, r.Method+" "+r.URL.Path)
		if r.Method != http.MethodGet {
			t.Errorf("map snapshot changed network with %s", c.requests[len(c.requests)-1])
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		switch r.URL.Path {
		case "/configs":
			if c.failedConfig {
				http.Error(w, "PRIVATE-MAP-SECRET", http.StatusServiceUnavailable)
				return
			}
			_ = json.NewEncoder(w).Encode(domain.Object{"mode": "global", "mixed-port": 7890})
		case "/proxies":
			_ = json.NewEncoder(w).Encode(domain.Object{"proxies": proxies})
		case "/providers/proxies":
			if c.failedList {
				http.Error(w, "PRIVATE-MAP-SECRET", http.StatusServiceUnavailable)
				return
			}
			_ = json.NewEncoder(w).Encode(domain.Object{"providers": providers})
		case "/connections":
			_ = json.NewEncoder(w).Encode(domain.Object{"uploadTotal": 12, "downloadTotal": 34, "connections": []any{}})
		case "/version":
			_ = json.NewEncoder(w).Encode(domain.Object{"version": "map-test-core"})
		default:
			http.Error(w, "unexpected map request", http.StatusNotFound)
		}
	}))
	t.Cleanup(server.Close)
	api, err := NewAPI(server.URL, "controller-secret")
	if err != nil {
		t.Fatal(err)
	}
	b.api = api
	return b, c
}

func mapSnapshot(t *testing.T, b *Backend, page int) domain.Object {
	t.Helper()
	s, err := b.Snapshot(context.Background(), page, domain.Object{"group": "PROXY"})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func TestHomeMapSnapshotIncludesAllActualLeafNodes(t *testing.T) {
	b, c := mapSnapshotBackend(t)
	before, err := os.ReadFile(b.opts.ConfigFile)
	if err != nil {
		t.Fatal(err)
	}
	s := mapSnapshot(t, b, 0)
	rows := domain.Rows(s["all_nodes"])
	names, byName := []string{}, map[string]domain.Object{}
	for _, row := range rows {
		names = append(names, domain.Str(row["name"]))
		byName[domain.Str(row["name"])] = row
	}
	want := []string{"Alpha", "Dormant", "🇯🇵 日本01", "🇺🇸 美国01"}
	sort.Strings(want)
	if !reflect.DeepEqual(names, want) {
		t.Fatalf("map nodes = %v, want stable complete leaves %v", names, want)
	}
	if len(domain.Rows(s["nodes"])) != 2 {
		t.Fatal("map inventory changed chosen group membership")
	}
	for _, tc := range []struct {
		name, status, provider string
		delay                  int
	}{
		{"Alpha", "available", "", 75},
		{"🇯🇵 日本01", "available", "a subscription", 200},
		{"🇺🇸 美国01", "failed", "b subscription", 0},
		{"Dormant", "untested", "", 0},
	} {
		row := byName[tc.name]
		if row["status"] != tc.status || domain.Str(row["provider"]) != tc.provider {
			t.Errorf("wrong actual measurement/source for %s: %v", tc.name, row)
		}
		if tc.delay > 0 && domain.Int(row["delay"]) != tc.delay {
			t.Errorf("map discarded core delay for %s: %v", tc.name, row)
		}
		if tc.status != "available" && row["delay"] != nil {
			t.Errorf("map shows stale or invented delay for %s: %v", tc.name, row)
		}
	}
	serialized, _ := json.Marshal(rows)
	if strings.Contains(string(serialized), "PRIVATE-MAP") {
		t.Fatal("map snapshot exposes proxy credentials or server details")
	}
	after, err := os.ReadFile(b.opts.ConfigFile)
	if err != nil || string(before) != string(after) || s["selected"] != "Alpha" || s["mode"] != "global" {
		t.Fatal("reading map nodes changed configuration, selection or mode")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, request := range c.requests {
		if !strings.HasPrefix(request, "GET ") || strings.Contains(request, "/delay") || strings.Contains(request, "/healthcheck") {
			t.Fatalf("map reading performs a mutation or test: %s", request)
		}
	}
}

func TestHomeMapSnapshotUsesThisSessionProbeResults(t *testing.T) {
	b, _ := mapSnapshotBackend(t)
	b.delays["🇯🇵 日本01"] = domain.Object{"delay": nil, "status": "timeout", "tested_at": "2026-12-28T12:01:00Z", "error": "测试地址响应超时"}
	s := mapSnapshot(t, b, 0)
	for _, row := range domain.Rows(s["all_nodes"]) {
		if row["name"] == "🇯🇵 日本01" {
			if row["status"] != "timeout" || row["delay"] != nil || row["tested_at"] != "2026-12-28T12:01:00Z" || row["error"] != "测试地址响应超时" {
				t.Fatalf("map loses probe result and displays stale core delay: %v", row)
			}
			return
		}
	}
	t.Fatal("tested provider node missing from map")
}

func TestHomeMapSnapshotKeepsInventoryWhenControllerDisconnects(t *testing.T) {
	b, c := mapSnapshotBackend(t)
	first := mapSnapshot(t, b, 0)
	if len(domain.Rows(first["all_nodes"])) != 4 {
		t.Fatal("baseline map inventory missing")
	}
	mapSnapshot(t, b, 1)
	c.mu.Lock()
	c.failedConfig = true
	c.mu.Unlock()
	s := mapSnapshot(t, b, 0)
	if !reflect.DeepEqual(domain.Rows(first["all_nodes"]), domain.Rows(s["all_nodes"])) || s["all_nodes_cached"] != true || domain.Str(s["all_nodes_error"]) == "" {
		t.Fatalf("disconnected controller looks like an empty map: %v", s["all_nodes"])
	}
}

func TestHomeMapSnapshotReportsProviderReadFailure(t *testing.T) {
	b, c := mapSnapshotBackend(t)
	first := mapSnapshot(t, b, 0)
	c.mu.Lock()
	c.failedList = true
	c.mu.Unlock()
	s := mapSnapshot(t, b, 0)
	if len(domain.Rows(s["all_nodes"])) != 4 || !reflect.DeepEqual(domain.Rows(first["all_nodes"]), domain.Rows(s["all_nodes"])) || s["all_nodes_cached"] != true || domain.Str(s["all_nodes_error"]) == "" {
		t.Fatal("partial provider read erased cached map leaves")
	}
	b2, c2 := mapSnapshotBackend(t)
	c2.mu.Lock()
	c2.failedList = true
	c2.mu.Unlock()
	initial := mapSnapshot(t, b2, 0)
	if _, fabricated := initial["all_nodes"]; fabricated || domain.Str(initial["all_nodes_error"]) == "" {
		t.Fatal("first provider error fabricated an empty successful map inventory")
	}
	serialized, _ := json.Marshal(initial)
	if strings.Contains(string(serialized), "PRIVATE-MAP-SECRET") {
		t.Fatal("provider error exposed response body")
	}
}

func TestMapMeasurementsRejectInvalidHistoryDelay(t *testing.T) {
	for _, tc := range []struct {
		name  string
		value any
		valid bool
	}{
		{"text", "oops", false}, {"numeric text", "120", false},
		{"boolean", true, false}, {"object", domain.Object{}, false},
		{"nil", nil, false}, {"negative", -1, false},
		{"fraction", 12.5, false}, {"nan", math.NaN(), false},
		{"infinity", math.Inf(1), false},
		{"raw number", json.Number("120"), true},
		{"cloned number", float64(120), true}, {"native integer", 120, true},
		{"unsigned integer", uint64(120), true}, {"zero", 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := &Backend{delays: map[string]domain.Object{}}
			row := b.measuredNode("JP", domain.Object{"type": "Trojan", "alive": true, "history": []domain.Object{{"delay": tc.value, "time": "2026-12-28T12:00:00Z"}}}, "subscription")
			if tc.valid {
				if row["status"] != "available" || row["delay"] == nil {
					t.Fatalf("valid delay rejected: %v", row)
				}
			} else if row["status"] != "error" || row["delay"] != nil || domain.Str(row["error"]) == "" {
				t.Fatalf("invalid history becomes a green node: %v", row)
			}
		})
	}
}

func TestMapMeasurementsUseLatestHistoryOrProbe(t *testing.T) {
	for _, tc := range []struct {
		name         string
		cache        domain.Object
		historyDelay any
		historyTime  string
		alive        bool
		status       string
		delay        any
	}{
		{"old success new failure", domain.Object{"status": "available", "delay": 75, "tested_at": "2026-12-28T12:00:00.100Z"}, 0, "2026-12-28T12:00:00.200Z", false, "failed", nil},
		{"new timeout old success", domain.Object{"status": "timeout", "delay": nil, "tested_at": "2026-12-28T12:00:00.300Z", "error": "测试地址响应超时"}, 125, "2026-12-28T12:00:00.200Z", true, "timeout", nil},
		{"new core delay", domain.Object{"status": "available", "delay": 75, "tested_at": "2026-12-28T12:00:00Z"}, 125, "2026-12-28T12:00:00.200Z", true, "available", 125},
		{"new success old success", domain.Object{"status": "available", "delay": 75, "tested_at": "2026-12-28T12:00:00.300Z"}, 125, "2026-12-28T12:00:00.200Z", true, "available", 75},
		{"equal old success core failure", domain.Object{"status": "available", "delay": 75, "tested_at": "2026-12-28T12:00:00.200Z"}, 0, "2026-12-28T12:00:00.200Z", false, "failed", nil},
		{"invalid cache time core failure", domain.Object{"status": "available", "delay": 75, "tested_at": "unknown"}, 0, "2026-12-28T12:00:00.200Z", false, "failed", nil},
		{"undated core failure", domain.Object{"status": "available", "delay": 75, "tested_at": "2026-12-28T12:00:00.300Z"}, 0, "unknown", false, "failed", nil},
		{"equal timeout classified", domain.Object{"status": "timeout", "delay": nil, "tested_at": "2026-12-28T12:00:00.200Z", "error": "测试地址响应超时"}, 0, "2026-12-28T12:00:00.200Z", false, "timeout", nil},
		{"invalid newer core delay", domain.Object{"status": "available", "delay": 75, "tested_at": "2026-12-28T12:00:00.100Z"}, "oops", "2026-12-28T12:00:00.200Z", true, "error", nil},
		{"invalid newer cached delay", domain.Object{"status": "available", "delay": true, "tested_at": "2026-12-28T12:00:00.300Z"}, 125, "2026-12-28T12:00:00.200Z", true, "error", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := &Backend{delays: map[string]domain.Object{"JP": tc.cache}}
			row := b.measuredNode("JP", domain.Object{"type": "Trojan", "alive": tc.alive, "history": []domain.Object{{"delay": tc.historyDelay, "time": tc.historyTime}}}, "subscription")
			if row["status"] != tc.status || tc.delay == nil && row["delay"] != nil || tc.delay != nil && domain.Num(row["delay"]) != domain.Num(tc.delay) {
				t.Fatalf("wrong measurement priority: %v, want %s/%v", row, tc.status, tc.delay)
			}
			if (tc.status == "timeout" || tc.status == "error") && domain.Str(row["error"]) == "" {
				t.Fatalf("measurement lacks a safe explanation: %v", row)
			}
		})
	}
}

func TestNodeProbeTimestampPreservesWithinSecondClassification(t *testing.T) {
	b, _ := testBackend(t)
	var mu sync.Mutex
	coreTime := ""
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/proxies":
			_ = json.NewEncoder(w).Encode(domain.Object{"proxies": domain.Object{"JP": domain.Object{"type": "Trojan"}}})
		case "/providers/proxies":
			_ = json.NewEncoder(w).Encode(domain.Object{"providers": domain.Object{}})
		default:
			mu.Lock()
			coreTime = time.Now().UTC().Format(time.RFC3339Nano)
			mu.Unlock()
			http.Error(w, "Timeout", http.StatusGatewayTimeout)
		}
	}))
	t.Cleanup(server.Close)
	api, err := NewAPI(server.URL, "controller-secret")
	if err != nil {
		t.Fatal(err)
	}
	b.api = api
	if _, err = b.Perform(context.Background(), "nodes.test", domain.Object{"scope": "all"}, nil); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	observedAt := coreTime
	mu.Unlock()
	row := b.measuredNode("JP", domain.Object{"type": "Trojan", "alive": false, "history": []domain.Object{{"delay": 0, "time": observedAt}}}, "")
	if row["status"] != "timeout" || row["delay"] != nil || row["error"] != "测试地址响应超时" {
		t.Fatalf("timestamp truncation discarded this probe's timeout category: %v", row)
	}
}
