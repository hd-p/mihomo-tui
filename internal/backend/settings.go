package backend

import (
	"encoding/json"
	"errors"
	"math"
	"mihomo-tui/internal/domain"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"time"
)

func defaults() domain.Object {
	zone := "local"
	if b, e := os.ReadFile("/etc/timezone"); e == nil {
		if z, e := time.LoadLocation(stringTrim(string(b))); e == nil {
			zone = z.String()
		}
	}
	return domain.Object{"language": "zh", "theme": "dark", "color_mode": "auto", "glyph_mode": "unicode", "accent": "#ff504e", "refresh_seconds": 1, "test_url": "https://www.gstatic.com/generate_204", "test_timeout_ms": 5000, "test_concurrency": 4, "auto_update_seconds": 0, "retry_seconds": 300, "stats_sample_seconds": 1, "stats_minute_days": 90, "stats_daily_days": 365, "stats_timezone": zone, "log_follow": true, "show_trend": true, "core_autostart": true, "control_url": "http://127.0.0.1:9090", "control_token": ""}
}
func (b *Backend) settings(secrets bool) (domain.Object, error) {
	out := defaults()
	data, e := domain.PrivateRead(filepath.Join(b.opts.StateDir, "settings.json"), 128*1024, true)
	if e != nil {
		if _, stat := os.Lstat(filepath.Join(b.opts.StateDir, "settings.json")); !os.IsNotExist(stat) {
			return nil, e
		}
	} else {
		var saved domain.Object
		if json.Unmarshal(data, &saved) != nil {
			return nil, errors.New("设置文件格式无效")
		}
		for k, v := range saved {
			if e = validateSetting(k, v); e != nil {
				return nil, e
			}
			out[k] = v
		}
	}
	if !secrets {
		if domain.Str(out["control_token"]) != "" {
			out["control_token"] = "********"
		}
	}
	return out, nil
}
func validateSetting(key string, v any) error {
	d := defaults()
	if _, ok := d[key]; !ok {
		return errors.New("设置项不存在")
	}
	enums := map[string][]string{"language": {"zh", "en"}, "theme": {"auto", "dark", "light"}, "color_mode": {"auto", "256", "8", "none"}, "glyph_mode": {"unicode", "ascii"}}
	if a, ok := enums[key]; ok {
		for _, s := range a {
			if v == s {
				return nil
			}
		}
		return errors.New("设置选项无效")
	}
	bounds := map[string][2]float64{"refresh_seconds": {.2, 60}, "stats_sample_seconds": {.5, 60}, "test_timeout_ms": {100, 60000}, "test_concurrency": {1, 32}, "auto_update_seconds": {0, 2592000}, "retry_seconds": {10, 86400}, "stats_minute_days": {1, 3650}, "stats_daily_days": {1, 36500}}
	if r, ok := bounds[key]; ok {
		switch v.(type) {
		case int, int64, int32, float64, float32, json.Number:
		default:
			return errors.New("数值设置格式无效")
		}
		if _, ok := v.(bool); ok {
			return errors.New("数值设置无效")
		}
		n := domain.Num(v)
		if n < r[0] || n > r[1] || math.IsNaN(n) || math.IsInf(n, 0) {
			return errors.New("数值设置超出范围")
		}
		if key != "refresh_seconds" && key != "stats_sample_seconds" && math.Trunc(n) != n {
			return errors.New("设置须为整数")
		}
		if key == "auto_update_seconds" && n > 0 && n < 60 {
			return errors.New("自动更新至少60秒")
		}
		return nil
	}
	if key == "log_follow" || key == "show_trend" || key == "core_autostart" {
		if _, ok := v.(bool); !ok {
			return errors.New("开关设置无效")
		}
		return nil
	}
	s, ok := v.(string)
	if !ok {
		return errors.New("设置值须为文本")
	}
	switch key {
	case "control_url", "test_url":
		u, e := url.Parse(s)
		if e != nil || u.Host == "" || u.User != nil || u.Fragment != "" || (u.Scheme != "http" && u.Scheme != "https") || key == "control_url" && u.RawQuery != "" {
			return errors.New("接口地址无效")
		}
		if key == "control_url" && u.Scheme == "http" && u.Hostname() != "localhost" && u.Hostname() != "127.0.0.1" && u.Hostname() != "::1" {
			return errors.New("远程控制接口必须使用HTTPS")
		}
	case "control_token":
		if len(s) > 4096 || regexp.MustCompile(`[\x00-\x20\x7f]`).MatchString(s) {
			if s != "" {
				return errors.New("认证格式无效")
			}
		}
	case "stats_timezone":
		if s != "local" {
			if _, e := time.LoadLocation(s); e != nil {
				return errors.New("统计时区无效")
			}
		}
	case "accent":
		if s == "blue" || s == "green" || s == "amber" || s == "violet" {
			return nil
		}
		if !regexp.MustCompile(`^#[0-9a-fA-F]{6}$`).MatchString(s) {
			return errors.New("颜色须为#RRGGBB")
		}
	}
	return nil
}
func (b *Backend) setSetting(key string, v any) error {
	if e := validateSetting(key, v); e != nil {
		return e
	}
	unlock, e := domain.Lock(filepath.Join(b.opts.StateDir, "settings.lock"))
	if e != nil {
		return e
	}
	defer unlock()
	cfg, e := b.settings(true)
	if e != nil {
		return e
	}
	cfg[key] = v
	return domain.WriteJSON(filepath.Join(b.opts.StateDir, "settings.json"), cfg)
}
