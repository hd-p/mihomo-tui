package ui

import (
	"context"
	"errors"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/x/ansi"
	"mihomo-tui/internal/domain"
	"strings"
	"testing"
	"time"
)

type fakeBackend struct {
	actions     []string
	payloads    []domain.Object
	data        domain.Object
	gate        chan struct{}
	failAction  string
	pages       []int
	failRead    bool
	keepPending bool
}

func (f *fakeBackend) Snapshot(_ context.Context, page int, _ domain.Object) (domain.Object, error) {
	f.pages = append(f.pages, page)
	if f.failRead {
		return nil, errors.New("读取失败")
	}
	return domain.Clone(f.data), nil
}
func (f *fakeBackend) Perform(ctx context.Context, a string, p domain.Object, progress func(domain.Object)) (domain.Object, error) {
	f.actions = append(f.actions, a)
	f.payloads = append(f.payloads, domain.Clone(p))
	if a == f.failAction {
		return nil, errors.New("回退失败")
	}
	if f.gate != nil {
		<-f.gate
	}
	if !f.keepPending && (a == "tun.rollback" || a == "tun.confirm") {
		f.data["tun"] = domain.Object{"pending": false, "enabled": a == "tun.confirm"}
	}
	return domain.Object{"message": "完成"}, nil
}
func (*fakeBackend) Close() error { return nil }
func fixture() domain.Object {
	return domain.Object{"core": domain.Object{"active": true}, "api": domain.Object{"status": "connected"}, "settings": domain.Object{"language": "zh", "theme": "dark", "glyph_mode": "ascii"}, "mode": "rule", "groups": []domain.Object{{"name": "PROXY", "now": "Node 00", "manual": true}}, "nodes": []domain.Object{{"name": "Node 00", "type": "VLESS", "delay": 20}}, "profiles": []domain.Object{{"id": "a", "name": "配置 A", "active": true}}, "tun": domain.Object{"pending": false}, "stats": domain.Object{}, "diagnostics": domain.Object{}}
}
func key(m *Model, s string) tea.Cmd {
	_, c := m.Update(tea.KeyMsg{Type: tea.KeyRunes, Runes: []rune(s)})
	return c
}
func special(m *Model, k tea.KeyType) tea.Cmd { _, c := m.Update(tea.KeyMsg{Type: k}); return c }
func finish(m *Model, c tea.Cmd) {
	queue := []tea.Cmd{c}
	for i := 0; i < 30 && len(queue) > 0; i++ {
		next := queue[0]
		queue = queue[1:]
		if next == nil {
			continue
		}
		msg := next()
		if batch, ok := msg.(tea.BatchMsg); ok {
			queue = append(queue, batch...)
			continue
		}
		_, out := m.Update(msg)
		if _, tick := msg.(tickMsg); tick {
			continue
		}
		if out != nil && m.busy != "" {
			queue = append(queue, out)
		}
	}
}

func TestInputConsumesGlobalKeysAndMasksSecrets(t *testing.T) {
	b := &fakeBackend{data: fixture()}
	m := NewModel(b)
	m.applySnapshot(b.data, -1, nil)
	m.page = 2
	m.dispatch("profiles.add", nil)
	for _, s := range []string{"q", "1", "j", "k"} {
		key(m, s)
	}
	if m.page != 2 || m.exitRequested {
		t.Fatal("text keys escaped the input")
	}
	special(m, tea.KeyTab)
	key(m, "https://host/sub?token=PRIVATE-TOKEN")
	v := ansi.Strip(m.View())
	if strings.Contains(v, "PRIVATE-TOKEN") || strings.Contains(v, "https://host") {
		t.Fatal("subscription URL leaked in form")
	}
	special(m, tea.KeyEsc)
	if m.dialog != nil || m.exitRequested {
		t.Fatal("Escape did not cancel the input")
	}
}
func TestCoreStopRequiresConfirmation(t *testing.T) {
	b := &fakeBackend{data: fixture()}
	m := NewModel(b)
	m.applySnapshot(b.data, -1, nil)
	c := m.dispatch("core.toggle", nil)
	if c != nil || m.dialog == nil || len(b.actions) > 0 {
		t.Fatal("stop started before confirmation")
	}
	special(m, tea.KeyEsc)
	if len(b.actions) > 0 {
		t.Fatal("cancel stopped the core")
	}
	m.dispatch("core.toggle", nil)
	special(m, tea.KeyRight)
	finish(m, special(m, tea.KeyEnter))
	if len(b.actions) != 1 || b.actions[0] != "core.stop" {
		t.Fatalf("confirmed action: %v", b.actions)
	}
}
func TestUnconfirmedTUNExitRollsBackBeforeQuit(t *testing.T) {
	b := &fakeBackend{data: fixture()}
	b.data["tun"] = domain.Object{"pending": true, "remaining": 90, "enabled": true}
	m := NewModel(b)
	m.applySnapshot(b.data, -1, nil)
	finish(m, key(m, "q"))
	if len(b.actions) != 1 || b.actions[0] != "tun.rollback" || !m.quitting {
		t.Fatalf("unsafe exit: %v quitting=%v", b.actions, m.quitting)
	}
}
func TestTUNTimeoutRollsBack(t *testing.T) {
	b := &fakeBackend{data: fixture()}
	b.data["tun"] = domain.Object{"pending": true, "remaining": 1}
	m := NewModel(b)
	m.applySnapshot(b.data, -1, nil)
	m.pendingUntil = time.Now().Add(-time.Second)
	_, c := m.Update(tickMsg(time.Now()))
	finish(m, c)
	if len(b.actions) != 1 || b.actions[0] != "tun.rollback" {
		t.Fatalf("timeout actions: %v", b.actions)
	}
}
func TestAutomaticGroupCannotSelectAndFocusDoesNotSelect(t *testing.T) {
	b := &fakeBackend{data: fixture()}
	domain.Rows(b.data["groups"])[0]["manual"] = false
	b.data["nodes"] = []domain.Object{{"name": "Node 00", "type": "VLESS"}, {"name": "Node 01", "type": "VLESS"}}
	m := NewModel(b)
	m.applySnapshot(b.data, -1, nil)
	m.page = 1
	special(m, tea.KeyDown)
	finish(m, special(m, tea.KeyEnter))
	if len(b.actions) > 0 {
		t.Fatal("automatic group was changed")
	}
}
func TestLayoutKeepsFocusedRowVisibleAfterResize(t *testing.T) {
	b := &fakeBackend{data: fixture()}
	rows := []domain.Object{}
	for i := 0; i < 45; i++ {
		rows = append(rows, domain.Object{"name": strings.Repeat("长", 8) + string(rune('A'+i)), "type": "VLESS"})
	}
	b.data["nodes"] = rows
	m := NewModel(b)
	m.applySnapshot(b.data, -1, nil)
	m.page = 1
	m.cursors[1] = 44
	for _, size := range []tea.WindowSizeMsg{{Width: 120, Height: 34}, {Width: 48, Height: 16}, {Width: 80, Height: 24}} {
		m.Update(size)
		v := ansi.Strip(m.View())
		if !strings.Contains(v, "> ") {
			t.Fatalf("focused row invisible at %dx%d", size.Width, size.Height)
		}
		for _, line := range strings.Split(v, "\n") {
			if ansi.StringWidth(line) > size.Width {
				t.Fatalf("line overflows %d: %q", size.Width, line)
			}
		}
	}
}
func TestSixPageSourceStructureAndTruthfulEmptyCharts(t *testing.T) {
	b := &fakeBackend{data: fixture()}
	m := NewModel(b)
	m.applySnapshot(b.data, -1, nil)
	m.Update(tea.WindowSizeMsg{Width: 130, Height: 55})
	wants := [][]string{{"连接地图", "连接状态", "网络模式", "下载", "协议", "策略组"}, {"搜索", "排序", "策略组", "节点名称"}, {"添加订阅", "已保存的订阅"}, {"用量", "流量", "应用", "域名", "节点"}, {"日志", "等级", "来源", "内容"}, {"基础设置", "统计", "备份"}}
	for page, want := range wants {
		m.page = page
		m.syncViewport()
		v := ansi.Strip(m.View())
		for _, s := range want {
			if !strings.Contains(v, s) {
				t.Errorf("page %d missing %s", page, s)
			}
		}
	}
	m.page = 3
	m.syncViewport()
	if !strings.Contains(ansi.Strip(m.View()), "等待真实样本") {
		t.Fatal("missing data was fabricated")
	}
}
func TestStaleSnapshotCannotReplaceNewPageRows(t *testing.T) {
	b := &fakeBackend{data: fixture()}
	m := NewModel(b)
	m.applySnapshot(b.data, -1, nil)
	old := m.context()
	m.page = 3
	m.applySnapshot(domain.Object{"nodes": []domain.Object{{"name": "stale"}}, "stats": domain.Object{"total": 999}}, 1, old)
	if domain.Str(domain.Rows(m.data["nodes"])[0]["name"]) == "stale" || domain.Obj(m.data["stats"])["total"] != nil {
		t.Fatal("stale page content replaced current data")
	}
}

func TestExitWaitsForMutationWithoutStoppingCore(t *testing.T) {
	b := &fakeBackend{data: fixture(), gate: make(chan struct{})}
	m := NewModel(b)
	m.applySnapshot(b.data, -1, nil)
	c := m.startTask("mode.set", domain.Object{"mode": "global"})
	result := make(chan tea.Msg, 1)
	go func() { result <- c() }()
	key(m, "q")
	if m.quitting || !m.exitRequested || m.busy != "mode.set" {
		t.Fatal("exit interrupted the change")
	}
	close(b.gate)
	m.Update(<-result)
	if !m.quitting || len(b.actions) != 1 || b.actions[0] != "mode.set" {
		t.Fatalf("exit actions: %v", b.actions)
	}
}
func TestOneActionQueuesDuringRefreshAndQuitDiscardsQueue(t *testing.T) {
	b := &fakeBackend{data: fixture()}
	m := NewModel(b)
	c := m.startRefresh()
	if m.startTask("mode.set", domain.Object{"mode": "rule"}) != nil || m.queued == nil {
		t.Fatal("action did not queue behind refresh")
	}
	m.startTask("nodes.test", nil)
	if m.queued.action != "mode.set" {
		t.Fatal("second action replaced queued mutation")
	}
	m.requestExit()
	finish(m, c)
	if len(b.actions) != 0 || !m.quitting {
		t.Fatalf("queued action ran during exit: %v", b.actions)
	}
}
func TestRollbackFailureReturnsAnErrorAndDoesNotLoop(t *testing.T) {
	b := &fakeBackend{data: fixture(), failAction: "tun.rollback"}
	b.data["tun"] = domain.Object{"pending": true, "remaining": 90}
	m := NewModel(b)
	m.applySnapshot(b.data, -1, nil)
	finish(m, key(m, "q"))
	if !m.quitting || m.finalErr == nil || len(b.actions) != 1 {
		t.Fatal("rollback failure was hidden or retried without bound")
	}
}
func TestPausedLogsKeepRowsAndCountNewMessages(t *testing.T) {
	b := &fakeBackend{data: fixture()}
	b.data["diagnostics"] = domain.Object{"logs": []domain.Object{{"message": "old", "level": "info"}}}
	m := NewModel(b)
	m.applySnapshot(b.data, -1, nil)
	m.page = 4
	m.pauseLogs()
	m.applySnapshot(domain.Object{"diagnostics": domain.Object{"logs": []domain.Object{{"message": "old", "level": "info"}, {"message": "new", "level": "warning"}}}}, 4, m.context())
	if len(m.logs()) != 1 || domain.Str(m.logs()[0]["message"]) != "old" || m.logNew != 1 {
		t.Fatal("pause replaced visible logs")
	}
	m.resumeLogs()
	if len(m.logs()) != 2 || m.logNew != 0 || !m.follow {
		t.Fatal("resume did not apply latest logs")
	}
}
func TestNumericFormRejectsInvalidValueAndTokenIsIndependent(t *testing.T) {
	b := &fakeBackend{data: fixture()}
	m := NewModel(b)
	m.applySnapshot(b.data, -1, nil)
	m.page = 5
	m.editSetting("mixed_port", false)
	key(m, "q1")
	special(m, tea.KeyEnter)
	if m.dialog == nil || len(b.actions) > 0 || !m.messageError {
		t.Fatal("invalid port was submitted")
	}
	special(m, tea.KeyEsc)
	m.editSetting("control_token", false)
	key(m, "private-1q")
	if strings.Contains(ansi.Strip(m.View()), "private-1q") {
		t.Fatal("token leaked")
	}
	finish(m, special(m, tea.KeyEnter))
	if len(b.actions) != 1 || b.actions[0] != "settings.set" || b.payloads[0]["key"] != "control_token" || b.payloads[0]["value"] != "private-1q" {
		t.Fatalf("token payload: %v", b.payloads)
	}
}
func TestDeletingActiveProfileRequiresReplacementAndConfirmation(t *testing.T) {
	b := &fakeBackend{data: fixture()}
	m := NewModel(b)
	m.applySnapshot(b.data, -1, nil)
	m.page = 2
	m.dispatch("profiles.delete", nil)
	if m.dialog != nil || !m.messageError {
		t.Fatal("active profile with no replacement was offered for deletion")
	}
	b.data["profiles"] = append(domain.Rows(b.data["profiles"]), domain.Object{"id": "b", "name": "配置 B"})
	m.applySnapshot(b.data, -1, nil)
	m.dispatch("profiles.delete", nil)
	if m.dialog == nil || m.dialog.payload["replacement"] != "b" {
		t.Fatal("replacement not included")
	}
	special(m, tea.KeyRight)
	finish(m, special(m, tea.KeyEnter))
	if b.actions[0] != "profile.delete" || b.payloads[0]["replacement"] != "b" {
		t.Fatal("delete lost replacement")
	}
}
func TestRestoreSelectionHasFinalConfirmation(t *testing.T) {
	b := &fakeBackend{data: fixture()}
	m := NewModel(b)
	m.applySnapshot(b.data, -1, nil)
	m.page = 5
	m.dispatch("backup.restore", nil)
	key(m, "/private/backup.json")
	special(m, tea.KeyEnter)
	if m.dialog == nil || m.dialog.kind != "menu" {
		t.Fatal("restore omitted content choices")
	}
	m.dispatch("restore.toggle", domain.Object{"key": "include_profiles"})
	m.dispatch("restore.toggle", domain.Object{"key": "include_settings"})
	m.dispatch("restore.confirm", nil)
	if m.dialog == nil || m.dialog.kind != "menu" || len(b.actions) > 0 {
		t.Fatal("empty restore selection was accepted")
	}
	m.dispatch("restore.toggle", domain.Object{"key": "include_stats"})
	m.dispatch("restore.confirm", nil)
	if m.dialog == nil || m.dialog.kind != "confirm" {
		t.Fatal("restore omitted overwrite confirmation")
	}
	special(m, tea.KeyRight)
	finish(m, special(m, tea.KeyEnter))
	if b.actions[0] != "backup.restore" || b.payloads[0]["include_stats"] != true || b.payloads[0]["include_profiles"] != false {
		t.Fatalf("restore payload: %v", b.payloads)
	}
}
func TestNavigationUsesStableBackendPageIndexes(t *testing.T) {
	b := &fakeBackend{data: fixture()}
	m := NewModel(b)
	for i := 0; i < 6; i++ {
		m.page = i
		finish(m, m.startRefresh())
	}
	for i, p := range []int{0, 1, 2, 3, 5, 4} {
		if b.pages[i] != p {
			t.Fatalf("page %d backend index %d", i, b.pages[i])
		}
	}
}

func TestIdleInterfaceDoesNotKeepAnimatingSpinner(t *testing.T) {
	m := NewModel(&fakeBackend{data: fixture()})
	_, c := m.Update(m.spinner.Tick())
	if c != nil {
		t.Fatal("idle spinner scheduled another animation tick")
	}
}

func TestReadbackFailureDoesNotClaimUpdatedMode(t *testing.T) {
	b := &fakeBackend{data: fixture(), failRead: true}
	m := NewModel(b)
	m.applySnapshot(b.data, -1, nil)
	finish(m, m.startTask("mode.set", domain.Object{"mode": "global"}))
	if m.data["mode"] != "rule" || !m.messageError || !strings.Contains(m.message, "回读失败") {
		t.Fatal("failed readback was displayed as success")
	}
}
func TestUnverifiedRollbackExitDoesNotRetryForever(t *testing.T) {
	b := &fakeBackend{data: fixture(), keepPending: true}
	b.data["tun"] = domain.Object{"pending": true, "remaining": 90}
	m := NewModel(b)
	m.applySnapshot(b.data, -1, nil)
	finish(m, key(m, "q"))
	if m.finalErr == nil || !m.quitting || len(b.actions) != 1 {
		t.Fatalf("unverified rollback exit: err=%v actions=%v", m.finalErr, b.actions)
	}
}
