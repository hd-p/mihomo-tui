package backend

import (
	"context"
	"encoding/json"
	"errors"
	"gopkg.in/yaml.v3"
	"mihomo-tui/internal/domain"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

type testCore struct {
	mu                                 sync.Mutex
	config                             domain.Object
	selected                           string
	failedRead, ignorePatch, failPatch bool
	auth                               []string
	tests                              int
}

func testBackend(t *testing.T) (*Backend, *testCore) {
	t.Helper()
	c := &testCore{config: domain.Object{"mode": "rule", "mixed-port": 7890, "allow-lan": false, "bind-address": "127.0.0.1", "tun": domain.Object{"enable": false}}, selected: "Node A"}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c.mu.Lock()
		defer c.mu.Unlock()
		c.auth = append(c.auth, r.Header.Get("Authorization"))
		switch {
		case r.URL.Path == "/configs":
			if r.Method == "PATCH" {
				if c.failPatch {
					http.Error(w, "password=DO-NOT-DISPLAY", 500)
					return
				}
				var p domain.Object
				_ = json.NewDecoder(r.Body).Decode(&p)
				if !c.ignorePatch {
					for k, v := range p {
						c.config[k] = v
					}
				}
			}
			_ = json.NewEncoder(w).Encode(c.config)
		case r.URL.Path == "/proxies":
			_ = json.NewEncoder(w).Encode(domain.Object{"proxies": domain.Object{"PROXY": domain.Object{"type": "Selector", "all": []string{"Node A", "Node B"}, "now": c.selected}, "Node A": domain.Object{"type": "VLESS"}, "Node B": domain.Object{"type": "Trojan"}}})
		case r.URL.Path == "/proxies/PROXY":
			if r.Method == "PUT" {
				var p domain.Object
				_ = json.NewDecoder(r.Body).Decode(&p)
				c.selected = domain.Str(p["name"])
			}
			if c.failedRead {
				http.Error(w, "token=PRIVATE", 500)
				return
			}
			_ = json.NewEncoder(w).Encode(domain.Object{"now": c.selected})
		case strings.HasSuffix(r.URL.Path, "/delay"):
			c.tests++
			_ = json.NewEncoder(w).Encode(domain.Object{"delay": 40})
		case r.URL.Path == "/connections":
			_ = json.NewEncoder(w).Encode(domain.Object{"uploadTotal": 123, "downloadTotal": 456, "connections": []any{}})
		case r.URL.Path == "/version":
			_ = json.NewEncoder(w).Encode(domain.Object{"version": "test-core"})
		case strings.HasPrefix(r.URL.Path, "/providers/"):
			_ = json.NewEncoder(w).Encode(domain.Object{"providers": domain.Object{}})
		default:
			http.Error(w, "unknown", 404)
		}
	}))
	t.Cleanup(server.Close)
	root := t.TempDir()
	state := filepath.Join(root, "state")
	_ = os.Mkdir(state, 0700)
	config := filepath.Join(root, "config.yaml")
	_ = os.WriteFile(config, []byte("mode: rule\nmixed-port: 7890\nallow-lan: false\nbind-address: 127.0.0.1\nsecret: controller-secret\nproxies:\n - {name: Node A, type: direct}\n - {name: Node B, type: direct}\nproxy-groups:\n - {name: PROXY, type: select, proxies: [Node A, Node B]}\nrules: [MATCH,PROXY]\ntun: {enable: false}\n"), 0600)
	binary := filepath.Join(root, "mihomo")
	_ = os.WriteFile(binary, []byte("#!/bin/sh\nexit 0\n"), 0700)
	device := filepath.Join(root, "device")
	_ = os.WriteFile(device, nil, 0600)
	interfaces := filepath.Join(root, "interfaces")
	_ = os.Mkdir(interfaces, 0700)
	api, e := NewAPI(server.URL, "controller-secret")
	if e != nil {
		t.Fatal(e)
	}
	uid, gid := os.Geteuid(), os.Getegid()
	o := Options{StateDir: state, ConfigFile: config, CoreBinary: binary, LockFile: filepath.Join(root, "apply.lock"), TunStateDir: filepath.Join(root, "tunroot", "tun"), DropIn: filepath.Join(root, "service.d", "tun.conf"), TunInterfaceDir: interfaces, TunDevice: device, TunExpectedUID: &uid, TunExpectedGID: &gid, RollbackProgram: binary, API: api, Runner: func(ctx context.Context, name string, args ...string) (string, error) {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		if name == "systemctl" && len(args) > 0 && args[0] == "show" {
			return "ActiveState=active\nUnitFileState=enabled\nMainPID=1234\n", nil
		}
		return "", nil
	}}
	b, e := New(o)
	if e != nil {
		t.Fatal(e)
	}
	if e = b.Bootstrap(context.Background()); e != nil {
		t.Fatal(e)
	}
	t.Cleanup(func() { _ = b.Close() })
	return b, c
}
func TestSnapshotAndTestsDoNotChangeNetwork(t *testing.T) {
	b, c := testBackend(t)
	before, _ := os.ReadFile(b.opts.ConfigFile)
	s, e := b.Snapshot(context.Background(), 0, nil)
	if e != nil {
		t.Fatal(e)
	}
	if s["selected"] != "Node A" || domain.Int(domain.Obj(s["settings"])["mixed_port"]) != 7890 {
		t.Fatal(s)
	}
	_, e = b.Perform(context.Background(), "nodes.test", domain.Object{"scope": "all"}, nil)
	if e != nil {
		t.Fatal(e)
	}
	after, _ := os.ReadFile(b.opts.ConfigFile)
	if string(before) != string(after) || c.selected != "Node A" || c.config["mode"] != "rule" {
		t.Fatal("read/test mutated network")
	}
	if c.tests != 2 {
		t.Fatal(c.tests)
	}
}
func TestConfigValidationAndReadbackRollback(t *testing.T) {
	b, c := testBackend(t)
	before, _ := os.ReadFile(b.opts.ConfigFile)
	c.ignorePatch = true
	_, e := b.Perform(context.Background(), "mode.set", domain.Object{"mode": "global"}, nil)
	if e == nil {
		t.Fatal("ignored patch accepted")
	}
	after, _ := os.ReadFile(b.opts.ConfigFile)
	if string(before) != string(after) {
		t.Fatal("config failed to restore")
	}
	c.ignorePatch = false
	_, e = b.Perform(context.Background(), "mode.set", domain.Object{"mode": "global"}, nil)
	if e != nil || c.config["mode"] != "global" {
		t.Fatal(e)
	}
}
func TestNodeSelectionPersistsAndRejectsInvalidMembers(t *testing.T) {
	b, c := testBackend(t)
	_, e := b.Perform(context.Background(), "node.select", domain.Object{"group": "PROXY", "name": "Node B"}, nil)
	if e != nil {
		t.Fatal(e)
	}
	if c.selected != "Node B" {
		t.Fatal("not selected")
	}
	rows, e := b.manager.List()
	if e != nil || len(rows) != 1 {
		t.Fatal(e)
	}
	if domain.Obj(rows[0]["selections"])["PROXY"] != "Node B" {
		t.Fatal(rows)
	}
	_, e = b.Perform(context.Background(), "node.select", domain.Object{"group": "PROXY", "name": "foreign"}, nil)
	if e == nil || c.selected != "Node B" {
		t.Fatal("invalid member selected")
	}
}
func TestAPIRedirectNeverForwardsCredentials(t *testing.T) {
	received := false
	target := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { received = true }))
	defer target.Close()
	source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, target.URL, 302) }))
	defer source.Close()
	api, _ := NewAPI(source.URL, "PRIVATE")
	var out domain.Object
	e := api.Request(context.Background(), "GET", "/configs", nil, &out)
	if e == nil || received || strings.Contains(e.Error(), "PRIVATE") {
		t.Fatal("redirect or credential leak")
	}
}
func TestAPIResponsesAreBoundedPreciseAndPrivate(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/auth" {
			http.Error(w, "token=PRIVATE", 401)
			return
		}
		_, _ = w.Write([]byte(`{"total":9007199254740993}`))
	}))
	defer server.Close()
	api, _ := NewAPI(server.URL, "PRIVATE")
	var out domain.Object
	if e := api.Request(context.Background(), "GET", "/configs", nil, &out); e != nil {
		t.Fatal(e)
	}
	if out["total"].(json.Number).String() != "9007199254740993" {
		t.Fatal("precision lost")
	}
	e := api.Request(context.Background(), "GET", "/auth", nil, &out)
	if e == nil || strings.Contains(e.Error(), "PRIVATE") {
		t.Fatal("auth failure leak")
	}
}
func TestSettingsRejectBadTypesAndProtectRemoteCredentials(t *testing.T) {
	for _, v := range []any{nil, true, "abc", "12", .5} {
		if e := validateSetting("auto_update_seconds", v); e == nil {
			t.Fatal("invalid setting", v)
		}
	}
	if e := validateSetting("control_url", "http://192.168.50.9:9090"); e == nil {
		t.Fatal("plaintext remote")
	}
	b, _ := testBackend(t)
	if e := b.setSetting("control_token", "INDEPENDENT-SECRET"); e != nil {
		t.Fatal(e)
	}
	cfg, e := b.settings(false)
	if e != nil || cfg["control_token"] != "********" {
		t.Fatal("token exposed")
	}
}
func TestTunIndependentTimerFailureLeavesOriginalUntouched(t *testing.T) {
	b, _ := testBackend(t)
	before, _ := os.ReadFile(b.opts.ConfigFile)
	b.opts.Runner = func(_ context.Context, name string, args ...string) (string, error) {
		if name == "systemd-run" {
			return "", errors.New("timer failed")
		}
		return "", nil
	}
	_, e := b.TunSet(context.Background(), true)
	if e == nil {
		t.Fatal("timer failure accepted")
	}
	after, _ := os.ReadFile(b.opts.ConfigFile)
	if string(before) != string(after) {
		t.Fatal("TUN changed before timer")
	}
	if _, e = os.Stat(b.tunPath("pending.json")); !os.IsNotExist(e) {
		t.Fatal("unarmed pending")
	}
}
func TestTunPendingSurvivesUnknownStateAndRequiresRoot(t *testing.T) {
	b, _ := testBackend(t)
	if e := domain.PrivateDir(filepath.Dir(b.opts.TunStateDir)); e != nil {
		t.Fatal(e)
	}
	if e := domain.PrivateDir(b.opts.TunStateDir); e != nil {
		t.Fatal(e)
	}
	_ = domain.WriteJSON(b.tunPath("pending.json"), domain.Object{"version": 1, "expires": time.Now().Unix() + 90, "config": domain.Object{"uid": os.Geteuid(), "gid": os.Getegid(), "mode": 0600}})
	s, e := b.TunStatus(context.Background())
	if e != nil || s["pending"] != true {
		t.Fatal(e)
	}
	_ = os.WriteFile(b.tunPath("pending.json"), []byte("broken"), 0600)
	if _, e = b.TunStatus(context.Background()); e == nil {
		t.Fatal("unknown pending ignored")
	}
	if _, e = b.Perform(context.Background(), "mode.set", domain.Object{"mode": "global"}, nil); e == nil {
		t.Fatal("unknown TUN allowed config mutation")
	}
	other := os.Geteuid() + 1
	b.opts.TunExpectedUID = &other
	if _, e = b.TunSet(context.Background(), true); e == nil {
		t.Fatal("nonroot allowed")
	}
}
func TestGVariantProxyValuesRoundTrip(t *testing.T) {
	for key, v := range managedProxy(7890) {
		got, e := gparse(key, gformat(v))
		if e != nil {
			t.Fatal(key, e)
		}
		if key == proxyBase+"/mode" && got != "manual" {
			t.Fatal(got)
		}
	}
	v, e := gunquote(gquote("a'b\\c"))
	if e != nil || v != "a'b\\c" {
		t.Fatal(v, e)
	}
}
func TestTunEnableConfirmAndDisableUsesNativeTimerAndOriginalMetadata(t *testing.T) {
	b, c := testBackend(t)
	before, _ := os.ReadFile(b.opts.ConfigFile)
	armed := false
	b.opts.Runner = func(_ context.Context, name string, args ...string) (string, error) {
		if name == "systemd-run" {
			armed = true
			if args[len(args)-1] != "--pending-only" || !strings.Contains(strings.Join(args, " "), b.opts.RollbackProgram+" tun rollback") {
				t.Fatal("wrong native rollback entry")
			}
			return "", nil
		}
		if name == "systemctl" && len(args) > 0 && args[0] == "restart" {
			raw, e := os.ReadFile(b.opts.ConfigFile)
			if e != nil {
				return "", e
			}
			var cfg domain.Object
			_ = yaml.Unmarshal(raw, &cfg)
			enabled := domain.Bool(domain.Obj(cfg["tun"])["enable"])
			c.mu.Lock()
			c.config["tun"] = domain.Object{"enable": enabled}
			c.mu.Unlock()
			if enabled {
				_ = os.Mkdir(filepath.Join(b.opts.TunInterfaceDir, "mihomo-tun"), 0700)
			} else {
				_ = os.Remove(filepath.Join(b.opts.TunInterfaceDir, "mihomo-tun"))
			}
		}
		return "", nil
	}
	s, e := b.TunSet(context.Background(), true)
	if e != nil || !armed || s["pending"] != true || s["enabled"] != true {
		t.Fatal(s, e)
	}
	s, e = b.TunConfirm(context.Background())
	if e != nil || s["pending"] != false || s["enabled"] != true {
		t.Fatal(s, e)
	}
	s, e = b.TunSet(context.Background(), false)
	if e != nil || s["enabled"] != false {
		t.Fatal(s, e)
	}
	raw, _ := os.ReadFile(b.opts.ConfigFile)
	var old, after domain.Object
	_ = yaml.Unmarshal(before, &old)
	_ = yaml.Unmarshal(raw, &after)
	if old["mode"] != after["mode"] || old["secret"] != after["secret"] || domain.Bool(domain.Obj(after["tun"])["enable"]) {
		t.Fatal("TUN changed unrelated config")
	}
	if _, e = os.Stat(b.tunPath("confirmed.json")); !os.IsNotExist(e) {
		t.Fatal("recovery not cleared")
	}
}
func TestSafeLogsHideURLsAndRawNodeCredentials(t *testing.T) {
	b, _ := testBackend(t)
	file := b.opts.ConfigFile
	f, e := os.OpenFile(file, os.O_APPEND|os.O_WRONLY, 0)
	if e != nil {
		t.Fatal(e)
	}
	_, _ = f.WriteString("password: UNIQUE-NODE-PASSWORD\n")
	_ = f.Close()
	s := b.Safe("dial failed UNIQUE-NODE-PASSWORD vless://UUID@host?secret=PRIVATE https://host/sub/PRIVATE-LINK")
	for _, secret := range []string{"UNIQUE-NODE-PASSWORD", "UUID@host", "PRIVATE-LINK", "controller-secret"} {
		if strings.Contains(s, secret) {
			t.Fatal("credential leak", s)
		}
	}
}
func TestModeChangePreservesConfigPermissionsForCoreUser(t *testing.T) {
	b, _ := testBackend(t)
	if e := os.Chmod(b.opts.ConfigFile, 0640); e != nil {
		t.Fatal(e)
	}
	if os.Geteuid() == 0 {
		if e := os.Chown(b.opts.ConfigFile, 0, 998); e != nil {
			t.Fatal(e)
		}
	}
	before, e := os.Stat(b.opts.ConfigFile)
	if e != nil {
		t.Fatal(e)
	}
	_, e = b.Perform(context.Background(), "mode.set", domain.Object{"mode": "global"}, nil)
	if e != nil {
		t.Fatal(e)
	}
	after, e := os.Stat(b.opts.ConfigFile)
	if e != nil {
		t.Fatal(e)
	}
	a, c := before.Sys().(*syscall.Stat_t), after.Sys().(*syscall.Stat_t)
	if a.Uid != c.Uid || a.Gid != c.Gid || before.Mode().Perm() != after.Mode().Perm() {
		t.Fatal("core user lost access")
	}
}
func TestCollectorAlwaysSamplesLocalController(t *testing.T) {
	b, _ := testBackend(t)
	remote, e := NewAPI("https://example.invalid", "INDEPENDENT")
	if e != nil {
		t.Fatal(e)
	}
	b.api = remote
	if e = b.Collect(context.Background(), true); e != nil {
		t.Fatal(e)
	}
	metadata, e := b.stats.Metadata()
	if e != nil || metadata["status"] != "collecting" || b.api != b.local {
		t.Fatal("local collector followed remote controller", metadata, e)
	}
}
