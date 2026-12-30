package backend

import (
	"context"
	"errors"
	"fmt"
	"mihomo-tui/internal/domain"
	"os"
	"path/filepath"
	"time"
)

// Collect uses the same native binary for independent, persistent sampling.
func (b *Backend) Collect(ctx context.Context, once bool) error {
	// Historical sampling stays local even when the interactive controller is remote.
	if b.api != b.local {
		b.api.Close()
		b.api = b.local
	}
	unlock, e := domain.Lock(filepath.Join(b.opts.StateDir, "collector.lock"))
	if e != nil {
		return e
	}
	defer unlock()
	store, e := b.traffic()
	if e != nil {
		return e
	}
	var gapStart time.Time
	reason := ""
	metadata, e := store.Metadata()
	if e != nil {
		return e
	}
	if last := domain.Num(metadata["last_sample"]); last > 0 {
		gapStart = time.Unix(0, int64(last*1e9))
		reason = "采集器重启，缺失期间不补算"
	}
	lastPrune := time.Time{}
	scheduled := map[string]time.Time{}
	for {
		if ctx.Err() != nil {
			_ = store.SetStatus("stopped", "采集器已停止", time.Now())
			return nil
		}
		now := time.Now()
		cfg, e := b.settings(false)
		if e != nil {
			return e
		}
		interval := domain.Num(cfg["stats_sample_seconds"])
		if interval < .5 || interval > 60 {
			return errors.New("采样间隔无效")
		}
		if e = store.SetSampleInterval(interval); e != nil {
			return e
		}
		identity := b.CoreID(ctx)
		var connections domain.Object
		if identity == "" {
			reason = "核心已停止，等待启动"
			e = errors.New(reason)
		} else {
			requestCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
			e = b.local.Request(requestCtx, "GET", "/connections", nil, &connections)
			cancel()
		}
		if e == nil {
			if !gapStart.IsZero() {
				if e = store.Gap(gapStart, now, reason); e != nil {
					return e
				}
				gapStart = time.Time{}
			}
			e = store.Sample(ctx, now, identity, connections)
		}
		if e != nil {
			if ctx.Err() != nil {
				return nil
			}
			if gapStart.IsZero() {
				gapStart = now
				reason = b.Safe(e)
			}
			kind := "unreachable"
			var ae *APIError
			if errors.As(e, &ae) {
				kind = ae.Kind
			}
			if identity == "" {
				kind = "service_stopped"
			}
			if e = store.SetStatus(kind, reason, now); e != nil {
				return e
			}
		}
		if once {
			return nil
		}
		if now.Sub(lastPrune) >= time.Hour {
			if e = store.Prune(domain.Int(cfg["stats_minute_days"]), domain.Int(cfg["stats_daily_days"]), now); e != nil {
				return e
			}
			lastPrune = now
		}
		rows, e := b.manager.List()
		if e == nil {
			for _, row := range rows {
				if ctx.Err() != nil {
					return nil
				}
				if domain.Str(row["url_masked"]) == "" {
					continue
				}
				id := domain.Str(row["id"])
				seconds := domain.Int(row["interval_seconds"])
				if seconds == 0 {
					seconds = domain.Int(cfg["auto_update_seconds"])
				}
				if seconds <= 0 {
					continue
				}
				due := scheduled[id]
				if due.IsZero() {
					at, _ := time.Parse(time.RFC3339, domain.Str(row["updated_at"]))
					due = at.Add(time.Duration(seconds) * time.Second)
				}
				if now.Before(due) {
					continue
				}
				start := time.Now()
				_, e = b.manager.Perform(ctx, "profile.update", domain.Object{"id": id})
				delay := seconds
				if e != nil {
					delay = domain.Int(cfg["retry_seconds"])
					if delay < 10 {
						delay = 300
					}
					b.log("warning", "定时更新失败，稍后重试")
				}
				scheduled[id] = time.Now().Add(time.Duration(delay) * time.Second)
				if time.Since(start) > time.Duration(interval*1e9)*3 {
					gapStart = start
					reason = "维护操作造成采样中断"
				}
			}
		}
		wait := time.NewTimer(time.Duration(interval * float64(time.Second)))
		select {
		case <-ctx.Done():
			wait.Stop()
			return nil
		case <-wait.C:
		}
	}
}
func (b *Backend) Bootstrap(ctx context.Context) error { return b.bootstrap(ctx) }
func (b *Backend) RawSettings() (domain.Object, error) { return b.settings(false) }
func (b *Backend) StageReport(ctx context.Context) (domain.Object, error) {
	snapshot, e := b.Snapshot(ctx, 0, nil)
	if e != nil {
		return nil, e
	}
	data, e := os.ReadFile(b.opts.ConfigFile)
	if e != nil {
		return nil, e
	}
	_ = data
	return domain.Object{"version": domain.Version, "snapshot": snapshot, "core_id": b.CoreID(ctx)}, nil
}

var _ = fmt.Sprint
