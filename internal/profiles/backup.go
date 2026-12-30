package profiles

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"mihomo-tui/internal/domain"
	"modernc.org/sqlite"
)

func (m *Manager) outputPath(path, kind string) (string, error) {
	if path == "" {
		dir := filepath.Join(m.o.Root, kind)
		if e := domain.PrivateDir(dir); e != nil {
			return "", e
		}
		path = filepath.Join(dir, time.Now().UTC().Format("20060102T150405Z-")+newID()[:8])
		if kind == "backups" {
			path += ".tar.gz"
		} else {
			path += ".yaml"
		}
	}
	abs, e := filepath.Abs(path)
	if e != nil {
		return "", errors.New("输出路径无效")
	}
	abs = filepath.Clean(abs)
	for _, critical := range []string{m.o.ConfigFile, m.o.ProviderFile, m.o.LockFile, m.o.SubscriptionFile, filepath.Join(filepath.Dir(m.o.ConfigFile), "controller.secret")} {
		if abs == critical {
			return "", errors.New("导出或备份不能覆盖核心配置、认证、订阅资源或操作锁")
		}
	}
	rel, e := filepath.Rel(m.o.Root, abs)
	if e == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		parts := strings.Split(rel, string(filepath.Separator))
		if len(parts) < 2 || (parts[0] != "exports" && parts[0] != "backups") {
			return "", errors.New("状态目录内只能输出到 exports 或 backups")
		}
	}
	if e = checkTarget(abs, false, os.Geteuid()); e != nil {
		return "", e
	}
	return abs, nil
}
func (m *Manager) export(index domain.Object, id, path string) (domain.Object, error) {
	if _, e := find(index, id); e != nil {
		return nil, e
	}
	b, e := m.raw(id, "config.yaml")
	if e != nil {
		return nil, e
	}
	if path == "" {
		if e = domain.PrivateDir(filepath.Join(m.o.Root, "exports")); e != nil {
			return nil, e
		}
		path = filepath.Join(m.o.Root, "exports", id+".yaml")
	}
	path, e = m.outputPath(path, "exports")
	if e != nil {
		return nil, e
	}
	if e = writeFile(path, b, 0600, os.Geteuid(), -1); e != nil {
		return nil, e
	}
	return domain.Object{"id": id, "path": path, "message": "配置已导出到私有文件"}, nil
}
func sqliteURI(path, mode string) string {
	u := url.URL{Scheme: "file", Path: path}
	q := url.Values{}
	q.Set("mode", mode)
	q.Add("_pragma", "busy_timeout(5000)")
	u.RawQuery = q.Encode()
	return u.String()
}

type backupConn interface {
	NewBackup(string) (*sqlite.Backup, error)
	NewRestore(string) (*sqlite.Backup, error)
}

func runBackup(ctx context.Context, b *sqlite.Backup) error {
	deadline := time.NewTimer(30 * time.Second)
	defer deadline.Stop()
	for {
		more, e := b.Step(256)
		if e == nil && !more {
			return b.Finish()
		}
		if e != nil {
			var se *sqlite.Error
			if !errors.As(e, &se) || (se.Code()&255 != 5 && se.Code()&255 != 6) {
				_ = b.Finish()
				return errors.New("统计数据库复制失败")
			}
		}
		select {
		case <-ctx.Done():
			_ = b.Finish()
			return errors.New("统计数据库复制已取消")
		case <-deadline.C:
			_ = b.Finish()
			return errors.New("统计数据库复制超时")
		case <-time.After(5 * time.Millisecond):
		}
	}
}
func (m *Manager) sqliteSnapshot(ctx context.Context, path string) ([]byte, error) {
	if e := checkTarget(path, true, os.Geteuid()); e != nil {
		return nil, e
	}
	if missing(path) {
		return nil, errors.New("统计数据库不存在")
	}
	temp := filepath.Join(m.o.Root, ".sqlite-"+newID())
	defer os.Remove(temp)
	if e := m.privateWrite(temp, nil); e != nil {
		return nil, e
	}
	db, e := sql.Open("sqlite", sqliteURI(path, "ro"))
	if e != nil {
		return nil, errors.New("无法读取统计数据库")
	}
	defer db.Close()
	conn, e := db.Conn(ctx)
	if e != nil {
		return nil, errors.New("无法读取统计数据库")
	}
	defer conn.Close()
	e = conn.Raw(func(raw any) error {
		c, ok := raw.(backupConn)
		if !ok {
			return errors.New("统计复制接口不可用")
		}
		b, e := c.NewBackup(sqliteURI(temp, "rw"))
		if e != nil {
			return errors.New("无法建立统计快照")
		}
		return runBackup(ctx, b)
	})
	if e != nil {
		return nil, e
	}
	return safeRead(temp, maxBackup, true, os.Geteuid())
}
func (m *Manager) checkSQLite(ctx context.Context, b []byte) error {
	if int64(len(b)) > maxBackup || len(b) < 16 || string(b[:16]) != "SQLite format 3\x00" {
		return errors.New("统计备份数据库格式无效")
	}
	temp := filepath.Join(m.o.Root, ".sqlite-check-"+newID())
	defer os.Remove(temp)
	if e := m.privateWrite(temp, b); e != nil {
		return e
	}
	db, e := sql.Open("sqlite", sqliteURI(temp, "ro"))
	if e != nil {
		return errors.New("统计备份数据库校验失败")
	}
	defer db.Close()
	var result string
	if e = db.QueryRowContext(ctx, "PRAGMA quick_check").Scan(&result); e != nil || result != "ok" {
		return errors.New("统计备份数据库校验失败")
	}
	return nil
}
func (m *Manager) installStats(ctx context.Context, path string, b []byte) error {
	if e := m.checkSQLite(ctx, b); e != nil {
		return e
	}
	if e := checkTarget(path, true, os.Geteuid()); e != nil {
		return e
	}
	temp := filepath.Join(m.o.Root, ".sqlite-restore-"+newID())
	defer os.Remove(temp)
	if e := m.privateWrite(temp, b); e != nil {
		return e
	}
	if missing(path) {
		if e := m.privateWrite(path, nil); e != nil {
			return e
		}
	}
	db, e := sql.Open("sqlite", sqliteURI(path, "rw"))
	if e != nil {
		return errors.New("无法恢复统计数据库")
	}
	defer db.Close()
	conn, e := db.Conn(ctx)
	if e != nil {
		return errors.New("无法恢复统计数据库")
	}
	defer conn.Close()
	e = conn.Raw(func(raw any) error {
		c, ok := raw.(backupConn)
		if !ok {
			return errors.New("统计恢复接口不可用")
		}
		b, e := c.NewRestore(sqliteURI(temp, "ro"))
		if e != nil {
			return errors.New("无法恢复统计数据库")
		}
		return runBackup(ctx, b)
	})
	if e != nil {
		return e
	}
	if e = os.Chmod(path, 0600); e != nil {
		return errors.New("无法保留统计文件私有权限")
	}
	return nil
}
func (m *Manager) clearStats(ctx context.Context, path string) error {
	if missing(path) {
		return nil
	}
	if e := checkTarget(path, true, os.Geteuid()); e != nil {
		return e
	}
	db, e := sql.Open("sqlite", sqliteURI(path, "rw"))
	if e != nil {
		return errors.New("无法恢复统计空状态")
	}
	defer db.Close()
	tx, e := db.BeginTx(ctx, nil)
	if e != nil {
		return errors.New("无法恢复统计空状态")
	}
	defer tx.Rollback()
	rows, e := tx.QueryContext(ctx, "SELECT name FROM sqlite_master WHERE type='table' AND name NOT LIKE 'sqlite_%'")
	if e != nil {
		return errors.New("无法读取统计表")
	}
	tables := []string{}
	for rows.Next() {
		var s string
		if rows.Scan(&s) != nil {
			rows.Close()
			return errors.New("无法读取统计表")
		}
		tables = append(tables, s)
	}
	e = rows.Err()
	rows.Close()
	if e != nil {
		return errors.New("无法读取统计表")
	}
	for _, table := range tables {
		if _, e = tx.ExecContext(ctx, `DROP TABLE "`+strings.ReplaceAll(table, `"`, `""`)+`"`); e != nil {
			return errors.New("无法恢复统计空状态")
		}
	}
	if tx.Commit() != nil {
		return errors.New("无法提交统计恢复")
	}
	return nil
}
func settingsDefaults() domain.Object {
	return domain.Object{"language": "zh", "theme": "dark", "color_mode": "auto", "glyph_mode": "unicode", "accent": "#ff504e", "refresh_seconds": 1, "test_url": "https://www.gstatic.com/generate_204", "test_timeout_ms": 5000, "test_concurrency": 4, "auto_update_seconds": 0, "retry_seconds": 300, "stats_sample_seconds": 1, "stats_minute_days": 90, "stats_daily_days": 365, "stats_timezone": "local", "log_follow": true, "show_trend": true, "core_autostart": true, "control_url": "http://127.0.0.1:9090", "control_token": ""}
}
func validateSettings(o domain.Object) (domain.Object, error) {
	if o == nil {
		return nil, errors.New("设置文件格式无效")
	}
	result := settingsDefaults()
	enums := map[string][]string{"language": {"zh", "en"}, "theme": {"auto", "dark", "light"}, "color_mode": {"auto", "256", "8", "none"}, "glyph_mode": {"unicode", "ascii"}}
	ints := map[string][2]float64{"test_timeout_ms": {100, 60000}, "test_concurrency": {1, 32}, "auto_update_seconds": {0, 2592000}, "retry_seconds": {10, 86400}, "stats_minute_days": {1, 3650}, "stats_daily_days": {1, 36500}}
	numbers := map[string][2]float64{"refresh_seconds": {0.2, 60}, "stats_sample_seconds": {0.5, 60}}
	bad := errors.New("备份中的设置项或数值无效")
	for k, v := range o {
		if _, ok := result[k]; !ok {
			return nil, bad
		}
		if choices, ok := enums[k]; ok {
			s, ok := v.(string)
			found := false
			if ok {
				for _, c := range choices {
					if s == c {
						found = true
					}
				}
			}
			if !found {
				return nil, bad
			}
		}
		if k == "log_follow" || k == "show_trend" || k == "core_autostart" {
			if _, ok := v.(bool); !ok {
				return nil, bad
			}
		}
		if bounds, ok := ints[k]; ok {
			f := domain.Num(v)
			switch v.(type) {
			case float64, float32, int, int64, int32, json.Number:
			default:
				return nil, bad
			}
			if f < bounds[0] || f > bounds[1] || f != float64(int64(f)) || k == "auto_update_seconds" && f > 0 && f < 60 {
				return nil, bad
			}
		}
		if bounds, ok := numbers[k]; ok {
			f := domain.Num(v)
			switch v.(type) {
			case float64, float32, int, int64, int32, json.Number:
			default:
				return nil, bad
			}
			if f < bounds[0] || f > bounds[1] {
				return nil, bad
			}
		}
		if k == "accent" {
			s, ok := v.(string)
			if !ok || !regexp.MustCompile(`^#[0-9a-fA-F]{6}$`).MatchString(s) {
				return nil, bad
			}
			v = strings.ToLower(s)
		}
		if k == "control_token" {
			s, ok := v.(string)
			if !ok || len(s) > 4096 {
				return nil, bad
			}
			for _, r := range s {
				if r <= 32 || r > 126 {
					return nil, bad
				}
			}
		}
		if k == "stats_timezone" {
			s, ok := v.(string)
			if !ok || len(s) > 128 {
				return nil, bad
			}
			if s != "local" {
				if _, e := time.LoadLocation(s); e != nil {
					return nil, bad
				}
			}
		}
		if k == "control_url" || k == "test_url" {
			s, ok := v.(string)
			if !ok || len(s) > 8192 {
				return nil, bad
			}
			for _, r := range s {
				if r <= 32 || r == 127 {
					return nil, bad
				}
			}
			u, e := url.Parse(s)
			if e != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil || u.Fragment != "" {
				return nil, bad
			}
			if k == "control_url" && (u.RawQuery != "" || u.Path != "" && u.Path != "/") {
				return nil, bad
			}
			if k == "control_url" && u.Scheme == "http" && u.Hostname() != "localhost" && u.Hostname() != "127.0.0.1" && u.Hostname() != "::1" {
				return nil, bad
			}
			if k == "control_url" {
				v = strings.TrimRight(s, "/")
			}
		}
		result[k] = v
	}
	return result, nil
}
func (m *Manager) backup(ctx context.Context, index domain.Object, path string, stats bool) (domain.Object, error) {
	runtime := domain.Object{"configs": domain.Object{}, "selections": domain.Object{}}
	if r, e := m.runtime(ctx); e == nil {
		runtime = r
		if active := domain.Str(index["active"]); active != "" {
			item, e := find(index, active)
			if e != nil {
				return nil, e
			}
			item["selections"] = runtime["selections"]
		}
	}
	settings := settingsDefaults()
	sp := filepath.Join(m.o.Root, "settings.json")
	if !missing(sp) {
		b, e := safeRead(sp, 128*1024, true, os.Geteuid())
		if e != nil {
			return nil, e
		}
		var o domain.Object
		if json.Unmarshal(b, &o) != nil {
			return nil, errors.New("本地设置文件无效")
		}
		settings, e = validateSettings(o)
		if e != nil {
			return nil, e
		}
	}
	ib, e := marshal(index)
	if e != nil {
		return nil, errors.New("备份索引编码失败")
	}
	sb, e := marshal(settings)
	if e != nil {
		return nil, errors.New("备份设置编码失败")
	}
	rb, e := marshal(runtime)
	if e != nil {
		return nil, errors.New("备份运行设置编码失败")
	}
	files := map[string][]byte{"profiles.json": ib, "settings.json": sb, "runtime.json": rb}
	for _, item := range domain.Rows(index["profiles"]) {
		id := domain.Str(item["id"])
		b, e := m.raw(id, "config.yaml")
		if e != nil {
			return nil, e
		}
		files["profiles/"+id+"/config.yaml"] = b
		if domain.Bool(item["wrapper_provider"]) {
			b, e = m.raw(id, "subscription.yaml")
			if e != nil {
				return nil, e
			}
			files["profiles/"+id+"/subscription.yaml"] = b
		}
	}
	countStats := false
	if stats {
		for _, name := range []string{"traffic.sqlite3", "stats.sqlite3"} {
			if !missing(filepath.Join(m.o.Root, name)) {
				b, e := m.sqliteSnapshot(ctx, filepath.Join(m.o.Root, name))
				if e != nil {
					return nil, e
				}
				files[name] = b
				countStats = true
			}
		}
	}
	hashes := domain.Object{}
	var total int64
	for name, b := range files {
		total += int64(len(b))
		sum := sha256.Sum256(b)
		hashes[name] = hex.EncodeToString(sum[:])
	}
	if total > maxBackup {
		return nil, errors.New("备份超过 128 MiB 大小限制")
	}
	files["manifest.json"], e = marshal(domain.Object{"version": 1, "created_at": now(), "files": hashes})
	if e != nil {
		return nil, errors.New("备份清单编码失败")
	}
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	names := []string{}
	for name := range files {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		b := files[name]
		if e = tw.WriteHeader(&tar.Header{Name: name, Mode: 0600, Size: int64(len(b)), ModTime: time.Now(), Typeflag: tar.TypeReg}); e != nil {
			return nil, errors.New("无法建立备份归档")
		}
		if _, e = tw.Write(b); e != nil {
			return nil, errors.New("无法建立备份归档")
		}
	}
	if tw.Close() != nil || gz.Close() != nil {
		return nil, errors.New("无法完成备份归档")
	}
	if int64(buf.Len()) > maxBackup {
		return nil, errors.New("备份超过大小限制")
	}
	path, e = m.outputPath(path, "backups")
	if e != nil {
		return nil, e
	}
	if e = writeFile(path, buf.Bytes(), 0600, os.Geteuid(), -1); e != nil {
		return nil, e
	}
	return domain.Object{"path": path, "profile_count": len(domain.Rows(index["profiles"])), "include_stats": countStats, "message": "备份已保存到私有文件"}, nil
}

type backupData struct {
	index, settings, runtime domain.Object
	files                    map[string][]byte
}

func (m *Manager) readBackup(ctx context.Context, path string) (*backupData, error) {
	bad := errors.New("备份文件无效、损坏或包含不允许的内容，原状态保持不变")
	raw, e := safeRead(path, maxBackup, true, os.Geteuid())
	if e != nil {
		return nil, e
	}
	compressed := bytes.NewReader(raw)
	gz, e := gzip.NewReader(compressed)
	if e != nil {
		return nil, bad
	}
	defer gz.Close()
	gz.Multistream(false)
	tr := tar.NewReader(gz)
	files := map[string][]byte{}
	var total int64
	for {
		h, e := tr.Next()
		if e == io.EOF {
			break
		}
		if e != nil {
			return nil, bad
		}
		if h.Typeflag != tar.TypeReg && h.Typeflag != tar.TypeRegA || len(files) >= maxProfiles*2+8 || h.Size < 0 || h.Size > maxBackup {
			return nil, bad
		}
		if _, ok := files[h.Name]; ok {
			return nil, bad
		}
		if h.Name != "manifest.json" && h.Name != "runtime.json" {
			if _, e := m.statePath(h.Name); e != nil {
				return nil, bad
			}
		}
		if !isStats(h.Name) {
			limit := maxConfig
			if strings.HasSuffix(h.Name, ".json") {
				limit = maxIndex
			}
			if h.Size > limit {
				return nil, bad
			}
		}
		total += h.Size
		if total > maxBackup {
			return nil, bad
		}
		b, e := io.ReadAll(io.LimitReader(tr, h.Size+1))
		if e != nil || int64(len(b)) != h.Size {
			return nil, bad
		}
		files[h.Name] = b
	}
	// Python tarfile pads to 10 KiB; allow only bounded zero padding after the tar EOF.
	padding, e := io.ReadAll(io.LimitReader(gz, 10241))
	if e != nil || len(padding) > 10240 || compressed.Len() != 0 {
		return nil, bad
	}
	for _, b := range padding {
		if b != 0 {
			return nil, bad
		}
	}
	var manifest domain.Object
	if json.Unmarshal(files["manifest.json"], &manifest) != nil || domain.Num(manifest["version"]) != 1 {
		return nil, bad
	}
	delete(files, "manifest.json")
	hashes, ok := manifest["files"].(map[string]any)
	if !ok || len(hashes) != len(files) {
		return nil, bad
	}
	for name, b := range files {
		sum := sha256.Sum256(b)
		if hashes[name] != hex.EncodeToString(sum[:]) {
			return nil, bad
		}
	}
	data := &backupData{files: files}
	if json.Unmarshal(files["profiles.json"], &data.index) != nil {
		return nil, bad
	}
	if _, e = m.validateIndex(data.index); e != nil {
		return nil, bad
	}
	var settings domain.Object
	if json.Unmarshal(files["settings.json"], &settings) != nil {
		return nil, bad
	}
	data.settings, e = validateSettings(settings)
	if e != nil {
		return nil, bad
	}
	if json.Unmarshal(files["runtime.json"], &data.runtime) != nil {
		return nil, bad
	}
	if _, ok = data.runtime["configs"].(map[string]any); !ok {
		return nil, bad
	}
	if _, e = validateSelections(data.runtime["selections"]); e != nil {
		return nil, bad
	}
	expected := map[string]bool{"profiles.json": true, "settings.json": true, "runtime.json": true}
	for _, item := range domain.Rows(data.index["profiles"]) {
		id := domain.Str(item["id"])
		rel := "profiles/" + id + "/config.yaml"
		if _, e = parseDocument(files[rel]); e != nil {
			return nil, bad
		}
		expected[rel] = true
		if domain.Bool(item["wrapper_provider"]) {
			rel = "profiles/" + id + "/subscription.yaml"
			if _, e = parseDocument(files[rel]); e != nil {
				return nil, bad
			}
			expected[rel] = true
		}
	}
	for name, b := range files {
		if isStats(name) {
			if e = m.checkSQLite(ctx, b); e != nil {
				return nil, bad
			}
		} else if !expected[name] {
			return nil, bad
		}
	}
	return data, nil
}
func boolOption(p domain.Object, key string, def bool) (bool, error) {
	v, ok := p[key]
	if !ok || v == nil {
		return def, nil
	}
	b, ok := v.(bool)
	if !ok {
		return false, errors.New("恢复内容选项无效")
	}
	return b, nil
}
func (m *Manager) restore(ctx context.Context, current domain.Object, p domain.Object) (domain.Object, error) {
	profiles, e := boolOption(p, "include_profiles", true)
	if e != nil {
		return nil, e
	}
	settings, e := boolOption(p, "include_settings", true)
	if e != nil {
		return nil, e
	}
	stats, e := boolOption(p, "include_stats", true)
	if e != nil {
		return nil, e
	}
	if !profiles && !settings && !stats {
		return nil, errors.New("请至少选择一种备份内容")
	}
	data, e := m.readBackup(ctx, domain.Str(p["path"]))
	if e != nil {
		return nil, e
	}
	c := changes{index: current, archives: map[string][]byte{}, stats: map[string][]byte{}}
	if profiles {
		c.index = data.index
		for _, item := range domain.Rows(data.index["profiles"]) {
			id := domain.Str(item["id"])
			rel := "profiles/" + id + "/"
			raw := data.files[rel+"config.yaml"]
			var provider []byte
			if domain.Bool(item["wrapper_provider"]) {
				provider = data.files[rel+"subscription.yaml"]
			}
			var baseline domain.Object
			if data.index["active"] != id {
				baseline, e = m.archiveCurrent()
				if e != nil {
					return nil, e
				}
			}
			rendered, provider, e := m.prepared(item, raw, provider, baseline)
			if e != nil {
				return nil, e
			}
			if e = m.validate(ctx, rendered, provider); e != nil {
				return nil, e
			}
			c.archives[rel+"config.yaml"] = raw
			if provider != nil {
				c.archives[rel+"subscription.yaml"] = provider
			}
			if data.index["active"] == id {
				c.candidate = rendered
				c.provider = provider
				c.selections = domain.Obj(item["selections"])
				c.runtimeSettings = domain.Obj(data.runtime["configs"])
			}
		}
		if c.candidate == nil && domain.Str(current["active"]) != "" {
			return nil, errors.New("备份没有活动配置，无法覆盖正在使用的配置")
		}
	}
	if settings {
		c.settings, e = marshal(data.settings)
		if e != nil {
			return nil, errors.New("无法编码恢复设置")
		}
	}
	if stats {
		for name, b := range data.files {
			if isStats(name) {
				c.stats[name] = b
			}
		}
	}
	if e = m.transaction(ctx, c); e != nil {
		return nil, e
	}
	message := "所选备份内容已恢复"
	if c.candidate != nil {
		message = "备份已恢复，核心状态已核对"
	}
	return domain.Object{"profile_count": len(domain.Rows(c.index["profiles"])), "include_profiles": profiles, "include_settings": settings, "include_stats": len(c.stats) > 0, "message": message}, nil
}
