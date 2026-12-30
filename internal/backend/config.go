package backend

import (
	"context"
	"errors"
	"fmt"
	"gopkg.in/yaml.v3"
	"mihomo-tui/internal/domain"
	"os"
	"path/filepath"
	"strings"
	"time"
)

func (b *Backend) readConfig() ([]byte, domain.Object, os.FileMode, error) {
	raw, e := domain.PrivateRead(b.opts.ConfigFile, 10*1024*1024, false)
	if e != nil {
		return nil, nil, 0, e
	}
	var doc domain.Object
	if e = yaml.Unmarshal(raw, &doc); e != nil || doc == nil {
		return nil, nil, 0, errors.New("当前配置YAML无效")
	}
	info, e := os.Lstat(b.opts.ConfigFile)
	if e != nil {
		return nil, nil, 0, e
	}
	return raw, doc, info.Mode().Perm(), nil
}
func (b *Backend) validateConfig(ctx context.Context, raw []byte) error {
	f, e := os.CreateTemp(filepath.Dir(b.opts.ConfigFile), ".mihomo-go-check-")
	if e != nil {
		return errors.New("无法创建候选配置")
	}
	name := f.Name()
	defer os.Remove(name)
	defer f.Close()
	if e = f.Chmod(0600); e != nil {
		return e
	}
	if _, e = f.Write(raw); e != nil {
		return e
	}
	if e = f.Close(); e != nil {
		return e
	}
	if _, e = b.run(ctx, b.opts.CoreBinary, "-t", "-d", "/var/lib/mihomo", "-f", name); e != nil {
		return errors.New("候选配置校验失败，当前配置未改变")
	}
	return nil
}
func same(a, c any) bool {
	switch v := a.(type) {
	case bool:
		return v == domain.Bool(c)
	case string:
		return v == domain.Str(c)
	default:
		return domain.Num(a) == domain.Num(c)
	}
}
func (b *Backend) verifyChanges(ctx context.Context, expected domain.Object) error {
	var config domain.Object
	if e := b.local.Request(ctx, "GET", "/configs", nil, &config); e != nil {
		return e
	}
	for key, v := range expected {
		if !same(v, config[key]) {
			return fmt.Errorf("%s 未能读回确认", key)
		}
	}
	return nil
}
func (b *Backend) configChange(ctx context.Context, changes domain.Object) error {
	if e := b.NeedLocal(); e != nil {
		return e
	}
	tun, e := b.TunStatus(ctx)
	if e != nil || tun["pending"] != false {
		return errors.New("请先确认或恢复TUN，再修改配置")
	}
	unlock, e := domain.Lock(b.opts.LockFile)
	if e != nil {
		return e
	}
	defer unlock()
	original, doc, mode, e := b.readConfig()
	if e != nil {
		return e
	}
	before := domain.Object{}
	for key, v := range changes {
		before[key] = doc[key]
		doc[key] = v
	}
	raw, e := yaml.Marshal(doc)
	if e != nil {
		return errors.New("候选配置格式无效")
	}
	if e = b.validateConfig(ctx, raw); e != nil {
		return e
	}
	if e = domain.AtomicWrite(b.opts.ConfigFile, raw, mode); e != nil {
		return e
	}
	e = b.local.Request(ctx, "PATCH", "/configs", changes, nil)
	if e == nil {
		e = b.verifyChanges(ctx, changes)
	}
	if e != nil {
		rollback, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		disk := domain.AtomicWrite(b.opts.ConfigFile, original, mode)
		api := b.local.Request(rollback, "PATCH", "/configs", before, nil)
		verify := b.verifyChanges(rollback, before)
		if disk != nil || api != nil || verify != nil {
			return errors.New("配置修改失败，恢复未完成；请查看当前状态")
		}
		return errors.New("配置修改失败，已恢复之前的配置")
	}
	b.invalidate()
	return nil
}
func (b *Backend) currentPort(ctx context.Context) (int, error) {
	var c domain.Object
	if e := b.local.Request(ctx, "GET", "/configs", nil, &c); e != nil {
		return 0, e
	}
	port := domain.Int(c["mixed-port"])
	if port < 1 || port > 65535 {
		return 0, errors.New("核心混合端口无效")
	}
	return port, nil
}
func (b *Backend) networkOff(ctx context.Context) error {
	s, e := b.TunStatus(ctx)
	if e != nil || s["pending"] == nil {
		return errors.New("TUN恢复状态未确认，不能修改配置")
	}
	if domain.Bool(s["enabled"]) || domain.Bool(s["pending"]) {
		return errors.New("请先关闭或恢复TUN")
	}
	return nil
}
func (b *Backend) bootstrap(ctx context.Context) error { return b.manager.Bootstrap(ctx) }
func splitFields(s string) map[string]string {
	out := map[string]string{}
	for _, line := range strings.Split(s, "\n") {
		k, v, ok := strings.Cut(line, "=")
		if ok {
			out[k] = v
		}
	}
	return out
}
