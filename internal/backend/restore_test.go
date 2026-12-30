package backend

import (
	"context"
	"errors"
	"mihomo-tui/internal/domain"
	"strings"
	"testing"
)

func TestRestoreServiceFailureRestoresPreviousSettings(t *testing.T) {
	b, _ := testBackend(t)
	if e := b.setSetting("core_autostart", false); e != nil {
		t.Fatal(e)
	}
	backup, e := b.manager.Perform(context.Background(), "backup.create", nil)
	if e != nil {
		t.Fatal(e)
	}
	if e = b.setSetting("core_autostart", true); e != nil {
		t.Fatal(e)
	}
	b.opts.Runner = func(_ context.Context, name string, args ...string) (string, error) {
		if name == "systemctl" && len(args) > 0 {
			switch args[0] {
			case "show":
				return "ActiveState=active\nUnitFileState=enabled\nMainPID=1234\n", nil
			case "is-active":
				return "", errors.New("inactive")
			case "disable":
				return "", errors.New("failed")
			}
		}
		return "", nil
	}
	_, e = b.Perform(context.Background(), "backup.restore", domain.Object{"path": backup["path"], "include_profiles": false, "include_settings": true, "include_stats": false}, nil)
	if e == nil || !strings.Contains(e.Error(), "之前配置和设置已恢复") {
		t.Fatal(e)
	}
	cfg, e := b.settings(false)
	if e != nil || cfg["core_autostart"] != true {
		t.Fatal("settings not restored", cfg, e)
	}
}
