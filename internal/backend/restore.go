package backend

import (
	"context"
	"errors"
	"mihomo-tui/internal/domain"
	"time"
)

func (b *Backend) restoreBackup(ctx context.Context, p domain.Object) (result domain.Object, err error) {
	if e := b.NeedLocal(); e != nil {
		return nil, e
	}
	if e := b.networkOff(ctx); e != nil {
		return nil, e
	}
	includeSettings := p["include_settings"] != false
	includeStats := domain.Bool(p["include_stats"])
	before, e := b.settings(true)
	if e != nil {
		return nil, e
	}
	enabled := b.core(ctx)["enabled"]
	fallback, e := b.manager.Perform(ctx, "backup.create", domain.Object{"include_stats": includeStats})
	if e != nil {
		return nil, e
	}
	collectorRunning := false
	if includeStats {
		_, e = b.run(ctx, "systemctl", "is-active", "mihomo-tui-collector.service")
		collectorRunning = e == nil
		if collectorRunning {
			if _, e = b.run(ctx, "systemctl", "stop", "mihomo-tui-collector.service"); e != nil {
				return nil, errors.New("采集器未停止，尚未恢复统计")
			}
			defer func() {
				restartCtx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
				defer cancel()
				if _, e := b.run(restartCtx, "systemctl", "start", "mihomo-tui-collector.service"); e != nil {
					result = nil
					err = errors.New("恢复结束后采集器启动失败，请检查服务")
				}
			}()
		}
		if b.stats != nil {
			_ = b.stats.Close()
			b.stats = nil
		}
	}
	result, err = b.manager.Perform(ctx, "backup.restore", p)
	apply := func(c context.Context, config domain.Object) error {
		if !includeSettings {
			return nil
		}
		if enabled != nil && config["core_autostart"] != enabled {
			verb := "disable"
			if domain.Bool(config["core_autostart"]) {
				verb = "enable"
			}
			if _, e := b.run(c, "systemctl", verb, "mihomo.service"); e != nil {
				return e
			}
			b.invalidate()
			if b.core(c)["enabled"] != domain.Bool(config["core_autostart"]) {
				return errors.New("开机启动未能读回确认")
			}
		}
		if config["stats_timezone"] != before["stats_timezone"] && !collectorRunning {
			if _, e := b.run(c, "systemctl", "try-restart", "mihomo-tui-collector.service"); e != nil {
				return e
			}
		}
		return nil
	}
	if err == nil {
		after, e := b.settings(true)
		err = e
		if err == nil {
			err = apply(ctx, after)
		}
	}
	if err != nil {
		rollback, cancel := context.WithTimeout(context.Background(), 60*time.Second)
		defer cancel()
		p = domain.Clone(p)
		p["path"] = fallback["path"]
		if _, e = b.manager.Perform(rollback, "backup.restore", p); e != nil {
			return nil, errors.New("备份恢复失败，恢复之前内容未完成，请查看事务记录")
		}
		if includeSettings && enabled != nil {
			verb := "disable"
			if domain.Bool(enabled) {
				verb = "enable"
			}
			if _, e = b.run(rollback, "systemctl", verb, "mihomo.service"); e != nil {
				return nil, errors.New("备份恢复失败，核心开机启动恢复未完成")
			}
		}
		if includeSettings && !collectorRunning {
			if _, e = b.run(rollback, "systemctl", "try-restart", "mihomo-tui-collector.service"); e != nil {
				return nil, errors.New("备份恢复失败，采集器恢复未完成")
			}
		}
		_ = b.configureAPI()
		return nil, errors.New("备份恢复失败，之前配置和设置已恢复")
	}
	if e = b.configureAPI(); e != nil {
		return nil, e
	}
	if b.stats != nil {
		_ = b.stats.Close()
		b.stats = nil
	}
	return result, nil
}
