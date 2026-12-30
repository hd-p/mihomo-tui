package backend

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"mihomo-tui/internal/domain"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const proxyBase = "org.gnome.system.proxy"

var proxyKeys = []string{proxyBase + "/ignore-hosts", proxyBase + "/use-same-proxy", proxyBase + ".http/host", proxyBase + ".http/port", proxyBase + ".http/enabled", proxyBase + ".http/use-authentication", proxyBase + ".https/host", proxyBase + ".https/port", proxyBase + ".socks/host", proxyBase + ".socks/port", proxyBase + "/mode"}

func managedProxy(port int) domain.Object {
	return domain.Object{proxyKeys[0]: []any{"localhost", "127.0.0.0/8", "::1", "10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16", "169.254.0.0/16", "fc00::/7", "fe80::/10", "*.local"}, proxyKeys[1]: false, proxyKeys[2]: "127.0.0.1", proxyKeys[3]: port, proxyKeys[4]: true, proxyKeys[5]: false, proxyKeys[6]: "127.0.0.1", proxyKeys[7]: port, proxyKeys[8]: "127.0.0.1", proxyKeys[9]: port, proxyKeys[10]: "manual"}
}
func sessionAvailable() bool {
	u, err := domain.SessionUser()
	if err != nil || u.Uid == "0" {
		return false
	}
	uid := domain.Int(u.Uid)
	runtime := filepath.Join("/run/user", u.Uid)

	i, e := os.Lstat(runtime)
	if e != nil || !i.IsDir() || i.Mode().Perm() != 0700 {
		return false
	}
	if s, ok := i.Sys().(*syscall.Stat_t); !ok || s.Uid != uint32(uid) {
		return false
	}
	i, e = os.Lstat(filepath.Join(runtime, "bus"))
	if e != nil || i.Mode()&os.ModeSocket == 0 {
		return false
	}
	s, ok := i.Sys().(*syscall.Stat_t)
	return ok && s.Uid == uint32(uid)
}
func gquote(s string) string {
	return "'" + strings.NewReplacer("\\", "\\\\", "'", "\\'", "\n", "\\n", "\r", "\\r", "\t", "\\t").Replace(s) + "'"
}
func gformat(v any) string {
	switch x := v.(type) {
	case string:
		return gquote(x)
	case bool:
		return strconv.FormatBool(x)
	case []any:
		out := []string{}
		for _, s := range x {
			out = append(out, gquote(domain.Str(s)))
		}
		return "[" + strings.Join(out, ", ") + "]"
	default:
		return strconv.Itoa(domain.Int(v))
	}
}

var gquoted = regexp.MustCompile(`'(?:\\.|[^'\\])*'`)

func gunquote(s string) (string, error) {
	s = strings.TrimSpace(s)
	if len(s) < 2 {
		return "", errors.New("代理值格式无效")
	}
	if s[0] == '"' {
		return strconv.Unquote(s)
	}
	if s[0] != '\'' || s[len(s)-1] != '\'' {
		return "", errors.New("代理值格式无效")
	}
	s = strings.ReplaceAll(s[1:len(s)-1], `\'`, "'")
	s = strings.ReplaceAll(s, `\\`, `\`)
	return s, nil
}
func gparse(key, raw string) (any, error) {
	s := strings.TrimSpace(raw)
	for _, prefix := range []string{"@as ", "@s ", "uint32 "} {
		s = strings.TrimPrefix(s, prefix)
	}
	if strings.HasSuffix(key, "/port") {
		n, e := strconv.Atoi(s)
		if e != nil || n < 0 || n > 65535 {
			return nil, errors.New("代理端口格式无效")
		}
		return n, nil
	}
	if strings.HasSuffix(key, "/enabled") || strings.HasSuffix(key, "/use-authentication") || strings.HasSuffix(key, "/use-same-proxy") {
		if s != "true" && s != "false" {
			return nil, errors.New("代理开关格式无效")
		}
		return s == "true", nil
	}
	if strings.HasSuffix(key, "/ignore-hosts") {
		if !strings.HasPrefix(s, "[") || !strings.HasSuffix(s, "]") {
			return nil, errors.New("代理排除列表格式无效")
		}
		out := []any{}
		for _, v := range gquoted.FindAllString(s, -1) {
			v, e := gunquote(v)
			if e != nil {
				return nil, e
			}
			out = append(out, v)
		}
		if len(out) > 64 {
			return nil, errors.New("代理排除列表过大")
		}
		return out, nil
	}
	s, e := gunquote(s)
	if e != nil || len(s) > 4096 {
		return nil, errors.New("代理文本格式无效")
	}
	if strings.HasSuffix(key, "/mode") && s != "none" && s != "manual" && s != "auto" {
		return nil, errors.New("代理模式无效")
	}
	return s, nil
}
func (b *Backend) gsettings(ctx context.Context, verb, key string, value any) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	schema, field, ok := strings.Cut(key, "/")
	if !ok {
		return "", errors.New("代理项无效")
	}
	u, err := domain.SessionUser()
	if err != nil || u.Uid == "0" {
		return "", errors.New("桌面用户不可用")
	}
	runtime := filepath.Join("/run/user", u.Uid)
	args := []string{"-u", u.Username, "--", "/usr/bin/env", "-i", "HOME=" + u.HomeDir, "XDG_RUNTIME_DIR=" + runtime, "DBUS_SESSION_BUS_ADDRESS=unix:path=" + filepath.Join(runtime, "bus"), "PATH=/usr/bin:/bin", "LC_ALL=C.UTF-8", "/usr/bin/gsettings", verb, schema, field}
	if value != nil {
		args = append(args, gformat(value))
	}
	return b.run(ctx, "/usr/sbin/runuser", args...)
}
func (b *Backend) proxyValues(ctx context.Context) (domain.Object, error) {
	out := domain.Object{}
	for _, key := range proxyKeys {
		raw, e := b.gsettings(ctx, "get", key, nil)
		if e != nil {
			return nil, errors.New("无法访问当前桌面代理")
		}
		v, e := gparse(key, raw)
		if e != nil {
			return nil, e
		}
		out[key] = v
	}
	return out, nil
}
func proxyEqual(a, c domain.Object) bool {
	for _, k := range proxyKeys {
		if strings.HasSuffix(k, "/port") {
			if domain.Int(a[k]) != domain.Int(c[k]) {
				return false
			}
		} else if !reflect.DeepEqual(a[k], c[k]) {
			return false
		}
	}
	return true
}
func (b *Backend) proxyRecord() (domain.Object, error) {
	path := "/var/lib/mihomo-menu/system-proxy.json"
	if _, e := os.Lstat(path); os.IsNotExist(e) {
		return nil, nil
	}
	raw, e := domain.PrivateRead(path, 65536, true)
	if e != nil {
		return nil, e
	}
	var record domain.Object
	u, err := domain.SessionUser()
	if err != nil || json.Unmarshal(raw, &record) != nil || domain.Int(record["version"]) != 1 || record["user"] != u.Username || domain.Int(record["uid"]) != domain.Int(u.Uid) {
		return nil, errors.New("代理恢复记录格式无效")
	}
	original := domain.Obj(record["original"])
	if len(original) != len(proxyKeys) {
		return nil, errors.New("代理恢复记录不完整")
	}
	for _, k := range proxyKeys {
		v, ok := original[k]
		if !ok {
			return nil, errors.New("代理恢复记录缺项")
		}
		if _, e := gparse(k, gformat(v)); e != nil {
			return nil, e
		}
	}
	return original, nil
}
func (b *Backend) proxyStatus(ctx context.Context, port int) domain.Object {
	b.mu.Lock()
	if b.proxyCache != nil && time.Since(b.proxyAt) < 5*time.Second {
		v := domain.Clone(b.proxyCache)
		b.mu.Unlock()
		return v
	}
	b.mu.Unlock()
	record, re := b.proxyRecord()
	var managed any = record != nil
	if re != nil {
		managed = nil
	}
	out := domain.Object{"enabled": false, "available": false, "managed": managed, "port": port, "mode": "unknown"}
	if sessionAvailable() {
		values, e := b.proxyValues(ctx)
		if e == nil {
			out["enabled"] = proxyEqual(values, managedProxy(port))
			out["available"] = true
			out["mode"] = values[proxyBase+"/mode"]
		} else {
			out["message"] = b.Safe(e)
		}
	} else {
		out["message"] = "当前桌面会话不可用"
	}
	b.mu.Lock()
	b.proxyCache = domain.Clone(out)
	b.proxyAt = time.Now()
	b.mu.Unlock()
	return out
}
func (b *Backend) proxyApply(ctx context.Context, desired, before domain.Object) error {
	for _, key := range proxyKeys {
		if before != nil && reflect.DeepEqual(desired[key], before[key]) {
			continue
		}
		if _, e := b.gsettings(ctx, "set", key, desired[key]); e != nil {
			return e
		}
	}
	values, e := b.proxyValues(ctx)
	if e != nil || !proxyEqual(values, desired) {
		return errors.New("系统代理读回确认失败")
	}
	return nil
}
func (b *Backend) proxySet(ctx context.Context, enabled bool, port int) (domain.Object, error) {
	if !sessionAvailable() {
		return nil, errors.New("桌面会话尚未启动，系统代理不可用")
	}
	if e := domain.PrivateDir("/var/lib/mihomo-menu"); e != nil {
		return nil, e
	}
	unlock, e := domain.Lock("/var/lib/mihomo-menu/system-proxy.lock")
	if e != nil {
		return nil, e
	}
	defer unlock()
	before, e := b.proxyValues(ctx)
	if e != nil {
		return nil, e
	}
	original, e := b.proxyRecord()
	if e != nil {
		return nil, e
	}
	if !enabled && original == nil {
		return domain.Object{"message": "没有托管的代理需要恢复"}, nil
	}
	newRecord := enabled && original == nil
	path := "/var/lib/mihomo-menu/system-proxy.json"
	u, userErr := domain.SessionUser()
	if userErr != nil {
		return nil, userErr
	}
	if newRecord {
		original = before
		if e = domain.WriteJSON(path, domain.Object{"version": 1, "user": u.Username, "uid": domain.Int(u.Uid), "original": original}); e != nil {
			return nil, e
		}
	}
	desired := original
	if enabled {
		desired = managedProxy(port)
	}
	e = b.proxyApply(ctx, desired, before)
	if e == nil && !enabled {
		e = os.Remove(path)
	}
	if e != nil {
		rollback, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if e2 := b.proxyApply(rollback, before, nil); e2 != nil {
			return nil, errors.New("系统代理修改失败，恢复记录已保留；自动恢复未完成")
		}
		if newRecord {
			_ = os.Remove(path)
		}
		return nil, errors.New("系统代理修改失败，原设置已恢复")
	}
	b.invalidate()
	return domain.Object{"enabled": enabled, "available": true, "port": port, "message": fmt.Sprint("系统代理已", map[bool]string{true: "开启", false: "恢复原值"}[enabled])}, nil
}

var _ = filepath.Join
