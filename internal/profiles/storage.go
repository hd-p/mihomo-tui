package profiles

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"
	"unicode"

	"mihomo-tui/internal/domain"
)

const maxConfig int64 = 10 * 1024 * 1024
const maxIndex int64 = 2 * 1024 * 1024
const maxBackup int64 = 128 * 1024 * 1024
const maxProfiles = 64

var idPattern = regexp.MustCompile(`^[0-9a-f]{32}$`)
var publicURLs = regexp.MustCompile(`(?i)https?://[^\s]+`)

func publicText(v any) string {
	s := publicURLs.ReplaceAllString(domain.Redact(v), "[链接已隐藏]")
	r := []rune(s)
	if len(r) > 160 {
		r = r[:160]
	}
	return string(r)
}
func now() string { return time.Now().UTC().Format(time.RFC3339) }
func newID() string {
	var b [16]byte
	if _, e := rand.Read(b[:]); e != nil {
		return ""
	}
	return hex.EncodeToString(b[:])
}
func validID(id string) error {
	if !idPattern.MatchString(id) {
		return errors.New("配置编号无效")
	}
	return nil
}
func validName(s string) (string, error) {
	if strings.TrimSpace(s) == "" || len([]rune(strings.TrimSpace(s))) > 120 {
		return "", errors.New("配置名称必须是 1 至 120 个可显示字符")
	}
	for _, r := range s {
		if !unicode.IsPrint(r) {
			return "", errors.New("配置名称包含不可显示字符")
		}
	}
	return strings.TrimSpace(s), nil
}
func validInterval(v any) (int64, error) {
	if _, ok := v.(bool); ok {
		return 0, errors.New("更新间隔无效")
	}
	n := domain.Num(v)
	if n < 0 || n > 2592000 || n != float64(int64(n)) || n > 0 && n < 60 {
		return 0, errors.New("更新间隔应为关闭或 60 至 2592000 秒")
	}
	switch v.(type) {
	case float64, float32, int, int64, int32, json.Number:
	default:
		return 0, errors.New("更新间隔必须为整数")
	}
	return int64(n), nil
}
func marshal(v any) ([]byte, error) {
	b, e := json.MarshalIndent(v, "", "  ")
	return append(b, '\n'), e
}
func missing(path string) bool { _, e := os.Lstat(path); return errors.Is(e, os.ErrNotExist) }

// Check every existing ancestor, so private state cannot be redirected by a symlink.
func realParents(path string) error {
	abs, e := filepath.Abs(path)
	if e != nil {
		return errors.New("本地路径无效")
	}
	for p := filepath.Dir(abs); ; p = filepath.Dir(p) {
		i, e := os.Lstat(p)
		if e != nil || !i.IsDir() || i.Mode()&os.ModeSymlink != 0 {
			return errors.New("目标目录必须是真实的普通目录")
		}
		if p == filepath.Dir(p) {
			break
		}
	}
	return nil
}
func safeRead(path string, limit int64, private bool, uid int) ([]byte, error) {
	if e := realParents(path); e != nil {
		return nil, e
	}
	fd, e := syscall.Open(path, syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if e != nil {
		return nil, errors.New("无法安全读取本地文件")
	}
	f := os.NewFile(uintptr(fd), path)
	defer f.Close()
	i, e := f.Stat()
	if e != nil || !i.Mode().IsRegular() || i.Size() > limit {
		return nil, errors.New("文件类型或大小不符合要求")
	}
	mask := os.FileMode(022)
	if private {
		mask = 077
	}
	st, ok := i.Sys().(*syscall.Stat_t)
	if i.Mode()&mask != 0 || !ok || uid >= 0 && int(st.Uid) != uid {
		return nil, errors.New("文件所有者或权限不符合要求")
	}
	b, e := io.ReadAll(io.LimitReader(f, limit+1))
	if e != nil || int64(len(b)) > limit {
		return nil, errors.New("无法读取文件或超过大小限制")
	}
	return b, nil
}
func checkTarget(path string, private bool, uid int) error {
	if e := realParents(path); e != nil {
		return e
	}
	i, e := os.Lstat(path)
	if errors.Is(e, os.ErrNotExist) {
		return nil
	}
	if e != nil {
		return errors.New("无法检查目标文件")
	}
	mask := os.FileMode(022)
	if private {
		mask = 077
	}
	st, ok := i.Sys().(*syscall.Stat_t)
	if !i.Mode().IsRegular() || i.Mode()&mask != 0 || !ok || uid >= 0 && int(st.Uid) != uid {
		return errors.New("目标文件类型、所有者或权限不符合要求")
	}
	return nil
}

type fileSnapshot struct {
	Data []byte `json:"data"`
	Mode uint32 `json:"mode"`
	UID  int    `json:"uid"`
	GID  int    `json:"gid"`
}

func snapshot(path string, private bool, uid int, limit int64) (*fileSnapshot, error) {
	if e := checkTarget(path, private, uid); e != nil {
		return nil, e
	}
	if missing(path) {
		return nil, nil
	}
	b, e := safeRead(path, limit, private, uid)
	if e != nil {
		return nil, e
	}
	i, e := os.Lstat(path)
	if e != nil {
		return nil, errors.New("无法记录原文件")
	}
	st := i.Sys().(*syscall.Stat_t)
	return &fileSnapshot{b, uint32(i.Mode().Perm()), int(st.Uid), int(st.Gid)}, nil
}
func writeFile(path string, b []byte, mode os.FileMode, uid, gid int) error {
	if e := checkTarget(path, false, uid); e != nil {
		return e
	}
	f, e := os.CreateTemp(filepath.Dir(path), ".mihomo-profile-")
	if e != nil {
		return errors.New("无法建立私有临时文件")
	}
	name := f.Name()
	defer os.Remove(name)
	defer f.Close()
	if e = f.Chmod(mode); e != nil {
		return errors.New("无法设置文件权限")
	}
	if e = f.Chown(uid, gid); e != nil {
		return errors.New("无法保留文件所有者")
	}
	if _, e = f.Write(b); e != nil {
		return errors.New("无法保存文件")
	}
	if e = f.Sync(); e != nil {
		return errors.New("无法同步文件")
	}
	if e = f.Close(); e != nil {
		return errors.New("无法关闭文件")
	}
	if e = os.Rename(name, path); e != nil {
		return errors.New("无法替换文件")
	}
	d, e := os.Open(filepath.Dir(path))
	if e != nil {
		return errors.New("无法同步目录")
	}
	defer d.Close()
	if e = d.Sync(); e != nil {
		return errors.New("无法同步目录")
	}
	return nil
}
func restoreFile(path string, s *fileSnapshot) error {
	if s == nil {
		if e := checkTarget(path, false, os.Geteuid()); e != nil {
			return e
		}
		if e := os.Remove(path); e != nil && !errors.Is(e, os.ErrNotExist) {
			return errors.New("无法清理恢复文件")
		}
		return nil
	}
	return writeFile(path, s.Data, os.FileMode(s.Mode), s.UID, s.GID)
}
func (m *Manager) ensure() error {
	if e := realParents(m.o.Root); e != nil {
		return e
	}
	if e := domain.PrivateDir(m.o.Root); e != nil {
		return e
	}
	return domain.PrivateDir(filepath.Join(m.o.Root, "profiles"))
}
func (m *Manager) lock() (func(), error) {
	if e := m.ensure(); e != nil {
		return nil, e
	}
	if e := realParents(m.o.LockFile); e != nil {
		return nil, e
	}
	return domain.Lock(m.o.LockFile)
}
func (m *Manager) archive(id, kind string) (string, error) {
	if e := validID(id); e != nil {
		return "", e
	}
	if kind != "config.yaml" && kind != "subscription.yaml" && kind != "edit.yaml" {
		return "", errors.New("配置文件类型无效")
	}
	return filepath.Join(m.o.Root, "profiles", id, kind), nil
}
func (m *Manager) raw(id, kind string) ([]byte, error) {
	p, e := m.archive(id, kind)
	if e != nil {
		return nil, e
	}
	if e = domain.PrivateDir(filepath.Dir(p)); e != nil {
		return nil, e
	}
	return safeRead(p, maxConfig, true, os.Geteuid())
}
func (m *Manager) privateWrite(path string, b []byte) error {
	if e := checkTarget(path, true, os.Geteuid()); e != nil {
		return e
	}
	return writeFile(path, b, 0600, os.Geteuid(), -1)
}
func validateSelections(v any) (domain.Object, error) {
	o, ok := v.(map[string]any)
	if !ok || len(o) > 512 {
		return nil, errors.New("节点选择记录无效")
	}
	for k, v := range o {
		s, ok := v.(string)
		if !ok || len(k) > 4096 || len(s) > 4096 {
			return nil, errors.New("节点选择记录无效")
		}
	}
	return o, nil
}
func (m *Manager) validateIndex(v domain.Object) (domain.Object, error) {
	if domain.Num(v["version"]) != 1 {
		return nil, errors.New("配置档案索引格式无效")
	}
	switch v["profiles"].(type) {
	case []any, []domain.Object:
	default:
		return nil, errors.New("配置档案列表无效")
	}
	rows := domain.Rows(v["profiles"])
	count := len(rows)
	if entries, ok := v["profiles"].([]any); ok && len(entries) != count {
		return nil, errors.New("配置档案条目无效")
	}
	if count > maxProfiles {
		return nil, errors.New("配置数量超过上限")
	}
	ids := map[string]bool{}
	for _, p := range rows {
		id := domain.Str(p["id"])
		if e := validID(id); e != nil {
			return nil, e
		}
		if ids[id] {
			return nil, errors.New("配置编号重复")
		}
		ids[id] = true
		name, ok := p["name"].(string)
		if !ok {
			return nil, errors.New("配置名称无效")
		}
		if _, e := validName(name); e != nil {
			return nil, e
		}
		if p["source"] != "local" && p["source"] != "url" {
			return nil, errors.New("配置来源类型无效")
		}
		if u := domain.Str(p["url"]); u != "" {
			if _, e := validateURL(u); e != nil {
				return nil, e
			}
		}
		if iv, ok := p["interval_seconds"]; ok {
			if _, e := validInterval(iv); e != nil {
				return nil, e
			}
		}
		if w, ok := p["wrapper_provider"]; ok && w != nil {
			if _, ok = w.(bool); !ok {
				return nil, errors.New("配置资源记录无效")
			}
		}
		if s, ok := p["selections"]; ok && s != nil {
			if _, e := validateSelections(s); e != nil {
				return nil, e
			}
		}
	}
	if a := domain.Str(v["active"]); a != "" && !ids[a] {
		return nil, errors.New("活动配置不存在")
	}
	return v, nil
}
func (m *Manager) readIndex() (domain.Object, error) {
	p := filepath.Join(m.o.Root, "profiles.json")
	if missing(p) {
		return domain.Object{"version": 1, "active": nil, "profiles": []domain.Object{}}, nil
	}
	b, e := safeRead(p, maxIndex, true, os.Geteuid())
	if e != nil {
		return nil, e
	}
	var v domain.Object
	if json.Unmarshal(b, &v) != nil {
		return nil, errors.New("配置档案索引无效")
	}
	return m.validateIndex(v)
}
func (m *Manager) saveIndex(v domain.Object) error {
	if _, e := m.validateIndex(v); e != nil {
		return e
	}
	b, e := marshal(v)
	if e != nil {
		return errors.New("配置索引编码失败")
	}
	return m.privateWrite(filepath.Join(m.o.Root, "profiles.json"), b)
}
func find(index domain.Object, id string) (domain.Object, error) {
	if e := validID(id); e != nil {
		return nil, e
	}
	for _, p := range domain.Rows(index["profiles"]) {
		if p["id"] == id {
			return p, nil
		}
	}
	return nil, errors.New("配置不存在")
}
func (m *Manager) statePath(relative string) (string, error) {
	if filepath.IsAbs(relative) || filepath.ToSlash(filepath.Clean(relative)) != relative || strings.Contains(relative, "\\") {
		return "", errors.New("配置恢复路径无效")
	}
	if relative == "profiles.json" || relative == "settings.json" || isStats(relative) {
		return filepath.Join(m.o.Root, relative), nil
	}
	parts := strings.Split(relative, "/")
	if len(parts) == 3 && parts[0] == "profiles" && idPattern.MatchString(parts[1]) && (parts[2] == "config.yaml" || parts[2] == "subscription.yaml") {
		return filepath.Join(m.o.Root, relative), nil
	}
	return "", errors.New("配置恢复路径不在允许范围")
}
func isStats(s string) bool { return s == "traffic.sqlite3" || s == "stats.sqlite3" }
