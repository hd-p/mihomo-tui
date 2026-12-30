package statistics

import (
	"context"
	"database/sql"
	"encoding/csv"
	"encoding/json"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"mihomo-tui/internal/domain"
)

var sampleTime = time.Date(2026, 12, 27, 0, 0, 0, 0, time.FixedZone("CST", 8*3600))

func openTestStore(t *testing.T) *Store {
	t.Helper()
	s, err := New(filepath.Join(t.TempDir(), "private", "traffic.sqlite3"), "Asia/Shanghai")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func core(up, down int64, rows ...domain.Object) domain.Object {
	return domain.Object{"uploadTotal": up, "downloadTotal": down, "connections": rows}
}

func connection(id string, up, down int64, outbound, process, host string) domain.Object {
	chains := []any{}
	if outbound != "" {
		chains = append(chains, outbound, "PROXY")
	}
	return domain.Object{"id": id, "upload": up, "download": down, "chains": chains, "metadata": domain.Object{"process": process, "host": host}}
}

func sample(t *testing.T, s *Store, offset int, id string, snapshot domain.Object) {
	t.Helper()
	if err := s.Sample(context.Background(), sampleTime.Add(time.Duration(offset)*time.Second), id, snapshot); err != nil {
		t.Fatal(err)
	}
}

func query(t *testing.T, s *Store, period, rank string) domain.Object {
	t.Helper()
	out, err := s.Query(period, "2026-12-27", rank)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func assertNumber(t *testing.T, got any, want float64) {
	t.Helper()
	if got == nil || domain.Num(got) != want {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestBaselineAndUnobservedTraffic(t *testing.T) {
	s := openTestStore(t)
	sample(t, s, 0, "pid:1", core(100, 200, connection("one", 20, 30, "香港01", "curl", "example.org")))
	first := query(t, s, "day", "app")
	if first["total"] != nil || len(domain.Rows(first["timeline"])) != 0 || domain.Str(first["empty_reason"]) == "" {
		t.Fatalf("fabricated history: %v", first)
	}
	sample(t, s, 1, "pid:1", core(140, 300, connection("one", 30, 80, "香港01", "curl", "example.org")))
	out := query(t, s, "day", "app")
	assertNumber(t, out["upload"], 40)
	assertNumber(t, out["download"], 100)
	assertNumber(t, out["total"], 140)
	paths := domain.Obj(out["paths"])
	assertNumber(t, paths["proxy"], 60)
	assertNumber(t, paths["direct"], 0)
	assertNumber(t, paths["unclassified"], 80)
	if math.Abs(domain.Num(out["coverage"])-100*60.0/140) > 1e-9 {
		t.Fatalf("coverage=%v", out["coverage"])
	}
	ranks := domain.Rows(out["rankings"])
	if len(ranks) != 1 || ranks[0]["name"] != "curl" {
		t.Fatalf("rankings=%v", ranks)
	}
	assertNumber(t, ranks[0]["total"], 60)
}

func TestUnknownDirectAndRejectedAttribution(t *testing.T) {
	for _, tc := range []struct {
		outbound, process, app, node, path string
		coverage                           float64
	}{
		{"DIRECT", "/usr/bin/wget", "wget", "直连", "direct", 100},
		{"", "", "未知应用", "未分类", "unclassified", 100},
		{"REJECT", "", "", "", "unclassified", 0},
	} {
		t.Run(tc.outbound+tc.path, func(t *testing.T) {
			s := openTestStore(t)
			sample(t, s, 0, "one", core(0, 0))
			sample(t, s, 1, "one", core(1, 9, connection("one", 1, 9, tc.outbound, tc.process, "")))
			out := query(t, s, "day", "app")
			assertNumber(t, domain.Obj(out["paths"])[tc.path], 10)
			assertNumber(t, out["coverage"], tc.coverage)
			ranks := domain.Rows(out["rankings"])
			if tc.app == "" {
				if len(ranks) != 0 {
					t.Fatalf("rejected traffic ranked: %v", ranks)
				}
				return
			}
			if len(ranks) != 1 || ranks[0]["name"] != tc.app {
				t.Fatalf("app=%v", ranks)
			}
			if domain.Rows(query(t, s, "day", "node")["rankings"])[0]["name"] != tc.node {
				t.Fatal("wrong node")
			}
			if domain.Rows(query(t, s, "day", "domain")["rankings"])[0]["name"] != "IP／未知域名" {
				t.Fatal("domain not explicit")
			}
		})
	}
}

func TestRestartCounterResetAndDuplicate(t *testing.T) {
	s := openTestStore(t)
	for _, v := range []struct {
		offset   int
		id       string
		up, down int64
	}{{0, "one", 100, 100}, {1, "one", 110, 120}, {2, "two", 80, 80}, {3, "two", 85, 86}, {4, "two", 0, 0}, {5, "two", 3, 4}, {5, "two", 3, 4}} {
		sample(t, s, v.offset, v.id, core(v.up, v.down))
	}
	assertNumber(t, query(t, s, "day", "app")["total"], 48)
}

func TestPersistentBaseline(t *testing.T) {
	s := openTestStore(t)
	sample(t, s, 0, "one", core(10, 10, connection("one", 2, 2, "proxy", "curl", "")))
	path := s.path
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	other, err := New(path, "Asia/Shanghai")
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	sample(t, other, 1, "one", core(20, 20, connection("one", 4, 4, "proxy", "curl", "")))
	out := query(t, other, "day", "app")
	assertNumber(t, out["total"], 20)
	assertNumber(t, domain.Obj(out["paths"])["proxy"], 4)
	meta, err := other.Metadata()
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := meta["baseline"]; ok {
		t.Fatal("baseline exposed")
	}
}

func TestGapResumeDoesNotBackfill(t *testing.T) {
	s := openTestStore(t)
	sample(t, s, 0, "one", core(0, 0))
	sample(t, s, 1, "one", core(10, 10))
	if err := s.Gap(sampleTime.Add(time.Second), sampleTime.Add(100*time.Second), "控制接口失联"); err != nil {
		t.Fatal(err)
	}
	sample(t, s, 100, "one", core(1000, 1000))
	sample(t, s, 101, "one", core(1005, 1005))
	out := query(t, s, "day", "app")
	assertNumber(t, out["total"], 30)
	gaps := domain.Rows(out["gaps"])
	if len(gaps) != 1 || gaps[0]["reason"] != "控制接口失联" {
		t.Fatalf("gaps=%v", gaps)
	}
}

func TestRacyAttributionBoundedByDirection(t *testing.T) {
	s := openTestStore(t)
	sample(t, s, 0, "one", core(0, 0))
	sample(t, s, 1, "one", core(10, 20, connection("a", 100, 200, "A", "first", ""), connection("b", math.MaxInt64, math.MaxInt64, "B", "second", "")))
	out := query(t, s, "day", "app")
	assertNumber(t, out["total"], 30)
	assertNumber(t, domain.Obj(out["paths"])["proxy"], 30)
	assertNumber(t, out["coverage"], 100)
	if domain.Str(out["attribution_warning"]) == "" {
		t.Fatal("missing warning")
	}
	var u, d float64
	for _, row := range domain.Rows(out["rankings"]) {
		u += domain.Num(row["upload"])
		d += domain.Num(row["download"])
	}
	if u != 10 || d != 20 {
		t.Fatalf("directional total %v/%v", u, d)
	}
}

func TestTimezonePeriodBoundariesAndSparseTimeline(t *testing.T) {
	s := openTestStore(t)
	sample(t, s, -2, "one", core(0, 0))
	sample(t, s, -1, "one", core(10, 10))
	sample(t, s, 1, "one", core(20, 20))
	assertNumber(t, query(t, s, "day", "app")["total"], 20)
	assertNumber(t, query(t, s, "week", "app")["total"], 40)
	assertNumber(t, query(t, s, "month", "app")["total"], 40)
	out := query(t, s, "day", "app")
	timeline := domain.Rows(out["timeline"])
	if len(timeline) != 1 || timeline[0]["label"] != "00:00" {
		t.Fatalf("timeline=%v", timeline)
	}
	missing, err := s.Query("day", "2026-12-28", "app")
	if err != nil {
		t.Fatal(err)
	}
	if missing["total"] != nil || len(domain.Rows(missing["timeline"])) != 0 {
		t.Fatalf("fake zero=%v", missing)
	}
}

func TestZeroSampleIsMeasuredZero(t *testing.T) {
	s := openTestStore(t)
	sample(t, s, 0, "one", core(100, 100))
	sample(t, s, 1, "one", core(100, 100))
	out := query(t, s, "day", "app")
	assertNumber(t, out["total"], 0)
	assertNumber(t, out["coverage"], 100)
	if len(domain.Rows(out["timeline"])) != 1 {
		t.Fatal("actual zero was discarded")
	}
}

func TestCSVFormulaInjectionAndRedaction(t *testing.T) {
	s := openTestStore(t)
	sample(t, s, 0, "one", core(0, 0))
	sample(t, s, 1, "one", core(2, 3, connection("one", 2, 3, "https://private/?token=SECRET", "=BAD()", "")))
	if err := s.Gap(sampleTime.Add(time.Second), sampleTime.Add(2*time.Second), "@formula token=SECRET"); err != nil {
		t.Fatal(err)
	}
	data, err := s.Export("day", "2026-12-27", "app")
	if err != nil {
		t.Fatal(err)
	}
	reader := csv.NewReader(strings.NewReader(string(data)))
	reader.FieldsPerRecord = -1
	rows, err := reader.ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, row := range rows {
		if len(row) > 4 && row[4] == "'=BAD()" {
			found = true
		}
	}
	if !found || strings.Contains(string(data), "SECRET") || !strings.Contains(string(data), "'@formula") {
		t.Fatalf("unsafe CSV: %s", data)
	}
	info, err := os.Stat(s.path)
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("permission=%v %v", info, err)
	}
	if name := domain.Rows(query(t, s, "day", "node")["rankings"])[0]["name"]; name != "[链接名称已隐藏]" {
		t.Fatalf("URL exposed: %v", name)
	}
}

func TestClearAndPrunePreserveTruth(t *testing.T) {
	s := openTestStore(t)
	sample(t, s, 0, "one", core(0, 0))
	sample(t, s, 1, "one", core(2, 3))
	if err := s.Prune(1, 365, sampleTime.Add(48*time.Hour)); err != nil {
		t.Fatal(err)
	}
	out := query(t, s, "day", "app")
	assertNumber(t, out["total"], 5)
	if len(domain.Rows(out["timeline"])) != 0 || domain.Str(out["timeline_reason"]) == "" {
		t.Fatalf("minute expiry=%v", out)
	}
	if err := s.Prune(1, 1, sampleTime.Add(48*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if query(t, s, "day", "app")["total"] != nil {
		t.Fatal("daily expiry failed")
	}
	if err := s.Clear(); err != nil {
		t.Fatal(err)
	}
	sample(t, s, 3, "one", core(200, 300))
	if query(t, s, "day", "app")["total"] != nil {
		t.Fatal("clear kept old baseline")
	}
}

func TestMalformedAndCancelledSamplesLeaveBaseline(t *testing.T) {
	s := openTestStore(t)
	sample(t, s, 0, "one", core(10, 10))
	for _, bad := range []any{true, -1, 1.5, math.NaN(), json.Number("9223372036854775808"), float64(9007199254740992)} {
		if err := s.Sample(context.Background(), sampleTime.Add(time.Second), "one", domain.Object{"uploadTotal": bad, "downloadTotal": int64(20)}); err == nil {
			t.Fatalf("accepted invalid counter %v", bad)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := s.Sample(ctx, sampleTime.Add(time.Second), "one", core(20, 20)); err == nil {
		t.Fatal("accepted cancelled sample")
	}
	if err := s.Sample(context.Background(), sampleTime.Add(-time.Second), "one", core(20, 20)); err == nil {
		t.Fatal("accepted clock reversal")
	}
	sample(t, s, 2, "one", core(20, 20))
	assertNumber(t, query(t, s, "day", "app")["total"], 20)
}

func TestSQLFailureRollsBackTotalsAndBaseline(t *testing.T) {
	s := openTestStore(t)
	sample(t, s, 0, "one", core(0, 0))
	if _, err := s.db.Exec("CREATE TRIGGER fail_rank BEFORE INSERT ON daily_rank BEGIN SELECT RAISE(ABORT,'no space'); END"); err != nil {
		t.Fatal(err)
	}
	if err := s.Sample(context.Background(), sampleTime.Add(time.Second), "one", core(10, 20, connection("a", 10, 20, "proxy", "app", ""))); err == nil {
		t.Fatal("expected write failure")
	}
	if query(t, s, "day", "app")["total"] != nil {
		t.Fatal("partial totals committed")
	}
	if _, err := s.db.Exec("DROP TRIGGER fail_rank"); err != nil {
		t.Fatal(err)
	}
	sample(t, s, 2, "one", core(10, 20, connection("a", 10, 20, "proxy", "app", "")))
	assertNumber(t, query(t, s, "day", "app")["total"], 30)
}

func TestOldPythonSchemaAndJSONBaseline(t *testing.T) {
	root := filepath.Join(t.TempDir(), "private")
	if err := os.Mkdir(root, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "traffic.sqlite3")
	f, err := os.OpenFile(path, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	f.Close()
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	_, err = db.Exec(`CREATE TABLE meta(key TEXT PRIMARY KEY,value TEXT NOT NULL);
CREATE TABLE minute_totals(bucket INTEGER PRIMARY KEY,upload INTEGER NOT NULL,download INTEGER NOT NULL);
CREATE TABLE daily_totals(day TEXT PRIMARY KEY,upload INTEGER NOT NULL,download INTEGER NOT NULL);
CREATE TABLE minute_rank(bucket INTEGER,dimension TEXT,name TEXT,path TEXT,upload INTEGER NOT NULL,download INTEGER NOT NULL,PRIMARY KEY(bucket,dimension,name,path));
CREATE TABLE daily_rank(day TEXT,dimension TEXT,name TEXT,path TEXT,upload INTEGER NOT NULL,download INTEGER NOT NULL,PRIMARY KEY(day,dimension,name,path));
CREATE TABLE gaps(start REAL,end REAL,reason TEXT,PRIMARY KEY(start,end,reason));
INSERT INTO daily_totals VALUES('2026-12-27',4,5);
INSERT INTO meta VALUES('aggregation_timezone','"Asia/Shanghai"');`)
	if err != nil {
		t.Fatal(err)
	}
	baseline := domain.Object{"upload": json.Number("9007199254740993"), "download": int64(100), "timestamp": float64(sampleTime.Unix()), "core_id": "one", "connections": domain.Object{}}
	bytes, err := json.Marshal(baseline)
	if err != nil {
		t.Fatal(err)
	}
	for key, value := range map[string]string{"baseline": string(bytes), "started_at": strings.Split(timeToJSON(sampleTime), " ")[0], "last_sample": timeToJSON(sampleTime)} {
		if _, err = db.Exec("INSERT INTO meta VALUES(?,?)", key, value); err != nil {
			t.Fatal(err)
		}
	}
	db.Close()
	s, err := New(path, "UTC")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	snapshot := domain.Object{"uploadTotal": json.Number("9007199254741003"), "downloadTotal": int64(110), "connections": nil}
	sample(t, s, 8*3600+1, "one", snapshot)
	out := query(t, s, "day", "app")
	assertNumber(t, out["total"], 29)
	if out["history_timezone"] != "Asia/Shanghai" || domain.Str(out["timezone_note"]) == "" {
		t.Fatalf("history reinterpreted: %v", out)
	}
	meta, err := s.Metadata()
	if err != nil {
		t.Fatal(err)
	}
	if meta["aggregation_timezone"] != "Asia/Shanghai" {
		t.Fatal("old metadata overwritten")
	}
}

func timeToJSON(at time.Time) string { b, _ := json.Marshal(float64(at.Unix())); return string(b) }

func TestPermissionsAndInvalidQueries(t *testing.T) {
	s := openTestStore(t)
	link := filepath.Join(filepath.Dir(s.path), "link.sqlite3")
	if err := os.Symlink(s.path, link); err != nil {
		t.Fatal(err)
	}
	if _, err := New(link, "UTC"); err == nil {
		t.Fatal("symlink accepted")
	}
	if err := os.Chmod(s.path, 0644); err != nil {
		t.Fatal(err)
	}
	if _, err := New(s.path, "UTC"); err == nil {
		t.Fatal("public database accepted")
	}
	os.Chmod(s.path, 0600)
	for _, args := range [][3]string{{"year", "2026-12-27", "app"}, {"day", "2026-02-30", "app"}, {"day", "2026-12-27", "password"}} {
		if _, err := s.Query(args[0], args[1], args[2]); err == nil {
			t.Fatalf("accepted invalid query %v", args)
		}
	}
	if _, err := New(filepath.Join(t.TempDir(), "invalid.sqlite3"), "Never/AZone"); err == nil {
		t.Fatal("invalid timezone accepted")
	}
	for _, seconds := range []float64{0, 61, math.NaN(), math.Inf(1)} {
		if err := s.SetSampleInterval(seconds); err == nil {
			t.Fatal("invalid interval accepted")
		}
	}
	if err := s.Prune(0, 365, sampleTime); err == nil {
		t.Fatal("invalid retention accepted")
	}
	if err := s.Gap(sampleTime, sampleTime.Add(-time.Second), "bad"); err == nil {
		t.Fatal("backwards gap accepted")
	}
}

func TestMetadataStatusAndConcurrentQuery(t *testing.T) {
	s := openTestStore(t)
	if err := s.SetSampleInterval(2); err != nil {
		t.Fatal(err)
	}
	if err := s.SetStatus("authentication_failed", "Authorization: Bearer SECRET", sampleTime); err != nil {
		t.Fatal(err)
	}
	meta, err := s.Metadata()
	if err != nil {
		t.Fatal(err)
	}
	if domain.Str(meta["message"]) == "" || strings.Contains(domain.Str(meta["message"]), "SECRET") {
		t.Fatalf("unsafe status=%v", meta)
	}
	sample(t, s, 0, "one", core(0, 0))
	var wg sync.WaitGroup
	var errs []error
	var mu sync.Mutex
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := s.Query("day", "2026-12-27", "app")
			if err != nil {
				mu.Lock()
				errs = append(errs, err)
				mu.Unlock()
			}
		}()
	}
	sample(t, s, 1, "one", core(3, 4))
	wg.Wait()
	if len(errs) > 0 {
		t.Fatal(errs)
	}
	if query(t, s, "day", "app")["status"] != "stale" {
		t.Fatal("historical sample appeared live")
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Metadata(); err == nil {
		t.Fatal("closed metadata succeeded")
	}
}

func TestCorruptBaselineFailsWithoutLosingHistory(t *testing.T) {
	s := openTestStore(t)
	sample(t, s, 0, "one", core(0, 0))
	sample(t, s, 1, "one", core(3, 4))
	if _, err := s.db.Exec("UPDATE meta SET value='{}' WHERE key='baseline'"); err != nil {
		t.Fatal(err)
	}
	if err := s.Sample(context.Background(), sampleTime.Add(2*time.Second), "one", core(100, 100)); err == nil {
		t.Fatal("corrupt baseline used")
	}
	assertNumber(t, query(t, s, "day", "app")["total"], 7)
}

func TestStoreDoesNotChangeSchema(t *testing.T) {
	s := openTestStore(t)
	rows, err := s.db.Query("SELECT name FROM sqlite_master WHERE type='table' ORDER BY name")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var got []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		got = append(got, name)
	}
	want := []string{"daily_rank", "daily_totals", "gaps", "meta", "minute_rank", "minute_totals"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("schema=%v", got)
	}
}

func TestMalformedMetadataIsRejected(t *testing.T) {
	s := openTestStore(t)
	if _, err := s.db.Exec("INSERT INTO meta VALUES('message',?)", `"known" trailing`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Metadata(); err == nil {
		t.Fatal("accepted trailing metadata garbage")
	}
	if _, err := s.Query("day", "2026-12-27", "app"); err == nil {
		t.Fatal("query accepted trailing metadata garbage")
	}
}

func TestCounterOverflowDoesNotPromoteSQLiteInteger(t *testing.T) {
	s := openTestStore(t)
	sample(t, s, 0, "one", core(0, 0))
	if _, err := s.db.Exec("INSERT INTO minute_totals VALUES(?,?,?)", sampleTime.Unix()/60*60, int64(math.MaxInt64), 0); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.Exec("INSERT INTO daily_totals VALUES('2026-12-27',?,0)", int64(math.MaxInt64)); err != nil {
		t.Fatal(err)
	}
	if err := s.Sample(context.Background(), sampleTime.Add(time.Second), "one", core(10, 20)); err == nil {
		t.Fatal("overflowing sample accepted")
	}
	var kind string
	if err := s.db.QueryRow("SELECT typeof(upload) FROM minute_totals").Scan(&kind); err != nil {
		t.Fatal(err)
	}
	if kind != "integer" {
		t.Fatalf("counter promoted to %s", kind)
	}
	meta, err := s.Metadata()
	if err != nil {
		t.Fatal(err)
	}
	assertNumber(t, meta["last_sample"], float64(sampleTime.Unix()))
}

func TestClearFailureIsAtomic(t *testing.T) {
	s := openTestStore(t)
	sample(t, s, 0, "one", core(0, 0))
	sample(t, s, 1, "one", core(3, 4))
	if _, err := s.db.Exec("CREATE TRIGGER fail_clear BEFORE DELETE ON daily_totals BEGIN SELECT RAISE(ABORT,'locked'); END"); err != nil {
		t.Fatal(err)
	}
	if err := s.Clear(); err == nil {
		t.Fatal("clear write failure ignored")
	}
	out := query(t, s, "day", "app")
	assertNumber(t, out["total"], 7)
	if out["started_at"] == nil || len(domain.Rows(out["timeline"])) != 1 {
		t.Fatal("clear partially deleted history")
	}
}

func TestSQLiteSidecarsRemainPrivate(t *testing.T) {
	s := openTestStore(t)
	for _, suffix := range []string{"-wal", "-shm"} {
		info, err := os.Lstat(s.path + suffix)
		if err != nil {
			t.Fatal(err)
		}
		if !info.Mode().IsRegular() || info.Mode().Perm() != 0600 {
			t.Fatalf("unsafe sidecar %s: %v", suffix, info.Mode())
		}
	}
	path := filepath.Join(filepath.Dir(s.path), "hostile.sqlite3")
	if err := os.Symlink(s.path, path+"-wal"); err != nil {
		t.Fatal(err)
	}
	if _, err := New(path, "UTC"); err == nil {
		t.Fatal("sidecar symlink accepted")
	}
}

func TestQueriesObserveOneTransactionAcrossStoreInstances(t *testing.T) {
	s := openTestStore(t)
	sample(t, s, 0, "one", core(0, 0))
	reader, err := New(s.path, "Asia/Shanghai")
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	done := make(chan error, 1)
	go func() {
		for i := 1; i <= 30; i++ {
			if err := s.Sample(context.Background(), sampleTime.Add(time.Duration(i)*time.Second), "one", core(int64(i), int64(2*i), connection("one", int64(i), int64(2*i), "proxy", "curl", "example.org"))); err != nil {
				done <- err
				return
			}
		}
		done <- nil
	}()
	for i := 0; i < 30; i++ {
		out, err := reader.Query("day", "2026-12-27", "app")
		if err != nil {
			t.Fatal(err)
		}
		if out["total"] == nil {
			continue
		}
		ranks := domain.Rows(out["rankings"])
		if len(ranks) != 1 || domain.Num(ranks[0]["total"]) != domain.Num(out["total"]) || domain.Num(domain.Obj(out["paths"])["proxy"]) != domain.Num(out["total"]) {
			t.Fatalf("mixed transaction snapshot: %v", out)
		}
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}
