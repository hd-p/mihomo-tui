package profiles

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"mihomo-tui/internal/domain"
)

const full = `# keep original policy
mixed-port: 7890
allow-lan: false
bind-address: 127.0.0.1
mode: rule
external-controller: 127.0.0.1:9090
secret: controller-private-token
tun: {enable: false}
proxies:
  - {name: Hong Kong, type: ss, server: proxy.example, port: 443, cipher: aes-128-gcm, password: node-private-password}
proxy-groups:
  - {name: Streaming, type: select, proxies: [Hong Kong, DIRECT]}
  - {name: Fallback, type: fallback, proxies: [Hong Kong], url: 'https://test.example/check', interval: 300}
rules: [DOMAIN-SUFFIX,example.org,Streaming, MATCH,DIRECT]
rule-providers:
  ads: {type: file, behavior: domain, path: /var/lib/mihomo/rules/ads.yaml}
`
const nodes = `proxies:
  - {name: Tokyo, type: ss, server: node.example, port: 443, cipher: aes-128-gcm, password: never-show-this}
`

type fakeCore struct {
	document       domain.Object
	selected       domain.Object
	loads          [][]byte
	failLoad       bool
	rejectReadback bool
	offline        bool
}

func (f *fakeCore) Request(ctx context.Context, method, path string, payload any, out any) error {
	if f.offline {
		return errors.New("https://secret.example/private?token=raw-secret")
	}
	var result any = domain.Object{}
	switch {
	case method == "PUT" && strings.HasPrefix(path, "/configs"):
		b := []byte(domain.Str(domain.Obj(payload)["payload"]))
		d, e := parseDocument(b)
		if e != nil {
			return e
		}
		f.document = d.object
		f.loads = append(f.loads, b)
		if f.failLoad {
			f.failLoad = false
			return errors.New("password: raw-secret")
		}
	case method == "PATCH" && path == "/configs":
		for k, v := range domain.Obj(payload) {
			f.document[k] = v
		}
	case method == "GET" && path == "/configs":
		c := domain.Object{}
		for k, v := range f.document {
			if k != "proxies" && k != "proxy-groups" && k != "rules" && k != "rule-providers" && k != "secret" {
				c[k] = v
			}
		}
		if c["mode"] == nil {
			c["mode"] = "rule"
		}
		if f.rejectReadback && len(f.loads) == 1 {
			c["mode"] = "unknown"
		}
		result = c
	case method == "GET" && path == "/proxies":
		p := domain.Object{}
		for _, n := range domain.Rows(f.document["proxies"]) {
			p[domain.Str(n["name"])] = n
		}
		for _, g := range domain.Rows(f.document["proxy-groups"]) {
			name := domain.Str(g["name"])
			selected := f.selected[name]
			all := anyRows(g["proxies"])
			if selected == nil && len(all) > 0 {
				selected = all[0]
			}
			p[name] = domain.Object{"type": g["type"], "all": all, "now": selected}
		}
		result = domain.Object{"proxies": p}
	case method == "GET" && path == "/rules":
		result = domain.Object{"rules": anyRows(f.document["rules"])}
	case method == "PUT" && strings.HasPrefix(path, "/proxies/"):
		name, _ := url.PathUnescape(strings.TrimPrefix(path, "/proxies/"))
		f.selected[name] = domain.Obj(payload)["name"]
	default:
		return fmt.Errorf("unexpected request %s %s", method, path)
	}
	if out != nil {
		b, e := json.Marshal(result)
		if e != nil {
			return e
		}
		return json.Unmarshal(b, out)
	}
	return nil
}

type fixture struct {
	m           *Manager
	core        *fakeCore
	dir, config string
}

func setup(t *testing.T) *fixture {
	t.Helper()
	dir := t.TempDir()
	config := filepath.Join(dir, "active.yaml")
	if e := os.WriteFile(config, []byte(full), 0640); e != nil {
		t.Fatal(e)
	}
	d, e := parseDocument([]byte(full))
	if e != nil {
		t.Fatal(e)
	}
	core := &fakeCore{document: d.object, selected: domain.Object{"Streaming": "Hong Kong"}}
	m, e := New(Options{Root: filepath.Join(dir, "state"), ConfigFile: config, ProviderFile: filepath.Join(dir, "subscription.yaml"), LockFile: filepath.Join(dir, "apply.lock"), TunStateDir: filepath.Join(dir, "tun"), SubscriptionFile: filepath.Join(dir, "subscription-url.txt"), ValidationSecret: "controller-private-token", Controller: core})
	if e != nil {
		t.Fatal(e)
	}
	m.validator = func(_ context.Context, path string) error {
		b, e := os.ReadFile(path)
		if e != nil {
			return e
		}
		_, e = parseDocument(b)
		return e
	}
	return &fixture{m, core, dir, config}
}
func (f *fixture) add(t *testing.T, name, content string) domain.Object {
	t.Helper()
	path := filepath.Join(f.dir, name+".yaml")
	if e := os.WriteFile(path, []byte(content), 0600); e != nil {
		t.Fatal(e)
	}
	v, e := f.m.Perform(context.Background(), "profile.add_local", domain.Object{"name": name, "path": path})
	if e != nil {
		t.Fatal(e)
	}
	return v
}
func mustPerform(t *testing.T, m *Manager, action string, p domain.Object) domain.Object {
	t.Helper()
	v, e := m.Perform(context.Background(), action, p)
	if e != nil {
		t.Fatal(e)
	}
	return v
}
func contents(t *testing.T, path string) []byte {
	t.Helper()
	b, e := os.ReadFile(path)
	if e != nil {
		t.Fatal(e)
	}
	return b
}
func publicSafe(t *testing.T, v any) {
	t.Helper()
	b, _ := json.Marshal(v)
	for _, secret := range []string{"controller-private-token", "node-private-password", "never-show-this", "raw-secret", "secret-query-token", "private/path"} {
		if bytes.Contains(b, []byte(secret)) {
			t.Fatalf("public result leaked %q", secret)
		}
	}
}
func TestBootstrapReadOnlyAndPrivate(t *testing.T) {
	f := setup(t)
	before := contents(t, f.config)
	if e := f.m.Bootstrap(context.Background()); e != nil {
		t.Fatal(e)
	}
	if e := f.m.Bootstrap(context.Background()); e != nil {
		t.Fatal(e)
	}
	if !bytes.Equal(before, contents(t, f.config)) || len(f.core.loads) != 0 {
		t.Fatal("bootstrap changed live configuration")
	}
	list, e := f.m.List()
	if e != nil || len(list) != 1 || !domain.Bool(list[0]["active"]) {
		t.Fatalf("list %v %v", list, e)
	}
	publicSafe(t, list)
	for _, path := range []string{f.m.o.Root, filepath.Join(f.m.o.Root, "profiles")} {
		i, _ := os.Stat(path)
		if i.Mode().Perm() != 0700 {
			t.Fatal("state directory not private")
		}
	}
	id := domain.Str(list[0]["id"])
	path, _ := f.m.archive(id, "config.yaml")
	i, _ := os.Stat(path)
	if i.Mode().Perm() != 0600 {
		t.Fatal("archive not private")
	}
}
func TestCompletePolicyAndPureNodes(t *testing.T) {
	f := setup(t)
	p := f.add(t, "Full", full)
	mustPerform(t, f.m, "profile.switch", domain.Object{"id": p["id"]})
	original, _ := parseDocument([]byte(full))
	actual, _ := parseDocument(contents(t, f.config))
	for _, key := range []string{"proxies", "proxy-groups", "rules", "rule-providers"} {
		if !same(original.object[key], actual.object[key]) {
			t.Fatalf("policy changed %s", key)
		}
	}
	if !bytes.Contains(contents(t, f.config), []byte("# keep original policy")) {
		t.Fatal("lost comment")
	}
	p = f.add(t, "Nodes", nodes)
	mustPerform(t, f.m, "profile.switch", domain.Object{"profile_id": p["id"]})
	actual, _ = parseDocument(contents(t, f.config))
	if !same(actual.object["rules"], []string{"MATCH,PROXY"}) {
		t.Fatalf("missing pure node fallback: %#v", actual.object)
	}
	groups := domain.Rows(actual.object["proxy-groups"])
	if len(groups) != 1 || groups[0]["name"] != "PROXY" {
		t.Fatal("missing selector")
	}
	publicSafe(t, p)
}
func TestMissingRulesAreNotInventedForComplete(t *testing.T) {
	f := setup(t)
	d, _ := parseDocument([]byte(full))
	delete(d.object, "rules")
	b, _ := json.Marshal(d.object)
	p := f.add(t, "NoRules", string(b))
	mustPerform(t, f.m, "profile.switch", domain.Object{"id": p["id"]})
	got, _ := parseDocument(contents(t, f.config))
	if _, ok := got.object["rules"]; ok {
		t.Fatal("rules invented")
	}
}
func TestArchiveWithBadOrMissingCurrent(t *testing.T) {
	for _, missingCurrent := range []bool{false, true} {
		t.Run(fmt.Sprint(missingCurrent), func(t *testing.T) {
			f := setup(t)
			if missingCurrent {
				_ = os.Remove(f.config)
			} else {
				_ = os.WriteFile(f.config, []byte("mixed-port: [\n"), 0640)
			}
			p := f.add(t, "Imported", nodes)
			mustPerform(t, f.m, "profile.edit", domain.Object{"id": p["id"], "text": full})
			if len(f.core.loads) != 0 {
				t.Fatal("archive loaded runtime")
			}
			if _, e := f.m.Perform(context.Background(), "profile.switch", domain.Object{"id": p["id"]}); e == nil {
				t.Fatal("switch accepted missing or bad live YAML")
			}
			if missingCurrent && !missing(f.config) {
				t.Fatal("archive created live file")
			}
		})
	}
}
func TestUnsafeReadAndOutputTargets(t *testing.T) {
	f := setup(t)
	p := f.add(t, "Saved", nodes)
	link := filepath.Join(f.dir, "link.yaml")
	if e := os.Symlink(f.config, link); e != nil {
		t.Fatal(e)
	}
	for _, action := range []string{"profile.add_local", "profile.export", "backup.create"} {
		if _, e := f.m.Perform(context.Background(), action, domain.Object{"id": p["id"], "name": "Link", "path": link}); e == nil {
			t.Fatalf("%s accepted symlink", action)
		}
	}
	for _, path := range []string{f.config, filepath.Join(f.m.o.Root, "profiles.json"), filepath.Join(f.m.o.Root, "settings.json"), filepath.Join(f.m.o.Root, "traffic.sqlite3"), f.m.o.LockFile} {
		for _, action := range []string{"profile.export", "backup.create"} {
			if _, e := f.m.Perform(context.Background(), action, domain.Object{"id": p["id"], "path": path}); e == nil {
				t.Fatalf("%s overwrote managed file", action)
			}
		}
	}
	_ = os.Chmod(f.config, 0666)
	if _, e := f.m.Perform(context.Background(), "profile.add_local", domain.Object{"name": "Unsafe", "path": filepath.Join(f.dir, "Saved.yaml")}); e == nil {
		t.Fatal("unsafe current file accepted")
	}
}
func TestValidationLoadAndReadbackRollback(t *testing.T) {
	for _, kind := range []string{"validation", "load", "readback"} {
		t.Run(kind, func(t *testing.T) {
			f := setup(t)
			if e := f.m.Bootstrap(context.Background()); e != nil {
				t.Fatal(e)
			}
			list, _ := f.m.List()
			active := list[0]["id"]
			p := f.add(t, "Other", nodes)
			before := contents(t, f.config)
			indexBefore := contents(t, filepath.Join(f.m.o.Root, "profiles.json"))
			switch kind {
			case "validation":
				f.m.validator = func(context.Context, string) error { return errors.New("private validator output") }
			case "load":
				f.core.failLoad = true
			case "readback":
				f.core.rejectReadback = true
			}
			_, e := f.m.Perform(context.Background(), "profile.switch", domain.Object{"id": p["id"]})
			if e == nil {
				t.Fatal("failure accepted")
			}
			publicSafe(t, e.Error())
			if !bytes.Equal(before, contents(t, f.config)) || !bytes.Equal(indexBefore, contents(t, filepath.Join(f.m.o.Root, "profiles.json"))) {
				t.Fatal("disk state did not roll back")
			}
			if !missing(filepath.Join(f.m.o.Root, "transaction.json")) {
				t.Fatal("finished rollback left journal")
			}
			summary, _ := f.m.Summary(domain.Str(active))
			if !domain.Bool(summary["active"]) {
				t.Fatal("active identity changed")
			}
			info, _ := os.Stat(f.config)
			if info.Mode().Perm() != 0640 {
				t.Fatal("live permissions changed")
			}
		})
	}
}
func TestInterruptedJournalRecoveryAndOfflineDiskRestore(t *testing.T) {
	f := setup(t)
	_ = f.m.Bootstrap(context.Background())
	p := f.add(t, "Other", nodes)
	before := contents(t, f.config)
	f.core.failLoad = true
	f.m.rollbackHook = func() error { return errors.New("power-off") }
	_, e := f.m.Perform(context.Background(), "profile.switch", domain.Object{"id": p["id"]})
	if e == nil || missing(filepath.Join(f.m.o.Root, "transaction.json")) {
		t.Fatal("interruption did not preserve journal")
	}
	f.m.rollbackHook = nil
	f.core.offline = true
	if _, e = f.m.List(); e == nil {
		t.Fatal("offline recovery falsely succeeded")
	}
	if !bytes.Equal(before, contents(t, f.config)) || missing(filepath.Join(f.m.o.Root, "transaction.json")) {
		t.Fatal("offline recovery did not preserve disk/journal")
	}
	f.core.offline = false
	mustPerform(t, f.m, "profile.rename", domain.Object{"id": p["id"], "name": "Recovered"})
	if !missing(filepath.Join(f.m.o.Root, "transaction.json")) {
		t.Fatal("journal not cleared")
	}
}
func TestTUNBlocksActiveChanges(t *testing.T) {
	for _, source := range []string{"file", "runtime", "pending", "confirmed", "unknown"} {
		t.Run(source, func(t *testing.T) {
			f := setup(t)
			p := f.add(t, "Other", nodes)
			before := contents(t, f.config)
			switch source {
			case "file":
				_ = os.WriteFile(f.config, []byte(strings.ReplaceAll(full, "enable: false", "enable: true")), 0640)
			case "runtime":
				f.core.document["tun"] = domain.Object{"enable": true}
			case "unknown":
				delete(f.core.document, "tun")
			default:
				_ = os.MkdirAll(f.m.o.TunStateDir, 0700)
				_ = os.WriteFile(filepath.Join(f.m.o.TunStateDir, source+".json"), []byte("{}"), 0600)
			}
			_, e := f.m.Perform(context.Background(), "profile.switch", domain.Object{"id": p["id"]})
			if e == nil || !strings.Contains(e.Error(), "TUN") {
				t.Fatalf("TUN gate failed: %v", e)
			}
			if len(f.core.loads) > 0 {
				t.Fatal("TUN gate loaded core")
			}
			if source != "file" && !bytes.Equal(before, contents(t, f.config)) {
				t.Fatal("TUN gate changed disk")
			}
		})
	}
}
func TestSelectionReadbackAndActiveIdentity(t *testing.T) {
	f := setup(t)
	_ = f.m.Bootstrap(context.Background())
	list, _ := f.m.List()
	first := domain.Str(list[0]["id"])
	f.core.selected["Streaming"] = "DIRECT"
	if e := f.m.RecordSelectionFor(context.Background(), "Streaming", "DIRECT", first); e != nil {
		t.Fatal(e)
	}
	if e := f.m.RecordSelection(context.Background(), "Streaming", "Hong Kong"); e == nil {
		t.Fatal("stale selection accepted")
	}
	p := f.add(t, "Other", nodes)
	mustPerform(t, f.m, "profile.switch", domain.Object{"id": p["id"]})
	if e := f.m.RecordSelectionFor(context.Background(), "Streaming", "DIRECT", first); e == nil {
		t.Fatal("selection moved to new profile")
	}
	f.core.selected["Streaming"] = "Hong Kong"
	mustPerform(t, f.m, "profile.switch", domain.Object{"id": first})
	if f.core.selected["Streaming"] != "DIRECT" {
		t.Fatal("selection not restored")
	}
}
func TestActiveDeletionAndEditConfirmation(t *testing.T) {
	f := setup(t)
	_ = f.m.Bootstrap(context.Background())
	list, _ := f.m.List()
	id := list[0]["id"]
	p := f.add(t, "Other", nodes)
	if _, e := f.m.Perform(context.Background(), "profile.delete", domain.Object{"id": id}); e == nil {
		t.Fatal("deleted active without replacement")
	}
	if _, e := f.m.Perform(context.Background(), "profile.edit", domain.Object{"id": id, "text": nodes}); e == nil {
		t.Fatal("unconfirmed active edit accepted")
	}
	mustPerform(t, f.m, "profile.delete", domain.Object{"id": id, "replacement": p["id"]})
	list, _ = f.m.List()
	if len(list) != 1 || !domain.Bool(list[0]["active"]) {
		t.Fatal("replacement not active")
	}
}
func TestHTTPSQuotaWrappersAndFailurePrivacy(t *testing.T) {
	f := setup(t)
	badRedirect := false
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if badRedirect {
			http.Redirect(w, r, "http://unsafe.example/private?token=raw-secret", http.StatusFound)
			return
		}
		w.Header().Set("subscription-userinfo", "upload=10; download=20; total=100; expire=1800000000; token=raw-secret")
		_, _ = io.WriteString(w, nodes)
	}))
	defer srv.Close()
	f.m.httpClient = srv.Client()
	f.m.httpClient.CheckRedirect = func(req *http.Request, via []*http.Request) error { _, e := validateURL(req.URL.String()); return e }
	u := srv.URL + "/private/path?token=secret-query-token"
	wrapper := "clash://install-config?url=" + url.QueryEscape(u)
	p := mustPerform(t, f.m, "profile.add_url", domain.Object{"name": "Remote", "url": wrapper})
	publicSafe(t, p)
	q := domain.Obj(p["subscription_info"])
	if domain.Num(q["used"]) != 30 || domain.Num(q["remaining"]) != 70 {
		t.Fatalf("quota %#v", q)
	}
	path, _ := f.m.archive(domain.Str(p["id"]), "config.yaml")
	before := contents(t, path)
	badRedirect = true
	_, e := f.m.Perform(context.Background(), "profile.update", domain.Object{"id": p["id"]})
	if e == nil {
		t.Fatal("HTTPS downgrade accepted")
	}
	publicSafe(t, e.Error())
	if !bytes.Equal(before, contents(t, path)) {
		t.Fatal("failed update changed archive")
	}
}
func TestInvalidYAMLAndURLLimits(t *testing.T) {
	for _, s := range []string{"a: 1\na: 2\n", "proxies: nope", "a: &x [*x]", "---\na: 1\n---\nb: 2\n"} {
		if _, e := parseDocument([]byte(s)); e == nil {
			t.Fatalf("accepted YAML %q", s)
		}
	}
	for _, s := range []string{"http://example.com", "https://user:password@example.com", "https://example.com/#fragment", "https://example.com/\nsecret", "clash://wrong?url=https%3A%2F%2Fexample.com", "https://example.com:99999"} {
		if _, e := validateURL(s); e == nil {
			t.Fatalf("accepted URL %q", s)
		}
	}
}
func TestSharedLockBlocksMutation(t *testing.T) {
	f := setup(t)
	unlock, e := domain.Lock(f.m.o.LockFile)
	if e != nil {
		t.Fatal(e)
	}
	defer unlock()
	path := filepath.Join(f.dir, "nodes.yaml")
	_ = os.WriteFile(path, []byte(nodes), 0600)
	if _, e = f.m.Perform(context.Background(), "profile.add_local", domain.Object{"name": "Other", "path": path}); e == nil {
		t.Fatal("shared lock ignored")
	}
}
func TestBackupSelectiveRestoreAndLiveSQLite(t *testing.T) {
	f := setup(t)
	_ = f.m.Bootstrap(context.Background())
	first, _ := f.m.List()
	settings := settingsDefaults()
	settings["language"] = "en"
	settings["control_token"] = "backup-private-token"
	b, _ := marshal(settings)
	if e := f.m.privateWrite(filepath.Join(f.m.o.Root, "settings.json"), b); e != nil {
		t.Fatal(e)
	}
	dbPath := filepath.Join(f.m.o.Root, "traffic.sqlite3")
	db, e := sql.Open("sqlite", sqliteURI(dbPath, "rwc"))
	if e != nil {
		t.Fatal(e)
	}
	defer db.Close()
	if _, e = db.Exec("PRAGMA journal_mode=WAL; CREATE TABLE counters(bytes INTEGER); INSERT INTO counters VALUES(12)"); e != nil {
		t.Fatal(e)
	}
	_ = os.Chmod(dbPath, 0600)
	backup := mustPerform(t, f.m, "backup.create", domain.Object{"include_stats": true})
	path := domain.Str(backup["path"])
	p := f.add(t, "Other", nodes)
	mustPerform(t, f.m, "profile.switch", domain.Object{"id": p["id"]})
	before := contents(t, f.config)
	settings["language"] = "zh"
	b, _ = marshal(settings)
	_ = f.m.privateWrite(filepath.Join(f.m.o.Root, "settings.json"), b)
	_, _ = db.Exec("UPDATE counters SET bytes=99")
	info, _ := os.Stat(dbPath)
	mustPerform(t, f.m, "backup.restore", domain.Object{"path": path, "include_profiles": false, "include_settings": true, "include_stats": true})
	var value int
	if e = db.QueryRow("SELECT bytes FROM counters").Scan(&value); e != nil || value != 12 {
		t.Fatalf("live connection restore: %d %v", value, e)
	}
	after, _ := os.Stat(dbPath)
	if !os.SameFile(info, after) {
		t.Fatal("replaced live SQLite inode")
	}
	if !bytes.Equal(before, contents(t, f.config)) {
		t.Fatal("settings/stats restore changed live config")
	}
	var got domain.Object
	_ = json.Unmarshal(contents(t, filepath.Join(f.m.o.Root, "settings.json")), &got)
	if got["language"] != "en" || got["control_token"] != "backup-private-token" {
		t.Fatal("settings not restored")
	}
	f.core.document["mode"] = "direct"
	mustPerform(t, f.m, "backup.restore", domain.Object{"path": path, "include_stats": false})
	summary, e := f.m.Summary(domain.Str(first[0]["id"]))
	if e != nil || !domain.Bool(summary["active"]) {
		t.Fatal("backup active not restored")
	}
}
func TestBackupTraversalAndCorruptionRejected(t *testing.T) {
	f := setup(t)
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	_ = tw.WriteHeader(&tar.Header{Name: "../outside.yaml", Size: 5, Mode: 0600})
	_, _ = tw.Write([]byte("owned"))
	_ = tw.Close()
	_ = gz.Close()
	path := filepath.Join(f.dir, "attack.tar.gz")
	_ = os.WriteFile(path, buf.Bytes(), 0600)
	if _, e := f.m.Perform(context.Background(), "backup.restore", domain.Object{"path": path}); e == nil {
		t.Fatal("traversal accepted")
	}
	if !missing(filepath.Join(f.dir, "outside.yaml")) {
		t.Fatal("extracted arbitrary file")
	}
	_ = os.WriteFile(path, []byte("not-archive raw-secret"), 0600)
	_, e := f.m.Perform(context.Background(), "backup.restore", domain.Object{"path": path})
	if e == nil {
		t.Fatal("corrupt archive accepted")
	}
	publicSafe(t, e.Error())
}

func TestFixedProviderWrapperUpdateAndRollback(t *testing.T) {
	f := setup(t)
	d, _ := parseDocument([]byte(full))
	delete(d.object, "proxies")
	d.object["proxy-providers"] = domain.Object{"subscription": domain.Object{"type": "file", "path": f.m.o.ProviderFile}}
	wrapper, _ := json.Marshal(d.object)
	if e := os.WriteFile(f.config, wrapper, 0640); e != nil {
		t.Fatal(e)
	}
	f.core.document = d.object
	_ = os.WriteFile(f.m.o.ProviderFile, []byte(nodes), 0600)
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, strings.ReplaceAll(nodes, "Tokyo", "Paris"))
	}))
	defer srv.Close()
	f.m.httpClient = srv.Client()
	_ = os.WriteFile(f.m.o.SubscriptionFile, []byte(srv.URL+"/private?token=secret-query-token"), 0600)
	if e := f.m.Bootstrap(context.Background()); e != nil {
		t.Fatal(e)
	}
	list, _ := f.m.List()
	id := domain.Str(list[0]["id"])
	mustPerform(t, f.m, "profile.update", domain.Object{"id": id})
	got, _ := parseDocument(contents(t, f.config))
	if !same(got.object["rules"], d.object["rules"]) || domain.Obj(domain.Obj(got.object["proxy-providers"])["subscription"])["path"] != f.m.o.ProviderFile {
		t.Fatal("provider update replaced wrapper policy/path")
	}
	if !bytes.Contains(contents(t, f.m.o.ProviderFile), []byte("Paris")) {
		t.Fatal("provider not updated")
	}
	before := contents(t, f.m.o.ProviderFile)
	f.core.failLoad = true
	if _, e := f.m.Perform(context.Background(), "profile.update", domain.Object{"id": id}); e == nil {
		t.Fatal("provider load failure accepted")
	}
	if !bytes.Equal(before, contents(t, f.m.o.ProviderFile)) {
		t.Fatal("provider failed rollback")
	}
	summary, e := f.m.Summary(id)
	if e != nil {
		t.Fatal(e)
	}
	publicSafe(t, summary)
}
func TestLegacyIndexJournalAndTarPaddingCompatibility(t *testing.T) {
	f := setup(t)
	_ = f.m.Bootstrap(context.Background())
	indexBefore := contents(t, filepath.Join(f.m.o.Root, "profiles.json"))
	configBefore := contents(t, f.config)
	runtime, e := f.m.runtime(context.Background())
	if e != nil {
		t.Fatal(e)
	}
	legacySnapshot := func(b []byte, mode int) domain.Object {
		return domain.Object{"data": base64.StdEncoding.EncodeToString(b), "mode": mode, "uid": os.Geteuid(), "gid": os.Getegid()}
	}
	j := domain.Object{"version": 1, "apply": true, "files": domain.Object{"profiles.json": legacySnapshot(indexBefore, 0600)}, "config": legacySnapshot(configBefore, 0640), "runtime": runtime, "provider_touched": false, "provider": nil}
	b, _ := marshal(j)
	_ = f.m.privateWrite(filepath.Join(f.m.o.Root, "transaction.json"), b)
	changed, e := f.m.render([]byte(nodes), nil)
	if e != nil {
		t.Fatal(e)
	}
	_ = os.WriteFile(f.config, changed, 0640)
	parsed, _ := parseDocument(changed)
	f.core.document = parsed.object
	if _, e = f.m.List(); e != nil {
		t.Fatal(e)
	}
	if !bytes.Equal(configBefore, contents(t, f.config)) || !bytes.Equal(indexBefore, contents(t, filepath.Join(f.m.o.Root, "profiles.json"))) {
		t.Fatal("legacy journal not restored")
	}
	backup := mustPerform(t, f.m, "backup.create", domain.Object{})
	gz, e := gzip.NewReader(bytes.NewReader(contents(t, domain.Str(backup["path"]))))
	if e != nil {
		t.Fatal(e)
	}
	raw, e := io.ReadAll(gz)
	_ = gz.Close()
	if e != nil {
		t.Fatal(e)
	}
	raw = append(raw, make([]byte, (10240-len(raw)%10240)%10240)...)
	var out bytes.Buffer
	writer := gzip.NewWriter(&out)
	_, _ = writer.Write(raw)
	_ = writer.Close()
	padded := filepath.Join(f.dir, "legacy-padding.tar.gz")
	_ = os.WriteFile(padded, out.Bytes(), 0600)
	if _, e = f.m.readBackup(context.Background(), padded); e != nil {
		t.Fatalf("legacy tarfile padding rejected: %v", e)
	}
	concatenated := append(append([]byte{}, out.Bytes()...), out.Bytes()...)
	_ = os.WriteFile(padded, concatenated, 0600)
	if _, e = f.m.readBackup(context.Background(), padded); e == nil {
		t.Fatal("concatenated gzip payload accepted")
	}
}
func TestMalformedIndexAndUnknownTUNAreRejected(t *testing.T) {
	f := setup(t)
	if _, e := f.m.validateIndex(domain.Object{"version": 1, "active": nil, "profiles": []any{"not an object"}}); e == nil {
		t.Fatal("malformed index entry accepted")
	}
	p := f.add(t, "Other", nodes)
	f.core.document["tun"] = domain.Object{"enable": "false"}
	if _, e := f.m.Perform(context.Background(), "profile.switch", domain.Object{"id": p["id"]}); e == nil || !strings.Contains(e.Error(), "TUN") {
		t.Fatal("unknown TUN accepted")
	}
	if q := cleanQuota(domain.Object{"total": "secret text"}); q != nil {
		t.Fatal("quota accepted nonnumeric value")
	}
}
