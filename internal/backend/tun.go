package backend

import (
	"context"
	"encoding/json"
	"errors"
	"gopkg.in/yaml.v3"
	"math"
	"mihomo-tui/internal/domain"
	"os"
	"path/filepath"
	"strconv"
	"syscall"
	"time"
)

const tunDropin = "[Service]\nCapabilityBoundingSet=\nCapabilityBoundingSet=CAP_NET_ADMIN CAP_NET_RAW\nAmbientCapabilities=\nAmbientCapabilities=CAP_NET_ADMIN CAP_NET_RAW\nRestrictAddressFamilies=\nRestrictAddressFamilies=AF_INET AF_INET6 AF_UNIX AF_NETLINK\n"

var tunExcludes = []string{"10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16", "127.0.0.0/8", "169.254.0.0/16", "::1/128", "fc00::/7", "fe80::/10"}

func tunDNS() domain.Object {
	return domain.Object{"enable": true, "listen": "127.0.0.1:1053", "ipv6": false, "enhanced-mode": "redir-host", "default-nameserver": []string{"223.5.5.5", "119.29.29.29"}, "nameserver": []string{"https://dns.alidns.com/dns-query", "https://doh.pub/dns-query"}, "proxy-server-nameserver": []string{"https://dns.alidns.com/dns-query", "https://doh.pub/dns-query"}}
}
func (b *Backend) tunRoot() error {
	uid := 0
	if b.opts.TunExpectedUID != nil {
		uid = *b.opts.TunExpectedUID
	}
	if os.Geteuid() != uid {
		return errors.New("TUN设置需要管理员权限")
	}
	return nil
}
func (b *Backend) tunPath(name string) string { return filepath.Join(b.opts.TunStateDir, name) }
func (b *Backend) tunState(name string) (domain.Object, error) {
	path := b.tunPath(name)
	if _, e := os.Lstat(path); os.IsNotExist(e) {
		return nil, nil
	}
	raw, e := domain.PrivateRead(path, 4*1024*1024, true)
	if e != nil {
		return nil, e
	}
	var s domain.Object
	if json.Unmarshal(raw, &s) != nil || domain.Int(s["version"]) != 1 || domain.Num(s["expires"]) <= 0 || len(domain.Obj(s["config"])) == 0 {
		return nil, errors.New("TUN恢复状态格式无效")
	}
	for _, key := range []string{"config", "dropin"} {
		if m := domain.Obj(s[key]); len(m) > 0 {
			uid := domain.Int(m["uid"])
			expected := 0
			if b.opts.TunExpectedUID != nil {
				expected = *b.opts.TunExpectedUID
			}
			if uid != expected || domain.Int(m["mode"])&022 != 0 {
				return nil, errors.New("TUN恢复文件元数据无效")
			}
		}
	}
	return s, nil
}
func (b *Backend) tunEnabled(ctx context.Context) (bool, error) {
	var cfg domain.Object
	reported := false
	if b.local != nil && b.local.Request(ctx, "GET", "/configs", nil, &cfg) == nil {
		reported = domain.Bool(domain.Obj(cfg["tun"])["enable"])
	} else {
		_, cfg, _, e := b.readConfig()
		if e != nil {
			return false, e
		}
		reported = domain.Bool(domain.Obj(cfg["tun"])["enable"])
	}
	_, e := os.Lstat(filepath.Join(b.opts.TunInterfaceDir, "mihomo-tun"))
	present := e == nil
	if reported != present {
		return false, errors.New("TUN配置与虚拟网卡状态不一致，请检查服务")
	}
	return reported, nil
}
func (b *Backend) TunStatus(ctx context.Context) (domain.Object, error) {
	pending, e := b.tunState("pending.json")
	if e != nil {
		return nil, e
	}
	if _, e = b.tunState("confirmed.json"); e != nil {
		return nil, e
	}
	enabled, e := b.tunEnabled(ctx)
	if e != nil {
		return nil, e
	}
	remaining := 0
	if pending != nil {
		remaining = int(math.Max(0, math.Ceil(domain.Num(pending["expires"])-float64(time.Now().UnixNano())/1e9)))
	}
	_, device := os.Stat(b.opts.TunDevice)
	_, core := os.Stat(b.opts.CoreBinary)
	_, helper := os.Stat(b.opts.RollbackProgram)
	return domain.Object{"enabled": enabled, "pending": pending != nil, "remaining": remaining, "available": b.tunRoot() == nil && device == nil && core == nil && helper == nil}, nil
}
func tunMetadata(path string) domain.Object {
	i, e := os.Lstat(path)
	if e != nil {
		return nil
	}
	s, ok := i.Sys().(*syscall.Stat_t)
	if !ok {
		return nil
	}
	return domain.Object{"uid": s.Uid, "gid": s.Gid, "mode": int(i.Mode().Perm())}
}
func (b *Backend) tunWrite(path string, raw []byte, metadata domain.Object) error {
	mode := os.FileMode(0600)
	if metadata != nil {
		mode = os.FileMode(domain.Int(metadata["mode"]))
	}
	if e := domain.AtomicWrite(path, raw, mode); e != nil {
		return e
	}
	if metadata != nil && os.Geteuid() == 0 {
		return os.Chown(path, domain.Int(metadata["uid"]), domain.Int(metadata["gid"]))
	}
	return nil
}
func (b *Backend) tunDropinWrite(raw []byte, metadata domain.Object) error {
	if raw == nil {
		if _, e := os.Lstat(b.opts.DropIn); os.IsNotExist(e) {
			return nil
		}
		if _, e := domain.PrivateRead(b.opts.DropIn, 4*1024*1024, false); e != nil {
			return e
		}
		return os.Remove(b.opts.DropIn)
	}
	dir := filepath.Dir(b.opts.DropIn)
	if e := os.MkdirAll(dir, 0755); e != nil {
		return e
	}
	i, e := os.Lstat(dir)
	if e != nil || !i.IsDir() || i.Mode()&022 != 0 {
		return errors.New("服务权限目录不安全")
	}
	if metadata == nil {
		metadata = domain.Object{"uid": os.Geteuid(), "gid": os.Getegid(), "mode": 0755}
	}
	return b.tunWrite(b.opts.DropIn, raw, metadata)
}
func (b *Backend) tunWait(ctx context.Context, enabled bool) error {
	deadline := time.NewTimer(15 * time.Second)
	defer deadline.Stop()
	tick := time.NewTicker(200 * time.Millisecond)
	defer tick.Stop()
	for {
		if got, e := b.tunEnabled(ctx); e == nil && got == enabled {
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-deadline.C:
			return errors.New("虚拟网卡未达到预期状态")
		case <-tick.C:
		}
	}
}
func (b *Backend) tunCancelTimer(ctx context.Context) {
	_, _ = b.run(ctx, "systemctl", "stop", "mihomo-tun-rollback.timer")
}
func (b *Backend) tunClear() error {
	for _, name := range []string{"pending.json", "confirmed.json", "original-config.yaml", "original-dropin"} {
		if e := os.Remove(b.tunPath(name)); e != nil && !os.IsNotExist(e) {
			return errors.New("TUN恢复记录清理失败")
		}
	}
	return nil
}
func (b *Backend) tunRestoreDropin(state domain.Object) error {
	meta := domain.Obj(state["dropin"])
	if len(meta) == 0 {
		return b.tunDropinWrite(nil, nil)
	}
	raw, e := domain.PrivateRead(b.tunPath("original-dropin"), 4*1024*1024, true)
	if e != nil {
		return e
	}
	return b.tunDropinWrite(raw, meta)
}
func (b *Backend) tunRestorePending(ctx context.Context, state domain.Object) (domain.Object, error) {
	raw, e := domain.PrivateRead(b.tunPath("original-config.yaml"), 4*1024*1024, true)
	if e != nil {
		return nil, e
	}
	if e = b.tunWrite(b.opts.ConfigFile, raw, domain.Obj(state["config"])); e != nil {
		return nil, e
	}
	if e = b.tunRestoreDropin(state); e != nil {
		return nil, e
	}
	if _, e = b.run(ctx, "systemctl", "daemon-reload"); e != nil {
		return nil, errors.New("服务权限恢复失败，自动回退会重试")
	}
	if _, e = b.run(ctx, "systemctl", "restart", "mihomo.service"); e != nil {
		return nil, errors.New("核心恢复失败，回退记录已保留")
	}
	if e = b.tunWait(ctx, false); e != nil {
		return nil, e
	}
	if e = b.tunClear(); e != nil {
		return nil, e
	}
	b.tunCancelTimer(ctx)
	b.invalidate()
	return b.TunStatus(ctx)
}
func (b *Backend) TunPrepare(ctx context.Context) (domain.Object, error) {
	if e := b.tunRoot(); e != nil {
		return nil, e
	}
	s, e := b.tunState("pending.json")
	if e != nil {
		return nil, e
	}
	if s == nil {
		return b.TunStatus(ctx)
	}
	if domain.Num(s["expires"]) <= float64(time.Now().Unix()) {
		return nil, errors.New("TUN确认窗口已过期")
	}
	if e = b.tunDropinWrite([]byte(tunDropin), nil); e != nil {
		return nil, e
	}
	if _, e = b.run(ctx, "systemctl", "daemon-reload"); e != nil {
		return nil, e
	}
	return domain.Object{"pending": true}, nil
}
func (b *Backend) TunSet(ctx context.Context, enabled bool) (domain.Object, error) {
	if e := b.NeedLocal(); e != nil {
		return nil, e
	}
	if e := b.tunRoot(); e != nil {
		return nil, e
	}
	unlock, e := domain.Lock(b.opts.LockFile)
	if e != nil {
		return nil, e
	}
	defer unlock()
	s, e := b.tunState("pending.json")
	if e != nil {
		return nil, e
	}
	if !enabled {
		if s != nil {
			return b.tunRestorePending(ctx, s)
		}
		confirmed, e := b.tunState("confirmed.json")
		if e != nil {
			return nil, e
		}
		return b.tunDisable(ctx, confirmed)
	}
	status, e := b.TunStatus(ctx)
	if e != nil {
		return nil, e
	}
	if domain.Bool(status["pending"]) || domain.Bool(status["enabled"]) {
		return status, nil
	}
	if !domain.Bool(status["available"]) {
		return nil, errors.New("TUN设备或独立回退工具尚未准备好")
	}
	original, doc, _, e := b.readConfig()
	if e != nil {
		return nil, e
	}
	if e = domain.PrivateDir(filepath.Dir(b.opts.TunStateDir)); e != nil {
		return nil, e
	}
	if e = domain.PrivateDir(b.opts.TunStateDir); e != nil {
		return nil, e
	}
	var dropRaw []byte
	dropMeta := tunMetadata(b.opts.DropIn)
	if dropMeta != nil {
		dropRaw, e = domain.PrivateRead(b.opts.DropIn, 4*1024*1024, false)
		if e != nil {
			return nil, e
		}
	}
	tun := domain.Obj(doc["tun"])
	existing := tun["route-exclude-address"]
	list := []string{}
	seen := map[string]bool{}
	switch a := existing.(type) {
	case nil:
	case []any:
		for _, v := range a {
			s, ok := v.(string)
			if !ok {
				return nil, errors.New("原TUN排除网段格式无效")
			}
			list = append(list, s)
			seen[s] = true
		}
	case []string:
		list = a
		for _, s := range a {
			seen[s] = true
		}
	default:
		return nil, errors.New("原TUN排除网段格式无效")
	}
	for _, s := range tunExcludes {
		if !seen[s] {
			list = append(list, s)
		}
	}
	tun["enable"] = true
	tun["stack"] = "system"
	tun["device"] = "mihomo-tun"
	tun["auto-route"] = true
	tun["auto-detect-interface"] = true
	tun["strict-route"] = false
	tun["route-exclude-address"] = list
	addedDNS := doc["dns"] == nil
	if addedDNS {
		doc["dns"] = tunDNS()
	}
	if domain.Bool(domain.Obj(doc["dns"])["enable"]) {
		tun["dns-hijack"] = []string{"any:53", "tcp://any:53"}
	}
	doc["tun"] = tun
	raw, e := yaml.Marshal(doc)
	if e != nil {
		return nil, e
	}
	if e = b.validateConfig(ctx, raw); e != nil {
		return nil, e
	}
	if e = domain.AtomicWrite(b.tunPath("original-config.yaml"), original, 0600); e != nil {
		return nil, e
	}
	if dropRaw != nil {
		if e = domain.AtomicWrite(b.tunPath("original-dropin"), dropRaw, 0600); e != nil {
			return nil, e
		}
	}
	state := domain.Object{"version": 1, "expires": float64(time.Now().UnixNano())/1e9 + 90, "config": tunMetadata(b.opts.ConfigFile), "dropin": dropMeta, "added_dns": addedDNS}
	if e = domain.WriteJSON(b.tunPath("pending.json"), state); e != nil {
		return nil, e
	}
	if _, e = b.run(ctx, "systemd-run", "--quiet", "--collect", "--unit=mihomo-tun-rollback", "--uid=root", "--on-active=90s", "--timer-property=AccuracySec=1s", "--property=Restart=on-failure", "--property=RestartSec=2s", b.opts.RollbackProgram, "tun", "rollback", "--pending-only"); e != nil {
		_ = b.tunClear()
		return nil, errors.New("独立自动回退任务安排失败，未开启TUN")
	}
	applied := true
	if e = b.tunDropinWrite([]byte(tunDropin), nil); e == nil {
		_, e = b.run(ctx, "systemctl", "daemon-reload")
	}
	if e == nil {
		e = b.tunWrite(b.opts.ConfigFile, raw, domain.Obj(state["config"]))
	}
	if e == nil {
		_, e = b.run(ctx, "systemctl", "restart", "mihomo.service")
	}
	if e == nil {
		e = b.tunWait(ctx, true)
	}
	if e != nil {
		rollback, cancel := context.WithTimeout(context.Background(), 40*time.Second)
		defer cancel()
		if applied {
			if _, re := b.tunRestorePending(rollback, state); re != nil {
				return nil, errors.New("TUN应用失败，独立自动回退仍将重试")
			}
		} else {
			b.tunCancelTimer(rollback)
			_ = b.tunClear()
		}
		return nil, errors.New("TUN未开启，之前配置已恢复")
	}
	b.invalidate()
	return b.TunStatus(ctx)
}
func (b *Backend) TunConfirm(ctx context.Context) (domain.Object, error) {
	if e := b.tunRoot(); e != nil {
		return nil, e
	}
	unlock, e := domain.Lock(b.opts.LockFile)
	if e != nil {
		return nil, e
	}
	defer unlock()
	s, e := b.tunState("pending.json")
	if e != nil {
		return nil, e
	}
	if s == nil {
		return b.TunStatus(ctx)
	}
	enabled, e := b.tunEnabled(ctx)
	if e != nil || !enabled || domain.Num(s["expires"]) <= float64(time.Now().UnixNano())/1e9 {
		_, re := b.tunRestorePending(context.Background(), s)
		if re != nil {
			return nil, re
		}
		return nil, errors.New("确认窗口已过期或状态无效，TUN已恢复")
	}
	if e = os.Rename(b.tunPath("pending.json"), b.tunPath("confirmed.json")); e != nil {
		return nil, errors.New("确认保存失败，独立回退仍有效")
	}
	dir, e := os.Open(b.opts.TunStateDir)
	if e != nil {
		return nil, e
	}
	e = dir.Sync()
	_ = dir.Close()
	if e != nil {
		return nil, errors.New("TUN确认同步失败，请检查恢复记录")
	}
	b.tunCancelTimer(ctx)
	return b.TunStatus(ctx)
}
func (b *Backend) TunRollback(ctx context.Context, pendingOnly bool) (domain.Object, error) {
	if e := b.tunRoot(); e != nil {
		return nil, e
	}
	unlock, e := domain.Lock(b.opts.LockFile)
	if e != nil {
		return nil, e
	}
	defer unlock()
	s, e := b.tunState("pending.json")
	if e != nil {
		return nil, e
	}
	if s != nil {
		return b.tunRestorePending(ctx, s)
	}
	if !pendingOnly {
		if s, e = b.tunState("confirmed.json"); e != nil {
			return nil, e
		}
		return b.tunDisable(ctx, s)
	}
	return b.TunStatus(ctx)
}
func (b *Backend) tunDisable(ctx context.Context, state domain.Object) (domain.Object, error) {
	original, doc, mode, e := b.readConfig()
	if e != nil {
		return nil, e
	}
	previousDropMeta := tunMetadata(b.opts.DropIn)
	var previousDrop []byte
	if previousDropMeta != nil {
		previousDrop, e = domain.PrivateRead(b.opts.DropIn, 4*1024*1024, false)
		if e != nil {
			return nil, e
		}
	}
	if state != nil {
		old, e := domain.PrivateRead(b.tunPath("original-config.yaml"), 4*1024*1024, true)
		if e != nil {
			return nil, e
		}
		var baseline domain.Object
		if yaml.Unmarshal(old, &baseline) != nil {
			return nil, errors.New("原始TUN配置损坏")
		}
		if v, ok := baseline["tun"]; ok {
			doc["tun"] = v
		} else {
			delete(doc, "tun")
		}
		if domain.Bool(state["added_dns"]) {
			a, _ := yaml.Marshal(doc["dns"])
			c, _ := yaml.Marshal(tunDNS())
			if string(a) == string(c) {
				delete(doc, "dns")
			}
		}
	} else {
		tun := domain.Obj(doc["tun"])
		tun["enable"] = false
		doc["tun"] = tun
	}
	raw, e := yaml.Marshal(doc)
	if e != nil {
		return nil, e
	}
	if e = b.validateConfig(ctx, raw); e != nil {
		return nil, e
	}
	if e = domain.AtomicWrite(b.opts.ConfigFile, raw, mode); e != nil {
		return nil, e
	}
	if state != nil {
		e = b.tunRestoreDropin(state)
	}
	if e == nil {
		_, e = b.run(ctx, "systemctl", "daemon-reload")
	}
	if e == nil {
		_, e = b.run(ctx, "systemctl", "restart", "mihomo.service")
	}
	if e == nil {
		e = b.tunWait(ctx, false)
	}
	if e != nil {
		rollback, cancel := context.WithTimeout(context.Background(), 40*time.Second)
		defer cancel()
		disk := domain.AtomicWrite(b.opts.ConfigFile, original, mode)
		drop := b.tunDropinWrite(previousDrop, previousDropMeta)
		_, reload := b.run(rollback, "systemctl", "daemon-reload")
		_, restart := b.run(rollback, "systemctl", "restart", "mihomo.service")
		if disk != nil || drop != nil || reload != nil || restart != nil {
			return nil, errors.New("TUN关闭失败，恢复未完成，原记录已保留")
		}
		return nil, errors.New("TUN关闭失败，已恢复之前配置")
	}
	if e = b.tunClear(); e != nil {
		return nil, e
	}
	b.tunCancelTimer(ctx)
	b.invalidate()
	return b.TunStatus(ctx)
}

var _ = strconv.Itoa
