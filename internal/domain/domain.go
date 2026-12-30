package domain

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"unicode"
)

const Version = "2.4.6"

type Object = map[string]any

func Obj(v any) Object {
	if o, ok := v.(map[string]any); ok && o != nil {
		return o
	}
	return Object{}
}
func Rows(v any) []Object {
	switch a := v.(type) {
	case []Object:
		return a
	case []any:
		out := make([]Object, 0, len(a))
		for _, v := range a {
			if o, ok := v.(map[string]any); ok {
				out = append(out, o)
			}
		}
		return out
	}
	return nil
}
func Str(v any) string {
	if v == nil {
		return ""
	}
	if s, ok := v.(string); ok {
		return s
	}
	return fmt.Sprint(v)
}
func Bool(v any) bool { b, _ := v.(bool); return b }
func Num(v any) float64 {
	var f float64
	switch n := v.(type) {
	case float64:
		f = n
	case float32:
		f = float64(n)
	case int:
		f = float64(n)
	case int64:
		f = float64(n)
	case int32:
		f = float64(n)
	case uint64:
		f = float64(n)
	case json.Number:
		f, _ = n.Float64()
	case string:
		f, _ = strconv.ParseFloat(n, 64)
	}
	if math.IsNaN(f) || math.IsInf(f, 0) {
		return 0
	}
	return f
}
func Int(v any) int { return int(Num(v)) }
func Size(v any) string {
	if v == nil {
		return "—"
	}
	n := Num(v)
	units := []string{"B", "KB", "MB", "GB", "TB"}
	i := 0
	for n >= 1024 && i < len(units)-1 {
		n /= 1024
		i++
	}
	if i == 0 {
		return fmt.Sprintf("%.0f %s", n, units[i])
	}
	return fmt.Sprintf("%.1f %s", n, units[i])
}
func Clone(v Object) Object {
	b, _ := json.Marshal(v)
	var o Object
	_ = json.Unmarshal(b, &o)
	if o == nil {
		o = Object{}
	}
	return o
}

var escapes = regexp.MustCompile("\\x1b(?:\\[[0-?]*[ -/]*[@-~]|\\][^\\x07\\x1b]*(?:\\x07|\\x1b\\\\)|.)")
var keys = regexp.MustCompile(`(?i)(["']?(?:secret|password|passwd|token|api[_-]?key|uuid|private[_-]?key|pre[_-]?shared[_-]?key|client[_-]?(?:id|key))["']?\s*[:=]\s*)(?:"[^"]*"|'[^']*'|[^\s,;&]+)`)
var bearer = regexp.MustCompile(`(?i)(authorization\s*:\s*(?:bearer\s+)?)[^\s,;]+`)
var query = regexp.MustCompile(`(?i)([?&](?:token|key|secret|password|auth|access_token)=)[^&\s]+`)
var userinfo = regexp.MustCompile(`(?i)(https?://)[^/\s@]+@`)
var privateKey = regexp.MustCompile(`(?is)-----BEGIN[^-]*PRIVATE KEY-----.*?-----END[^-]*PRIVATE KEY-----`)

func Sanitize(v any) string {
	s := escapes.ReplaceAllString(Str(v), "")
	var b strings.Builder
	count := 0
	for _, r := range s {
		if unicode.IsPrint(r) {
			b.WriteRune(r)
			count++
			if count >= 4096 {
				break
			}
		} else if r == '\n' || r == '\t' {
			b.WriteByte(' ')
		}
	}
	return b.String()
}
func Redact(v any) string {
	s := Sanitize(v)
	s = privateKey.ReplaceAllString(s, "[私钥已隐藏]")
	s = bearer.ReplaceAllString(s, "${1}[已隐藏]")
	s = keys.ReplaceAllString(s, "${1}[已隐藏]")
	s = userinfo.ReplaceAllString(s, "${1}[已隐藏]@")
	return query.ReplaceAllString(s, "${1}[已隐藏]")
}
func URLMask(s string) string {
	u, e := url.Parse(s)
	if e != nil || u.Host == "" {
		return "[链接已隐藏]"
	}
	return u.Scheme + "://" + u.Host + "/[已隐藏]"
}

func PrivateDir(path string) error {
	if e := os.MkdirAll(path, 0700); e != nil {
		return errors.New("无法建立私有目录")
	}
	i, e := os.Lstat(path)
	if e != nil || !i.IsDir() || i.Mode()&077 != 0 {
		return errors.New("目录必须为私有普通目录")
	}
	if s, ok := i.Sys().(*syscall.Stat_t); ok && int(s.Uid) != os.Geteuid() {
		return errors.New("目录所有者不符合要求")
	}
	return nil
}
func PrivateRead(path string, max int64, private bool) ([]byte, error) {
	fd, e := syscall.Open(path, syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if e != nil {
		return nil, errors.New("无法安全读取本地文件")
	}
	f := os.NewFile(uintptr(fd), path)
	defer f.Close()
	i, e := f.Stat()
	if e != nil || !i.Mode().IsRegular() || i.Size() > max {
		return nil, errors.New("文件类型或大小不符合要求")
	}
	if i.Mode()&022 != 0 || private && i.Mode()&077 != 0 {
		return nil, errors.New("文件权限不符合要求")
	}
	if s, ok := i.Sys().(*syscall.Stat_t); ok && int(s.Uid) != os.Geteuid() {
		return nil, errors.New("文件所有者不符合要求")
	}
	b, e := io.ReadAll(io.LimitReader(f, max+1))
	if e != nil {
		return nil, errors.New("文件读取失败")
	}
	if int64(len(b)) > max {
		return nil, errors.New("文件超过大小限制")
	}
	return b, nil
}
func AtomicWrite(path string, data []byte, mode os.FileMode) error {
	var owner *syscall.Stat_t
	if i, e := os.Lstat(path); e == nil {
		if !i.Mode().IsRegular() {
			return errors.New("写入目标必须为普通文件")
		}
		if s, ok := i.Sys().(*syscall.Stat_t); ok && int(s.Uid) != os.Geteuid() {
			return errors.New("写入目标所有者不符合要求")
		}
		owner, _ = i.Sys().(*syscall.Stat_t)
	} else if !errors.Is(e, os.ErrNotExist) {
		return e
	}
	f, e := os.CreateTemp(filepath.Dir(path), ".mihomo-go-")
	if e != nil {
		return e
	}
	name := f.Name()
	defer os.Remove(name)
	defer f.Close()
	if owner != nil && os.Geteuid() == 0 {
		if e = f.Chown(int(owner.Uid), int(owner.Gid)); e != nil {
			return e
		}
	}
	if e = f.Chmod(mode); e != nil {
		return e
	}
	if _, e = f.Write(data); e != nil {
		return e
	}
	if e = f.Sync(); e != nil {
		return e
	}
	if e = f.Close(); e != nil {
		return e
	}
	if e = os.Rename(name, path); e != nil {
		return e
	}
	d, e := os.Open(filepath.Dir(path))
	if e != nil {
		return e
	}
	defer d.Close()
	return d.Sync()
}
func WriteJSON(path string, v any) error {
	b, e := json.MarshalIndent(v, "", "  ")
	if e != nil {
		return e
	}
	return AtomicWrite(path, append(b, '\n'), 0600)
}
func Lock(path string) (func(), error) {
	fd, e := syscall.Open(path, syscall.O_CREAT|syscall.O_RDWR|syscall.O_NOFOLLOW, 0600)
	if e != nil {
		return nil, errors.New("无法取得操作锁")
	}
	f := os.NewFile(uintptr(fd), path)
	i, e := f.Stat()
	if e != nil || !i.Mode().IsRegular() || i.Mode()&077 != 0 {
		f.Close()
		return nil, errors.New("操作锁不符合要求")
	}
	if s, ok := i.Sys().(*syscall.Stat_t); ok && int(s.Uid) != os.Geteuid() {
		f.Close()
		return nil, errors.New("操作锁所有者不符合要求")
	}
	if e = syscall.Flock(fd, syscall.LOCK_EX|syscall.LOCK_NB); e != nil {
		f.Close()
		return nil, errors.New("其他设置正在进行，请稍后重试")
	}
	var once sync.Once
	return func() { once.Do(func() { _ = syscall.Flock(fd, syscall.LOCK_UN); _ = f.Close() }) }, nil
}
