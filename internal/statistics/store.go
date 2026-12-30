// Package statistics stores observed Mihomo traffic in the existing Python SQLite format.
package statistics

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"math/big"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
	_ "time/tzdata"

	"mihomo-tui/internal/domain"
	_ "modernc.org/sqlite"
)

const DefaultPath = "/var/lib/mihomo-tui/traffic.sqlite3"

const schema = `CREATE TABLE IF NOT EXISTS meta(key TEXT PRIMARY KEY,value TEXT NOT NULL);
CREATE TABLE IF NOT EXISTS minute_totals(bucket INTEGER PRIMARY KEY,upload INTEGER NOT NULL,download INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS daily_totals(day TEXT PRIMARY KEY,upload INTEGER NOT NULL,download INTEGER NOT NULL);
CREATE TABLE IF NOT EXISTS minute_rank(bucket INTEGER,dimension TEXT,name TEXT,path TEXT,upload INTEGER NOT NULL,download INTEGER NOT NULL,PRIMARY KEY(bucket,dimension,name,path));
CREATE TABLE IF NOT EXISTS daily_rank(day TEXT,dimension TEXT,name TEXT,path TEXT,upload INTEGER NOT NULL,download INTEGER NOT NULL,PRIMARY KEY(day,dimension,name,path));
CREATE TABLE IF NOT EXISTS gaps(start REAL,end REAL,reason TEXT,PRIMARY KEY(start,end,reason));
CREATE INDEX IF NOT EXISTS gaps_end ON gaps(end);`

type Store struct {
	mu       sync.Mutex
	db       *sql.DB
	path     string
	zone     *time.Location
	timezone string
	closed   bool
}

type connectionSample struct {
	Upload   int64  `json:"upload"`
	Download int64  `json:"download"`
	Start    string `json:"start"`
	App      string `json:"app"`
	Domain   string `json:"domain"`
	Node     string `json:"node"`
	Path     string `json:"path"`
	Blocked  bool   `json:"blocked"`
}

type baseline struct {
	Upload      int64                       `json:"upload"`
	Download    int64                       `json:"download"`
	Timestamp   float64                     `json:"timestamp"`
	CoreID      any                         `json:"core_id"`
	Connections map[string]connectionSample `json:"connections"`
}

type orderedConnection struct {
	id     string
	sample connectionSample
}
type observation struct {
	sample           connectionSample
	upload, download int64
}

// New opens a private database without replacing its tables or historical rows.
func New(path, timezone string) (*Store, error) {
	if path == "" {
		path = DefaultPath
	}
	zone, name, err := localTimezone(timezone)
	if err != nil {
		return nil, err
	}
	path, err = filepath.Abs(path)
	if err != nil {
		return nil, errors.New("统计数据库路径无效。")
	}
	if err = domain.PrivateDir(filepath.Dir(path)); err != nil {
		return nil, errors.New("统计数据库目录必须是当前用户的私有目录。")
	}
	fd, err := syscall.Open(path, syscall.O_RDWR|syscall.O_CREAT|syscall.O_EXCL|syscall.O_NOFOLLOW, 0600)
	var info os.FileInfo
	if errors.Is(err, syscall.EEXIST) {
		// Never open/close an extra descriptor for an existing SQLite inode:
		// POSIX close would release all this process's locks on that inode,
		// including locks held by another Store's SQLite connection.
		info, err = os.Lstat(path)
	} else if err == nil {
		file := os.NewFile(uintptr(fd), path)
		info, err = file.Stat()
		closeErr := file.Close()
		if err == nil {
			err = closeErr
		}
	}
	if err != nil {
		return nil, errors.New("无法打开本地统计数据库；请检查权限和磁盘空间。")
	}
	if !privateFile(info) {
		return nil, errors.New("统计数据库必须是私有普通文件。")
	}
	for _, suffix := range []string{"-wal", "-shm", "-journal"} {
		if side, err := os.Lstat(path + suffix); err == nil && !privateFile(side) {
			return nil, errors.New("统计数据库辅助文件必须是私有普通文件。")
		} else if err != nil && !errors.Is(err, os.ErrNotExist) {
			return nil, errors.New("无法检查统计数据库辅助文件。")
		}
	}
	u := url.URL{Scheme: "file", Path: path}
	q := url.Values{}
	q.Add("_pragma", "busy_timeout(5000)")
	q.Add("_pragma", "journal_mode(WAL)")
	q.Add("_pragma", "synchronous(FULL)")
	q.Set("_txlock", "immediate")
	u.RawQuery = q.Encode()
	db, err := sql.Open("sqlite", u.String())
	if err != nil {
		return nil, errors.New("无法打开本地统计数据库；请检查权限和磁盘空间。")
	}
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	s := &Store{db: db, path: path, zone: zone, timezone: name}
	if err = db.Ping(); err != nil {
		db.Close()
		return nil, errors.New("无法打开本地统计数据库；请检查权限和磁盘空间。")
	}
	current, err := os.Lstat(path)
	if err != nil || !privateFile(current) || !os.SameFile(info, current) {
		db.Close()
		return nil, errors.New("统计数据库在打开时发生变化。")
	}
	err = s.write(context.Background(), func(tx *sql.Tx) error { _, err := tx.Exec(schema); return err })
	if err != nil {
		db.Close()
		return nil, err
	}
	return s, nil
}

func privateFile(info os.FileInfo) bool {
	if info == nil || !info.Mode().IsRegular() || info.Mode().Perm()&077 != 0 {
		return false
	}
	if stat, ok := info.Sys().(*syscall.Stat_t); ok && int(stat.Uid) != os.Geteuid() {
		return false
	}
	return true
}

func localTimezone(name string) (*time.Location, string, error) {
	if name != "" && name != "local" {
		zone, err := time.LoadLocation(name)
		if err != nil {
			return nil, "", errors.New("统计时区无效。")
		}
		return zone, name, nil
	}
	var candidates []string
	if b, err := os.ReadFile("/etc/timezone"); err == nil {
		candidates = append(candidates, strings.TrimSpace(string(b)))
	}
	if path, err := filepath.EvalSymlinks("/etc/localtime"); err == nil {
		if _, tail, ok := strings.Cut(path, "/zoneinfo/"); ok {
			candidates = append(candidates, tail)
		}
	}
	for _, candidate := range candidates {
		if zone, err := time.LoadLocation(candidate); err == nil {
			return zone, candidate, nil
		}
	}
	return time.Local, time.Local.String(), nil
}

func (s *Store) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil
	}
	s.closed = true
	if err := s.db.Close(); err != nil {
		return errors.New("统计数据库关闭失败。")
	}
	return nil
}

func databaseError(err error) error {
	if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	return errors.New("统计数据库读写失败；请检查权限和磁盘空间。")
}

func (s *Store) write(ctx context.Context, fn func(*sql.Tx) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return errors.New("统计数据库已关闭。")
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return databaseError(err)
	}
	defer tx.Rollback()
	if err = fn(tx); err != nil {
		return err
	}
	if err = tx.Commit(); err != nil {
		return databaseError(err)
	}
	return nil
}

func decodeJSON(value string) (any, error) {
	decoder := json.NewDecoder(strings.NewReader(value))
	decoder.UseNumber()
	var out any
	if err := decoder.Decode(&out); err != nil {
		return nil, errors.New("统计数据库元数据格式无效。")
	}
	var extra any
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		return nil, errors.New("统计数据库元数据格式无效。")
	}
	return out, nil
}

func get(tx *sql.Tx, key string, fallback any) (any, error) {
	var value string
	if err := tx.QueryRow("SELECT value FROM meta WHERE key=?", key).Scan(&value); errors.Is(err, sql.ErrNoRows) {
		return fallback, nil
	} else if err != nil {
		return nil, databaseError(err)
	}
	return decodeJSON(value)
}

func set(tx *sql.Tx, key string, value any) error {
	b, err := json.Marshal(value)
	if err != nil {
		return errors.New("统计元数据无法编码。")
	}
	_, err = tx.Exec("INSERT INTO meta VALUES(?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value", key, string(b))
	if err != nil {
		return databaseError(err)
	}
	return nil
}

// Metadata excludes the private per-connection accounting baseline.
func (s *Store) Metadata() (domain.Object, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil, errors.New("统计数据库已关闭。")
	}
	rows, err := s.db.Query("SELECT key,value FROM meta WHERE key != 'baseline'")
	if err != nil {
		return nil, databaseError(err)
	}
	defer rows.Close()
	out := domain.Object{}
	for rows.Next() {
		var key, value string
		if err = rows.Scan(&key, &value); err != nil {
			return nil, databaseError(err)
		}
		parsed, err := decodeJSON(value)
		if err != nil {
			return nil, err
		}
		out[key] = parsed
	}
	if err = rows.Err(); err != nil {
		return nil, databaseError(err)
	}
	return out, nil
}

func (s *Store) SetSampleInterval(seconds float64) error {
	if math.IsNaN(seconds) || math.IsInf(seconds, 0) || seconds < .25 || seconds > 60 {
		return errors.New("统计采样间隔无效。")
	}
	return s.write(context.Background(), func(tx *sql.Tx) error { return set(tx, "sample_seconds", seconds) })
}

func (s *Store) SetStatus(status, message string, at time.Time) error {
	ts, err := timestamp(at)
	if err != nil {
		return err
	}
	return s.write(context.Background(), func(tx *sql.Tx) error {
		for _, entry := range []struct {
			key   string
			value any
		}{{"status", limit(domain.Sanitize(status), 40)}, {"message", domain.Redact(message)}, {"status_at", ts}} {
			if err := set(tx, entry.key, entry.value); err != nil {
				return err
			}
		}
		return nil
	})
}

func timestamp(at time.Time) (float64, error) {
	if at.IsZero() {
		at = time.Now()
	}
	ts := float64(at.Unix()) + float64(at.Nanosecond())/1e9
	if math.IsNaN(ts) || math.IsInf(ts, 0) || ts < 0 {
		return 0, errors.New("统计采样时间无效。")
	}
	return ts, nil
}

func counter(v any) (int64, error) {
	invalid := errors.New("核心流量计数格式无效。")
	switch n := v.(type) {
	case int:
		return counter(int64(n))
	case int64:
		if n >= 0 {
			return n, nil
		}
	case int32:
		if n >= 0 {
			return int64(n), nil
		}
	case int16:
		if n >= 0 {
			return int64(n), nil
		}
	case int8:
		if n >= 0 {
			return int64(n), nil
		}
	case uint:
		return counter(uint64(n))
	case uint64:
		if n <= math.MaxInt64 {
			return int64(n), nil
		}
	case uint32:
		return int64(n), nil
	case uint16:
		return int64(n), nil
	case uint8:
		return int64(n), nil
	case json.Number:
		if i, err := n.Int64(); err == nil && i >= 0 {
			return i, nil
		}
	case float64:
		if n >= 0 && n <= 9007199254740991 && !math.IsNaN(n) && !math.IsInf(n, 0) && math.Trunc(n) == n {
			return int64(n), nil
		}
	case float32:
		f := float64(n)
		if f >= 0 && f <= 16777215 && !math.IsNaN(f) && !math.IsInf(f, 0) && math.Trunc(f) == f {
			return int64(n), nil
		}
	}
	return 0, invalid
}

func limit(s string, n int) string {
	r := []rune(s)
	if len(r) > n {
		return string(r[:n])
	}
	return s
}
func label(value any, fallback string) string {
	s, ok := value.(string)
	if !ok || strings.TrimSpace(s) == "" {
		return fallback
	}
	if strings.Contains(s, "://") {
		return "[链接名称已隐藏]"
	}
	s = limit(strings.TrimSpace(domain.Redact(s)), 200)
	if s == "" {
		return fallback
	}
	return s
}

func parseConnections(value any) (map[string]connectionSample, []orderedConnection, error) {
	var items []any
	switch rows := value.(type) {
	case nil:
	case []any:
		items = rows
	case []domain.Object:
		for _, row := range rows {
			items = append(items, row)
		}
	default:
		return nil, nil, errors.New("核心连接统计格式无效。")
	}
	if len(items) > 50000 {
		return nil, nil, errors.New("核心连接统计格式无效。")
	}
	current := map[string]connectionSample{}
	order := []string{}
	for _, value := range items {
		row, ok := value.(map[string]any)
		if !ok {
			continue
		}
		id, ok := row["id"].(string)
		if !ok || id == "" || len([]rune(id)) > 200 {
			continue
		}
		uv, exists := row["upload"]
		if !exists {
			uv = int64(0)
		}
		dv, exists := row["download"]
		if !exists {
			dv = int64(0)
		}
		up, err := counter(uv)
		if err != nil {
			continue
		}
		down, err := counter(dv)
		if err != nil {
			continue
		}
		metadata := domain.Obj(row["metadata"])
		process := metadata["process"]
		if process == nil || process == "" {
			process = metadata["processPath"]
		}
		if path, ok := process.(string); ok {
			if i := strings.LastIndex(path, "/"); i >= 0 {
				process = path[i+1:]
			}
		}
		outbound := ""
		switch chains := row["chains"].(type) {
		case []any:
			for _, v := range chains {
				if name, ok := v.(string); ok && name != "" {
					outbound = name
					break
				}
			}
		case []string:
			for _, name := range chains {
				if name != "" {
					outbound = name
					break
				}
			}
		}
		upper := strings.ToUpper(outbound)
		blocked := upper == "REJECT" || upper == "REJECT-DROP" || upper == "REJECTDROP"
		path := "unclassified"
		if upper == "DIRECT" || upper == "COMPATIBLE" || upper == "PASS" {
			path = "direct"
		} else if outbound != "" && !blocked {
			path = "proxy"
		}
		node := label(outbound, "未分类")
		if path == "direct" {
			node = "直连"
		}
		if _, exists := current[id]; !exists {
			order = append(order, id)
		}
		current[id] = connectionSample{up, down, limit(domain.Str(row["start"]), 80), label(process, "未知应用"), label(metadata["host"], "IP／未知域名"), node, path, blocked}
	}
	ordered := make([]orderedConnection, 0, len(order))
	for _, id := range order {
		ordered = append(ordered, orderedConnection{id, current[id]})
	}
	return current, ordered, nil
}

func parseBaseline(value any) (*baseline, error) {
	if value == nil {
		return nil, nil
	}
	o, ok := value.(map[string]any)
	if !ok {
		return nil, errors.New("统计数据库基线格式无效。")
	}
	up, err := counter(o["upload"])
	if err != nil {
		return nil, errors.New("统计数据库基线格式无效。")
	}
	down, err := counter(o["download"])
	if err != nil {
		return nil, errors.New("统计数据库基线格式无效。")
	}
	ts, ok := number(o["timestamp"])
	if !ok || ts < 0 {
		return nil, errors.New("统计数据库基线时间无效。")
	}
	id := o["core_id"]
	if id != nil {
		if _, ok := id.(string); !ok {
			return nil, errors.New("统计数据库基线标识无效。")
		}
	}
	connections := map[string]connectionSample{}
	if raw := o["connections"]; raw != nil {
		rows, ok := raw.(map[string]any)
		if !ok {
			return nil, errors.New("统计数据库连接基线格式无效。")
		}
		for key, value := range rows {
			row, ok := value.(map[string]any)
			if !ok {
				return nil, errors.New("统计数据库连接基线格式无效。")
			}
			cu, err := counter(row["upload"])
			if err != nil {
				return nil, errors.New("统计数据库连接基线格式无效。")
			}
			cd, err := counter(row["download"])
			if err != nil {
				return nil, errors.New("统计数据库连接基线格式无效。")
			}
			connections[key] = connectionSample{Upload: cu, Download: cd, Start: domain.Str(row["start"])}
		}
	}
	return &baseline{up, down, ts, id, connections}, nil
}

func number(value any) (float64, bool) {
	var f float64
	switch n := value.(type) {
	case json.Number:
		var err error
		f, err = n.Float64()
		if err != nil {
			return 0, false
		}
	case float64:
		f = n
	case int64:
		f = float64(n)
	case int:
		f = float64(n)
	default:
		return 0, false
	}
	return f, !math.IsNaN(f) && !math.IsInf(f, 0)
}

// Sample commits totals, attribution and the next baseline in one transaction.
func (s *Store) Sample(ctx context.Context, at time.Time, coreID string, connections domain.Object) error {
	if connections == nil {
		return errors.New("核心流量统计格式无效。")
	}
	up, err := counter(connections["uploadTotal"])
	if err != nil {
		return err
	}
	down, err := counter(connections["downloadTotal"])
	if err != nil {
		return err
	}
	ts, err := timestamp(at)
	if err != nil {
		return err
	}
	if at.IsZero() {
		at = time.Unix(int64(ts), 0)
	}
	current, ordered, err := parseConnections(connections["connections"])
	if err != nil {
		return err
	}
	var identity any
	if coreID != "" {
		identity = limit(coreID, 200)
	}
	next := baseline{up, down, ts, identity, current}
	return s.write(ctx, func(tx *sql.Tx) error {
		value, err := get(tx, "baseline", nil)
		if err != nil {
			return err
		}
		old, err := parseBaseline(value)
		if err != nil {
			return err
		}
		started, err := get(tx, "started_at", nil)
		if err != nil {
			return err
		}
		if started == nil {
			if err = set(tx, "started_at", ts); err != nil {
				return err
			}
			if err = set(tx, "aggregation_timezone", s.timezone); err != nil {
				return err
			}
		}
		pending, err := get(tx, "reset_pending", false)
		if err != nil {
			return err
		}
		reset := old == nil || domain.Bool(pending) || old.CoreID != identity || up < old.Upload || down < old.Download
		if old != nil && ts < old.Timestamp {
			return errors.New("采样时间早于上次记录，请检查机器时钟。")
		}
		for _, entry := range []struct {
			key   string
			value any
		}{{"baseline", next}, {"last_sample", ts}, {"status", "collecting"}, {"message", ""}, {"reset_pending", false}} {
			if err = set(tx, entry.key, entry.value); err != nil {
				return err
			}
		}
		if reset {
			return nil
		}
		du, dd := up-old.Upload, down-old.Download
		bucket := int64(math.Floor(ts/60)) * 60
		day := at.In(s.zone).Format("2006-01-02")
		if err = addTotals(tx, "minute_totals", "bucket", bucket, du, dd); err != nil {
			return err
		}
		if err = addTotals(tx, "daily_totals", "day", day, du, dd); err != nil {
			return err
		}
		observed := []observation{}
		rawUp, rawDown := new(big.Int), new(big.Int)
		for _, entry := range ordered {
			item := entry.sample
			if item.Blocked {
				continue
			}
			cu, cd := item.Upload, item.Download
			if previous, exists := old.Connections[entry.id]; exists && previous.Start == item.Start {
				cu = max(int64(0), cu-previous.Upload)
				cd = max(int64(0), cd-previous.Download)
			}
			if cu != 0 || cd != 0 {
				observed = append(observed, observation{item, cu, cd})
				rawUp.Add(rawUp, big.NewInt(cu))
				rawDown.Add(rawDown, big.NewInt(cd))
			}
		}
		if rawUp.Cmp(big.NewInt(du)) > 0 || rawDown.Cmp(big.NewInt(dd)) > 0 {
			if err = set(tx, "attribution_warning", "连接与总计读取不同步，归因已按方向限制在核心总量内。"); err != nil {
				return err
			}
		}
		remainingUp, remainingDown := du, dd
		for i, row := range observed {
			au := allocation(row.upload, du, remainingUp, rawUp, i == len(observed)-1)
			ad := allocation(row.download, dd, remainingDown, rawDown, i == len(observed)-1)
			remainingUp -= au
			remainingDown -= ad
			for _, dimension := range []struct{ key, name string }{{"app", row.sample.App}, {"domain", row.sample.Domain}, {"node", row.sample.Node}} {
				if err = addRank(tx, "minute_rank", "bucket", bucket, dimension.key, dimension.name, row.sample.Path, au, ad); err != nil {
					return err
				}
				if err = addRank(tx, "daily_rank", "day", day, dimension.key, dimension.name, row.sample.Path, au, ad); err != nil {
					return err
				}
			}
		}
		return nil
	})
}

func allocation(value, total, remaining int64, raw *big.Int, last bool) int64 {
	if raw.Cmp(big.NewInt(total)) <= 0 {
		return min(value, remaining)
	}
	if last {
		return remaining
	}
	result := new(big.Int).Mul(big.NewInt(value), big.NewInt(total))
	result.Quo(result, raw)
	return min(result.Int64(), remaining)
}

// The WHERE guards keep SQLite from silently promoting overflowing integers to REAL.
func addTotals(tx *sql.Tx, table, key string, bucket any, up, down int64) error {
	query := "INSERT INTO " + table + " VALUES(?,?,?) ON CONFLICT(" + key + ") DO UPDATE SET upload=upload+excluded.upload,download=download+excluded.download WHERE upload<=? AND download<=?"
	result, err := tx.Exec(query, bucket, up, down, int64(math.MaxInt64)-up, int64(math.MaxInt64)-down)
	if err != nil {
		return databaseError(err)
	}
	count, err := result.RowsAffected()
	if err != nil {
		return databaseError(err)
	}
	if count != 1 {
		return errors.New("统计总量超过数据库整数范围，样本未写入。")
	}
	return nil
}

func addRank(tx *sql.Tx, table, key string, bucket any, dimension, name, path string, up, down int64) error {
	query := "INSERT INTO " + table + " VALUES(?,?,?,?,?,?) ON CONFLICT(" + key + ",dimension,name,path) DO UPDATE SET upload=upload+excluded.upload,download=download+excluded.download WHERE upload<=? AND download<=?"
	result, err := tx.Exec(query, bucket, dimension, name, path, up, down, int64(math.MaxInt64)-up, int64(math.MaxInt64)-down)
	if err != nil {
		return databaseError(err)
	}
	count, err := result.RowsAffected()
	if err != nil {
		return databaseError(err)
	}
	if count != 1 {
		return errors.New("统计排行超过数据库整数范围，样本未写入。")
	}
	return nil
}

func (s *Store) Gap(start, end time.Time, reason string) error {
	first, err := timestamp(start)
	if err != nil {
		return errors.New("采集中断时间无效。")
	}
	last, err := timestamp(end)
	if err != nil || last < first {
		return errors.New("采集中断时间无效。")
	}
	return s.write(context.Background(), func(tx *sql.Tx) error {
		if _, err := tx.Exec("INSERT OR IGNORE INTO gaps VALUES(?,?,?)", first, last, limit(domain.Redact(reason), 240)); err != nil {
			return databaseError(err)
		}
		return set(tx, "reset_pending", true)
	})
}

func (s *Store) periodRange(period, date string) (time.Time, time.Time, time.Time, error) {
	if period != "day" && period != "week" && period != "month" {
		return time.Time{}, time.Time{}, time.Time{}, errors.New("统计周期必须是日、周或月。")
	}
	if date == "" {
		date = time.Now().In(s.zone).Format("2006-01-02")
	}
	chosen, err := time.ParseInLocation("2006-01-02", date, s.zone)
	if err != nil || chosen.Format("2006-01-02") != date {
		return time.Time{}, time.Time{}, time.Time{}, errors.New("统计日期必须为 YYYY-MM-DD。")
	}
	first := chosen
	var end time.Time
	switch period {
	case "day":
		end = first.AddDate(0, 0, 1)
	case "week":
		first = chosen.AddDate(0, 0, -((int(chosen.Weekday()) + 6) % 7))
		end = first.AddDate(0, 0, 7)
	case "month":
		first = time.Date(chosen.Year(), chosen.Month(), 1, 0, 0, 0, 0, s.zone)
		end = first.AddDate(0, 1, 0)
	}
	return chosen, first, end, nil
}

func bytesTotal(up, down int64) uint64 { return uint64(up) + uint64(down) }

func (s *Store) Query(period, date, rank string) (domain.Object, error) {
	if rank != "app" && rank != "domain" && rank != "node" {
		return nil, errors.New("统计排行类型无效。")
	}
	chosen, first, end, err := s.periodRange(period, date)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return nil, errors.New("统计数据库已关闭。")
	}
	tx, err := s.db.BeginTx(context.Background(), &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, databaseError(err)
	}
	defer tx.Rollback()
	out, err := s.query(tx, period, rank, chosen, first, end)
	if err != nil {
		return nil, err
	}
	if err = tx.Commit(); err != nil {
		return nil, databaseError(err)
	}
	return out, nil
}

func (s *Store) query(tx *sql.Tx, period, rank string, chosen, first, end time.Time) (domain.Object, error) {
	firstDay, endDay := first.Format("2006-01-02"), end.Format("2006-01-02")
	var upload, download sql.NullInt64
	var count int64
	if err := tx.QueryRow("SELECT SUM(upload),SUM(download),COUNT(*) FROM daily_totals WHERE day>=? AND day<?", firstDay, endDay).Scan(&upload, &download, &count); err != nil {
		return nil, databaseError(err)
	}
	if upload.Int64 < 0 || download.Int64 < 0 {
		return nil, errors.New("统计数据库含无效流量总量。")
	}
	rankings := []domain.Object{}
	rows, err := tx.Query("SELECT name,SUM(upload),SUM(download) FROM daily_rank WHERE day>=? AND day<? AND dimension=? GROUP BY name ORDER BY SUM(upload)+SUM(download) DESC,name", firstDay, endDay, rank)
	if err != nil {
		return nil, databaseError(err)
	}
	for rows.Next() {
		var name string
		var u, d int64
		if err = rows.Scan(&name, &u, &d); err != nil {
			rows.Close()
			return nil, databaseError(err)
		}
		if u < 0 || d < 0 {
			rows.Close()
			return nil, errors.New("统计数据库含无效流量排行。")
		}
		rankings = append(rankings, domain.Object{"name": label(name, "未知"), "upload": u, "download": d, "total": bytesTotal(u, d)})
	}
	if err = rows.Err(); err != nil {
		rows.Close()
		return nil, databaseError(err)
	}
	rows.Close()
	pathValues := map[string]uint64{}
	observed := uint64(0)
	rows, err = tx.Query("SELECT path,SUM(upload),SUM(download) FROM daily_rank WHERE day>=? AND day<? AND dimension='node' GROUP BY path", firstDay, endDay)
	if err != nil {
		return nil, databaseError(err)
	}
	for rows.Next() {
		var path string
		var u, d int64
		if err = rows.Scan(&path, &u, &d); err != nil {
			rows.Close()
			return nil, databaseError(err)
		}
		if u < 0 || d < 0 {
			rows.Close()
			return nil, errors.New("统计数据库含无效出站排行。")
		}
		value := bytesTotal(u, d)
		if math.MaxUint64-observed < value {
			rows.Close()
			return nil, errors.New("统计归因总量超过整数范围。")
		}
		pathValues[path] = value
		observed += value
	}
	if err = rows.Err(); err != nil {
		rows.Close()
		return nil, databaseError(err)
	}
	rows.Close()
	gaps := []domain.Object{}
	rows, err = tx.Query("SELECT start,end,reason FROM gaps WHERE end>=? AND start<? ORDER BY start", float64(first.Unix()), float64(end.Unix()))
	if err != nil {
		return nil, databaseError(err)
	}
	for rows.Next() {
		var start, finish float64
		var reason string
		if err = rows.Scan(&start, &finish, &reason); err != nil {
			rows.Close()
			return nil, databaseError(err)
		}
		gaps = append(gaps, domain.Object{"start": start, "end": finish, "reason": domain.Redact(reason)})
	}
	if err = rows.Err(); err != nil {
		rows.Close()
		return nil, databaseError(err)
	}
	rows.Close()
	metadata := domain.Object{}
	for _, entry := range []struct {
		key      string
		fallback any
	}{{"started_at", nil}, {"last_sample", nil}, {"status", "waiting"}, {"sample_seconds", float64(1)}, {"attribution_warning", ""}, {"aggregation_timezone", s.timezone}, {"message", ""}} {
		value, err := get(tx, entry.key, entry.fallback)
		if err != nil {
			return nil, err
		}
		metadata[entry.key] = value
	}
	status := domain.Str(metadata["status"])
	last, lastOK := number(metadata["last_sample"])
	interval, intervalOK := number(metadata["sample_seconds"])
	if !intervalOK {
		interval = 1
	}
	if status == "collecting" && lastOK && float64(time.Now().UnixNano())/1e9-last > max(float64(5), 3*interval) {
		status = "stale"
	}
	timeline, err := s.timeline(tx, period, first, end)
	if err != nil {
		return nil, err
	}
	hasData := count > 0
	var up, down, total, coverage, attributed any
	paths := domain.Object{"proxy": nil, "direct": nil, "unclassified": nil}
	if hasData {
		if !upload.Valid || !download.Valid {
			return nil, errors.New("统计数据库总量缺失。")
		}
		value := bytesTotal(upload.Int64, download.Int64)
		up = upload.Int64
		down = download.Int64
		total = value
		attributed = observed
		proxy, direct := pathValues["proxy"], pathValues["direct"]
		unclassified := uint64(0)
		if proxy <= value && direct <= value-proxy {
			unclassified = value - proxy - direct
		}
		paths = domain.Object{"proxy": proxy, "direct": direct, "unclassified": unclassified}
		percent := 100.0
		if value != 0 {
			percent = min(float64(100), 100*float64(observed)/float64(value))
		}
		coverage = percent
	}
	started, startedOK := number(metadata["started_at"])
	var startedAt any
	if startedOK {
		seconds := int64(started)
		nanos := int64((started - float64(seconds)) * 1e9)
		startedAt = time.Unix(seconds, nanos).In(s.zone).Format(time.RFC3339Nano)
	}
	emptyReason := ""
	if !hasData {
		emptyReason = "此范围没有已采集的历史流量。"
		if startedOK && float64(first.Unix()) <= started && started < float64(end.Unix()) {
			emptyReason = "采集刚开始，仅建立基线，尚未记录增量。"
		}
	}
	timelineReason := ""
	if hasData && period == "day" && len(timeline) == 0 {
		timelineReason = "分钟明细已过保留期限，仅有日汇总。"
	}
	historyTimezone := domain.Str(metadata["aggregation_timezone"])
	timezoneNote := ""
	if historyTimezone != s.timezone {
		timezoneNote = "历史日汇总保留采集时区 " + domain.Sanitize(historyTimezone) + "；时区修改对新采样生效。"
	}
	return domain.Object{"upload": up, "download": down, "total": total, "paths": paths, "timeline": timeline, "rankings": rankings,
		"coverage": coverage, "attributed_total": attributed, "started_at": startedAt, "last_sample": metadata["last_sample"], "gaps": gaps, "status": domain.Sanitize(status),
		"period": period, "date": chosen.Format("2006-01-02"), "rank": rank, "timezone": s.timezone, "range_start": firstDay, "range_end": end.AddDate(0, 0, -1).Format("2006-01-02"),
		"empty_reason": emptyReason, "timeline_reason": timelineReason, "attribution_warning": domain.Redact(metadata["attribution_warning"]),
		"coverage_note":    "排行仅含采样时可观察到的连接；短连接可能遗漏，未分类包含核心总量与已归因量的差额。",
		"history_timezone": domain.Sanitize(historyTimezone), "timezone_note": timezoneNote, "partial_history": startedOK && started > float64(first.Unix()), "message": domain.Redact(metadata["message"])}, nil
}

func (s *Store) timeline(tx *sql.Tx, period string, first, end time.Time) ([]domain.Object, error) {
	timeline := []domain.Object{}
	if period == "day" {
		rows, err := tx.Query("SELECT bucket,upload,download FROM minute_totals WHERE bucket>=? AND bucket<? ORDER BY bucket", first.Unix(), end.Unix())
		if err != nil {
			return nil, databaseError(err)
		}
		defer rows.Close()
		indices := map[string]int{}
		for rows.Next() {
			var bucket, u, d int64
			if err = rows.Scan(&bucket, &u, &d); err != nil {
				return nil, databaseError(err)
			}
			if u < 0 || d < 0 {
				return nil, errors.New("统计数据库含无效分钟流量。")
			}
			label := time.Unix(bucket, 0).In(s.zone).Format("15:00")
			if i, exists := indices[label]; exists {
				entry := timeline[i]
				oldU, oldD := entry["upload"].(int64), entry["download"].(int64)
				if u > math.MaxInt64-oldU || d > math.MaxInt64-oldD {
					return nil, errors.New("统计小时总量超过整数范围。")
				}
				entry["upload"] = oldU + u
				entry["download"] = oldD + d
				entry["total"] = bytesTotal(oldU+u, oldD+d)
			} else {
				indices[label] = len(timeline)
				timeline = append(timeline, domain.Object{"label": label, "upload": u, "download": d, "total": bytesTotal(u, d)})
			}
		}
		if err = rows.Err(); err != nil {
			return nil, databaseError(err)
		}
		return timeline, nil
	}
	rows, err := tx.Query("SELECT day,upload,download FROM daily_totals WHERE day>=? AND day<? ORDER BY day", first.Format("2006-01-02"), end.Format("2006-01-02"))
	if err != nil {
		return nil, databaseError(err)
	}
	defer rows.Close()
	for rows.Next() {
		var day string
		var u, d int64
		if err = rows.Scan(&day, &u, &d); err != nil {
			return nil, databaseError(err)
		}
		if u < 0 || d < 0 {
			return nil, errors.New("统计数据库含无效日流量。")
		}
		timeline = append(timeline, domain.Object{"label": day, "upload": u, "download": d, "total": bytesTotal(u, d)})
	}
	if err = rows.Err(); err != nil {
		return nil, databaseError(err)
	}
	return timeline, nil
}

func csvName(value any) string {
	s := domain.Redact(value)
	trimmed := strings.TrimLeft(s, " \t\r\n")
	if trimmed != "" && strings.ContainsRune("=+-@\t\r\n", rune(trimmed[0])) {
		return "'" + s
	}
	return s
}

func csvValue(value any) string {
	if value == nil {
		return ""
	}
	switch n := value.(type) {
	case float64:
		return strconv.FormatFloat(n, 'g', -1, 64)
	case json.Number:
		return string(n)
	default:
		return fmt.Sprint(value)
	}
}

// Export returns CSV bytes; the caller chooses a private destination and writes atomically.
func (s *Store) Export(period, date, rank string) ([]byte, error) {
	out, err := s.Query(period, date, rank)
	if err != nil {
		return nil, err
	}
	var buffer bytes.Buffer
	writer := csv.NewWriter(&buffer)
	writer.UseCRLF = true
	write := func(row []string) error {
		if err := writer.Write(row); err != nil {
			return errors.New("无法导出流量 CSV。")
		}
		return nil
	}
	if err = write([]string{"range_start", "range_end", "timezone", "rank", "name", "upload_bytes", "download_bytes", "total_bytes"}); err != nil {
		return nil, err
	}
	for _, row := range domain.Rows(out["rankings"]) {
		if err = write([]string{domain.Str(out["range_start"]), domain.Str(out["range_end"]), domain.Str(out["timezone"]), rank, csvName(row["name"]), csvValue(row["upload"]), csvValue(row["download"]), csvValue(row["total"])}); err != nil {
			return nil, err
		}
	}
	for _, row := range [][]string{{domain.Str(out["range_start"]), domain.Str(out["range_end"]), domain.Str(out["timezone"]), "core_total", "核心总量", csvValue(out["upload"]), csvValue(out["download"]), csvValue(out["total"])}, {"coverage_percent", csvValue(out["coverage"])}, {"coverage_note", domain.Str(out["coverage_note"])}} {
		if err = write(row); err != nil {
			return nil, err
		}
	}
	for _, gap := range domain.Rows(out["gaps"]) {
		if err = write([]string{"gap", csvValue(gap["start"]), csvValue(gap["end"]), csvName(gap["reason"])}); err != nil {
			return nil, err
		}
	}
	writer.Flush()
	if writer.Error() != nil {
		return nil, errors.New("无法导出流量 CSV。")
	}
	return buffer.Bytes(), nil
}

func (s *Store) Clear() error {
	return s.write(context.Background(), func(tx *sql.Tx) error {
		for _, table := range []string{"meta", "minute_totals", "daily_totals", "minute_rank", "daily_rank", "gaps"} {
			if _, err := tx.Exec("DELETE FROM " + table); err != nil {
				return databaseError(err)
			}
		}
		return nil
	})
}

func (s *Store) Prune(minuteDays, dailyDays int, at time.Time) error {
	if minuteDays < 1 || minuteDays > 3650 || dailyDays < 1 || dailyDays > 36500 {
		return errors.New("统计保留期限无效。")
	}
	ts, err := timestamp(at)
	if err != nil {
		return err
	}
	if at.IsZero() {
		at = time.Unix(int64(ts), 0)
	}
	cutoff := at.In(s.zone).AddDate(0, 0, -dailyDays).Format("2006-01-02")
	return s.write(context.Background(), func(tx *sql.Tx) error {
		for _, table := range []string{"minute_totals", "minute_rank"} {
			if _, err := tx.Exec("DELETE FROM "+table+" WHERE bucket<?", ts-float64(minuteDays)*86400); err != nil {
				return databaseError(err)
			}
		}
		for _, table := range []string{"daily_totals", "daily_rank"} {
			if _, err := tx.Exec("DELETE FROM "+table+" WHERE day<?", cutoff); err != nil {
				return databaseError(err)
			}
		}
		if _, err := tx.Exec("DELETE FROM gaps WHERE end<?", ts-float64(dailyDays)*86400); err != nil {
			return databaseError(err)
		}
		return nil
	})
}
