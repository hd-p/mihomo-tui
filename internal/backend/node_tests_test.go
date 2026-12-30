package backend

import (
	"context"
	"encoding/json"
	"errors"
	"mihomo-tui/internal/domain"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"reflect"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"
)

// Match the core's separate namespaces: provider nodes are absent from /proxies.
func providerTestBackend(t *testing.T) (*Backend, *[]string, *sync.Mutex) {
	t.Helper()
	b, _ := testBackend(t)
	jp := "🇯🇵 日本/01 + #%"
	us := "🇺🇸 美国02"
	provider := "a/订阅 甲"
	proxies := domain.Object{
		"PROXY":  domain.Object{"type": "Selector", "now": jp, "all": []string{"Static", "Duplicate", jp, jp, "DIRECT", "Pass", "PassRule", "Fallback", "剩余流量: 10GB"}},
		"Static": domain.Object{"type": "VLESS"}, "Duplicate": domain.Object{"type": "Trojan"},
		"DIRECT": domain.Object{"type": "Direct"}, "Pass": domain.Object{"type": "Pass"}, "PassRule": domain.Object{"type": "PassRule"},
		"Fallback":   domain.Object{"type": "Fallback", "all": []string{jp}},
		"剩余流量: 10GB": domain.Object{"type": "VLESS"},
	}
	providers := domain.Object{
		provider: domain.Object{"proxies": []domain.Object{{"name": jp, "type": "Trojan"}, {"name": "Duplicate", "type": "Trojan"}, {"name": "Reject", "type": "RejectDrop"}, {"name": "套餐到期: 明天", "type": "VLESS"}, {"name": "https://example.test", "type": "VLESS"}}},
		"b 订阅":   domain.Object{"proxies": []domain.Object{{"name": us, "type": "VLESS"}, {"name": jp, "type": "Trojan"}, {"name": "Compatible", "type": "Compatible"}, {"name": "PassRule", "type": "PassRule"}}},
	}
	allowed := map[string]bool{
		"/proxies/Static/delay": true, "/proxies/Duplicate/delay": true,
		"/providers/proxies/" + url.PathEscape(provider) + "/" + url.PathEscape(jp) + "/healthcheck": true,
		"/providers/proxies/" + url.PathEscape("b 订阅") + "/" + url.PathEscape(us) + "/healthcheck":   true,
	}
	requests := []string{}
	mu := &sync.Mutex{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Errorf("node test changed core with %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		switch r.URL.Path {
		case "/proxies":
			_ = json.NewEncoder(w).Encode(domain.Object{"proxies": proxies})
		case "/providers/proxies":
			_ = json.NewEncoder(w).Encode(domain.Object{"providers": providers})
		default:
			mu.Lock()
			requests = append(requests, r.URL.EscapedPath())
			mu.Unlock()
			if !allowed[r.URL.EscapedPath()] {
				http.Error(w, "Resource not found", http.StatusNotFound)
				return
			}
			if r.URL.Query().Get("url") != "https://www.gstatic.com/generate_204" || r.URL.Query().Get("timeout") != "5000" {
				t.Errorf("wrong test query %s", r.URL.RawQuery)
			}
			_ = json.NewEncoder(w).Encode(domain.Object{"delay": 42})
		}
	}))
	t.Cleanup(server.Close)
	api, err := NewAPI(server.URL, "controller-secret")
	if err != nil {
		t.Fatal(err)
	}
	b.api = api
	return b, &requests, mu
}

func TestNodeTestsUseProviderNamespace(t *testing.T) {
	for _, tc := range []struct {
		name, action string
		payload      domain.Object
		want         []string
	}{
		{"single", "node.test", domain.Object{"group": "PROXY", "name": "🇯🇵 日本/01 + #%"}, []string{"🇯🇵 日本/01 + #%"}},
		{"group", "nodes.test", domain.Object{"group": "PROXY", "scope": "group"}, []string{"Static", "Duplicate", "🇯🇵 日本/01 + #%"}},
		{"all", "nodes.test", domain.Object{"scope": "all"}, []string{"Static", "Duplicate", "🇯🇵 日本/01 + #%", "🇺🇸 美国02"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b, requests, mu := providerTestBackend(t)
			before, err := os.ReadFile(b.opts.ConfigFile)
			if err != nil {
				t.Fatal(err)
			}
			result, err := b.Perform(context.Background(), tc.action, tc.payload, nil)
			if err != nil {
				t.Fatal(err)
			}
			names := []string{}
			for _, row := range domain.Rows(result["results"]) {
				names = append(names, domain.Str(row["name"]))
				if row["status"] != "available" || domain.Int(row["delay"]) != 42 {
					t.Errorf("provider/static node was not tested successfully: %v", row)
				}
			}
			sort.Strings(names)
			sort.Strings(tc.want)
			if !reflect.DeepEqual(names, tc.want) {
				t.Errorf("tested nodes = %v, want %v", names, tc.want)
			}
			mu.Lock()
			if len(*requests) != len(tc.want) {
				t.Errorf("tested %d paths, want %d: %v", len(*requests), len(tc.want), *requests)
			}
			mu.Unlock()
			after, err := os.ReadFile(b.opts.ConfigFile)
			if err != nil || string(after) != string(before) {
				t.Fatal("node testing changed config")
			}
			if strings.Contains(domain.Str(result["message"]), "PRIVATE") {
				t.Fatal("unsafe result")
			}
		})
	}
}

func testFailureBackend(t *testing.T, slow bool) *Backend {
	t.Helper()
	b, _ := testBackend(t)
	statuses := map[string]int{"success": 200, "unavailable": 503, "timeout": 504, "missing": 404, "auth": 401}
	if slow {
		statuses = map[string]int{"success": 200}
		if err := b.setSetting("test_timeout_ms", 100); err != nil {
			t.Fatal(err)
		}
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/proxies":
			proxies := domain.Object{}
			for name := range statuses {
				proxies[name] = domain.Object{"type": "Trojan"}
			}
			_ = json.NewEncoder(w).Encode(domain.Object{"proxies": proxies})
		case "/providers/proxies":
			_ = json.NewEncoder(w).Encode(domain.Object{"providers": domain.Object{}})
		default:
			name := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/proxies/"), "/delay")
			code := statuses[name]
			if code == 200 {
				if slow {
					time.Sleep(150 * time.Millisecond)
				}
				_ = json.NewEncoder(w).Encode(domain.Object{"delay": 42})
			} else {
				http.Error(w, "password=PRIVATE-TEST-SECRET", code)
			}
		}
	}))
	t.Cleanup(server.Close)
	api, err := NewAPI(server.URL, "controller-secret")
	if err != nil {
		t.Fatal(err)
	}
	b.api = api
	return b
}

func TestNodeTestsClassifyProbeFailures(t *testing.T) {
	b := testFailureBackend(t, false)
	result, err := b.Perform(context.Background(), "nodes.test", domain.Object{"scope": "all"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{"success": "available", "unavailable": "failed", "timeout": "timeout", "missing": "error", "auth": "error"}
	for _, row := range domain.Rows(result["results"]) {
		if row["status"] != want[domain.Str(row["name"])] {
			t.Errorf("wrong failure category: %v", row)
		}
		if row["status"] != "available" && domain.Str(row["error"]) == "" {
			t.Errorf("missing safe failure explanation: %v", row)
		}
	}
	if domain.Int(result["successful"]) != 1 || domain.Int(result["failed"]) != 1 || domain.Int(result["timed_out"]) != 1 || domain.Int(result["errors"]) != 2 {
		t.Errorf("wrong test summary: %v", result)
	}
	raw, _ := json.Marshal(result)
	if strings.Contains(string(raw), "PRIVATE-TEST-SECRET") {
		t.Fatal("controller body leaked into result")
	}
}

func TestNodeTestsAllowCoreResponseMargin(t *testing.T) {
	b := testFailureBackend(t, true)
	result, err := b.Perform(context.Background(), "nodes.test", domain.Object{"scope": "all"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	rows := domain.Rows(result["results"])
	if len(rows) != 1 || rows[0]["status"] != "available" {
		t.Fatalf("client stopped before core could send the completed result: %v", result)
	}
}

func TestNodeTestsRejectInvalidDelayResponses(t *testing.T) {
	b, _ := testBackend(t)
	bodies := map[string]string{
		"empty": `{}`, "string": `{"delay":"oops"}`, "bool": `{"delay":true}`,
		"object": `{"delay":{}}`, "negative": `{"delay":-1}`, "null": `{"delay":null}`,
		"zero": `{"delay":0}`,
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/proxies":
			proxies := domain.Object{}
			for name := range bodies {
				proxies[name] = domain.Object{"type": "Trojan"}
			}
			_ = json.NewEncoder(w).Encode(domain.Object{"proxies": proxies})
		case "/providers/proxies":
			_ = json.NewEncoder(w).Encode(domain.Object{"providers": domain.Object{}})
		default:
			name := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/proxies/"), "/delay")
			_, _ = w.Write([]byte(bodies[name]))
		}
	}))
	t.Cleanup(server.Close)
	api, err := NewAPI(server.URL, "controller-secret")
	if err != nil {
		t.Fatal(err)
	}
	b.api = api
	result, err := b.Perform(context.Background(), "nodes.test", domain.Object{"scope": "all"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range domain.Rows(result["results"]) {
		if row["name"] == "zero" {
			if row["status"] != "available" || row["delay"] == nil || domain.Int(row["delay"]) != 0 {
				t.Errorf("valid integer zero rejected: %v", row)
			}
		} else if row["status"] != "error" || row["delay"] != nil || domain.Str(row["error"]) == "" {
			t.Errorf("invalid response treated as a node result: %v", row)
		}
	}
	if domain.Int(result["successful"]) != 1 || domain.Int(result["failed"]) != 0 || domain.Int(result["errors"]) != len(bodies)-1 {
		t.Errorf("invalid responses counted incorrectly: %v", result)
	}
}

func TestAPIResponseBodyPreservesDeadline(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		w.(http.Flusher).Flush()
		select {
		case <-r.Context().Done():
		case <-time.After(200 * time.Millisecond):
			_, _ = w.Write([]byte(`{"delay":42}`))
		}
	}))
	t.Cleanup(server.Close)
	api, err := NewAPI(server.URL, "controller-secret")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	var response domain.Object
	err = api.Request(ctx, http.MethodGet, "/proxies/node/delay", nil, &response)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("response body timeout lost its deadline: %v", err)
	}
}
