package ui

import (
	"context"
	"errors"
	"fmt"
	"github.com/charmbracelet/bubbles/spinner"
	tea "github.com/charmbracelet/bubbletea"
	"mihomo-tui/internal/domain"
	"strings"
	"time"
)

func (m *Model) cancellable() bool {
	return m.busy == "refresh" || m.busy == "node.test" || m.busy == "nodes.test" || m.busy == "profile.update"
}
func waitTask(ch <-chan tea.Msg) tea.Cmd { return func() tea.Msg { return <-ch } }
func (m *Model) startTask(action string, p domain.Object) tea.Cmd {
	if m.busy != "" {
		if m.busy == "refresh" && action != "refresh" && !m.exitRequested && m.queued == nil {
			m.queued = &intent{action, domain.Clone(p)}
			m.setMessage(m.tr("正在读取状态，随后执行所选操作…", "Reading status; your action is next…"), false)
		} else {
			m.setMessage(m.tr("已有任务进行中，请稍候；Esc 可请求取消测速。", "A task is running; Esc cancels latency tests."), false)
		}
		return nil
	}
	if m.quitting || m.exitRequested && action != "tun.rollback" {
		return nil
	}
	if domain.Str(domain.Obj(m.data["core"])["scope"]) == "remote" && (strings.HasPrefix(action, "core.") || action == "mode.set" || action == "lan.set" || action == "proxy.set" || action == "tun.set" || action == "profile.switch" || action == "profile.update" || action == "profile.edit" || action == "profile.delete" || action == "backup.restore" || action == "exit.detect") {
		m.setMessage(m.tr("请切回本地控制接口后管理本机服务与配置。", "Use the local controller to manage services and profiles."), true)
		return nil
	}
	ctx, cancel := context.WithCancel(context.Background())
	m.cancel = cancel
	m.busy = action
	if action == "tun.rollback" {
		m.rollbackAttempted = true
		m.rollbackDue = false
	}
	m.taskID++
	id := m.taskID
	page := m.page
	c := domain.Clone(m.context())
	payload := domain.Clone(p)
	ch := make(chan tea.Msg, 16)
	finished := make(chan taskResult, 1)
	m.taskEvents = ch
	m.taskFinished = finished
	b := m.backend
	if action != "refresh" {
		m.setMessage(m.tr("正在处理，请稍候…", "Working, please wait…"), false)
	}
	return func() tea.Msg {
		go func() {
			r := taskResult{id: id, action: action, page: page, context: c}
			if action == "refresh" {
				r.result, r.err = b.Snapshot(ctx, backendPages[page], c)
			} else {
				r.result, r.err = b.Perform(ctx, action, payload, func(p domain.Object) {
					select {
					case ch <- taskProgress{id, domain.Clone(p)}:
					default:
					}
				})
				readCtx, stop := context.WithTimeout(context.Background(), 15*time.Second)
				r.snapshot, r.readErr = b.Snapshot(readCtx, backendPages[page], c)
				stop()
			}
			cancel()
			finished <- r
			ch <- r
		}()
		return <-ch
	}
}
func (m *Model) startRefresh() tea.Cmd {
	if m.busy != "" || m.exitRequested || m.quitting {
		m.refreshNeeded = true
		return nil
	}
	m.refreshNeeded = false
	m.lastRefresh = time.Now()
	return m.startTask("refresh", nil)
}
func (m *Model) finishExit() tea.Cmd {
	if m.busy != "" {
		return nil
	}
	if m.pending() {
		return m.startTask("tun.rollback", nil)
	}
	m.quitting = true
	return tea.Quit
}
func (m *Model) requestExit() tea.Cmd {
	m.exitRequested = true
	m.dialog = nil
	m.queued = nil
	if m.cancel != nil && m.cancellable() {
		m.cancel()
	}
	if m.busy != "" {
		m.setMessage(m.tr("退出请求已记录，等待任务安全结束…", "Waiting for the task to finish safely…"), false)
		return nil
	}
	return m.finishExit()
}
func (m *Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	defer m.syncViewport()
	switch v := msg.(type) {
	case tea.WindowSizeMsg:
		m.width = max(1, v.Width)
		m.height = max(1, v.Height)
		m.sizeInputs()
		return m, nil
	case tickMsg:
		if m.pending() && m.remaining() == 0 && !m.rollbackAttempted {
			m.rollbackDue = true
			if m.busy == "" {
				return m, tea.Batch(tick(), m.startTask("tun.rollback", nil))
			}
		}
		interval := domain.Num(domain.Obj(m.data["settings"])["refresh_seconds"])
		if interval < .2 {
			interval = 1
		}
		if m.busy == "" && !m.exitRequested && (m.refreshNeeded || time.Since(m.lastRefresh).Seconds() >= interval) {
			return m, tea.Batch(tick(), m.startRefresh())
		}
		if m.busy != "" {
			return m, tea.Batch(tick(), m.spinner.Tick)
		}
		return m, tick()
	case spinner.TickMsg:
		if m.busy == "" {
			return m, nil
		}
		var c tea.Cmd
		m.spinner, c = m.spinner.Update(v)
		return m, c
	case taskProgress:
		if v.id != m.taskID {
			return m, nil
		}
		done := v.value["done"]
		if done == nil {
			done = v.value["completed"]
		}
		m.setMessage(fmt.Sprintf("%s %v / %v", m.tr("任务进度：", "Progress:"), done, v.value["total"]), false)
		return m, waitTask(m.taskEvents)
	case taskResult:
		if v.id != m.taskID {
			return m, nil
		}
		m.busy = ""
		m.cancel = nil
		m.taskEvents = nil
		m.taskFinished = nil
		if v.action == "refresh" && v.err == nil {
			m.applySnapshot(v.result, v.page, v.context)
			if m.message == "正在读取状态…" {
				m.setMessage(m.tr("状态已读取。", "State loaded."), false)
				api := domain.Obj(m.data["api"])
				if domain.Str(api["status"]) != "connected" && domain.Str(api["message"]) != "" {
					m.setMessage(domain.Str(api["message"]), true)
				}
			}
		} else if v.snapshot != nil {
			m.applySnapshot(v.snapshot, v.page, v.context)
		}
		if v.err != nil {
			if v.action == "tun.rollback" {
				m.rollbackDue = false
			}
			if errors.Is(v.err, context.Canceled) {
				m.setMessage(m.tr("任务已取消。", "Task canceled."), false)
			} else {
				m.setMessage(v.err.Error(), true)
			}
			if v.action == "refresh" {
				api := domain.Clone(domain.Obj(m.data["api"]))
				api["status"] = "stale"
				m.data["api"] = api
			}
			if v.action == "tun.rollback" && m.exitRequested {
				m.finalErr = v.err
				m.quitting = true
				return m, tea.Quit
			}
		} else if v.action == "refresh" {
			api := domain.Obj(m.data["api"])
			if domain.Str(api["status"]) != "connected" && domain.Str(api["status"]) != "loading" {
				message := domain.Str(api["message"])
				if message == "" {
					message = m.tr("核心接口连接未完成，请查看日志", "Controller connection incomplete; open Logs")
				}
				m.setMessage(message, true)
			} else if m.message == "正在读取状态…" || m.message == "Reading status…" {
				m.setMessage(m.tr("状态已更新", "Status updated"), false)
			}
		} else {
			if v.readErr != nil {
				m.setMessage(m.tr("操作返回，状态回读失败；请刷新核对。", "The action returned; state readback failed. Refresh to verify."), true)
			} else {
				text := domain.Str(v.result["message"])
				if text == "" {
					text = m.tr("操作已完成并回读。", "Action completed and state read back.")
				}
				if path := domain.Str(v.result["path"]); path != "" && v.action != "profile.editor_path" {
					text = m.tr("已保存：", "Saved: ") + path
				}
				m.setMessage(text, false)
			}
			if v.action == "profile.summary" {
				m.preview(m.tr("配置摘要（脱敏）", "Profile summary (redacted)"), v.result)
			}
			if (v.action == "tun.rollback" || v.action == "tun.confirm") && v.snapshot == nil {
				t := domain.Obj(v.result["tun"])
				if len(t) == 0 {
					t = v.result
				}
				if _, ok := t["pending"].(bool); ok {
					m.applySnapshot(domain.Object{"tun": t}, -1, nil)
				}
			}
			if (v.action == "tun.rollback" || v.action == "tun.confirm") && m.pending() {
				m.setMessage(m.tr("网络变更状态尚未确认，请检查网络并重试。", "The network change is not verified. Check connectivity and retry."), true)
				if v.action == "tun.rollback" {
					m.rollbackDue = false
					if m.exitRequested {
						m.finalErr = fmt.Errorf("%s", m.message)
						m.quitting = true
						return m, tea.Quit
					}
				}
			}
			if v.action == "profile.editor_path" {
				return m, m.launchEditor(domain.Str(v.result["path"]))
			}
		}
		if m.exitRequested {
			return m, m.finishExit()
		}
		if m.rollbackDue && m.pending() {
			return m, m.startTask("tun.rollback", nil)
		}
		if q := m.queued; q != nil {
			m.queued = nil
			return m, m.startTask(q.action, q.payload)
		}
		if m.refreshNeeded {
			return m, m.startRefresh()
		}
		return m, nil
	case editorDone:
		return m, m.finishEditor(v)
	case tea.KeyMsg:
		if m.quitting {
			return m, nil
		}
		k := v.String()
		if k == "ctrl+c" {
			return m, m.requestExit()
		}
		if m.pending() {
			switch k {
			case "q":
				return m, m.requestExit()
			case "enter":
				if m.busy == "" {
					return m, m.startTask("tun.confirm", nil)
				}
			case "esc":
				if m.busy == "" {
					return m, m.startTask("tun.rollback", nil)
				}
			}
			return m, nil
		}
		if m.dialog != nil {
			if (m.width < 36 || m.height < 12) && k != "esc" {
				return m, nil
			}
			return m, m.inputKey(v)
		}
		if (m.width < 36 || m.height < 12) && k != "q" && k != "esc" && k != "1" && k != "2" && k != "3" && k != "4" && k != "5" && k != "6" {
			return m, nil
		}
		if m.page == 1 && m.width >= 36 && m.height >= 12 {
			if handled, command := m.hierarchyKey(k); handled {
				return m, command
			}
		}
		if m.page != 1 && m.width >= 36 && m.height >= 12 {
			if handled, command := m.workspaceKey(k); handled {
				return m, command
			}
		}
		switch k {
		case "q":
			return m, m.requestExit()
		case "1", "2", "3", "4", "5", "6":
			m.navigate(int(k[0] - '1'))
			return m, m.startRefresh()
		case "tab", "shift+tab":
			delta := 1
			if k == "shift+tab" {
				delta = -1
			}
			m.focus = (m.focus + delta + 3) % 3
			return m, nil
		case "up", "k", "down", "j", "pgup", "pgdown":
			delta := 1
			if k == "up" || k == "k" || k == "pgup" {
				delta = -1
			}
			if k == "pgup" || k == "pgdown" {
				delta *= 8
			}
			m.move(delta)
			if m.focus == 2 {
				return m, m.startRefresh()
			}
			return m, nil
		case "home", "end":
			order := m.workspaceOrder()
			if len(order) > 0 {
				index := 0
				if k == "end" {
					index = len(order) - 1
				}
				m.cursors[m.page] = order[index]
			}
			if m.page == 4 && m.diagnosticView == "logs" {
				m.pauseLogs()
			}
			return m, nil
		case "enter":
			return m, m.activate()
		case "/":
			return m, m.dispatch("search", nil)
		case "esc":
			if m.busy != "" && m.cancellable() {
				m.cancel()
				m.setMessage(m.tr("已请求取消，等待正在执行的任务结束。", "Cancellation requested; waiting for active work."), false)
			} else if m.searches[m.page] != "" {
				m.searches[m.page] = ""
				m.cursors[m.page] = 0
				m.refreshNeeded = true
			} else if m.page != 0 {
				m.navigate(0)
			}
			if m.busy == "" && m.refreshNeeded {
				return m, m.startRefresh()
			}
			return m, nil
		case "f5", "r":
			return m, m.startRefresh()
		case "?":
			m.preview(m.tr("按键帮助", "Keyboard help"), m.help())
			return m, nil
		}
		if a := m.shortcut(k); a != "" {
			return m, m.dispatch(a, nil)
		}
	}
	return m, nil
}
func (m *Model) navigate(page int) {
	m.page = page
	m.focus = 0
	m.toolCursor = 0
	m.refreshNeeded = true
	m.viewport.GotoTop()
}
func (m *Model) move(delta int) {
	if m.page == 1 && m.focus == focusGroups {
		m.groupCursor = max(0, min(max(0, len(domain.Rows(m.data["groups"]))-1), m.groupCursor+delta))
		return
	}
	if m.focus == 2 {
		m.navigate((m.page + delta + 60) % 6)
		m.focus = 2
		return
	}
	if m.focus == 1 {
		tools := m.toolbar()
		m.toolCursor = (m.toolCursor + delta + len(tools)*10) % len(tools)
		return
	}
	if m.page == 0 || m.page == 5 {
		order := m.workspaceOrder()
		if len(order) > 0 {
			position, _ := m.workspacePosition()
			m.cursors[m.page] = order[max(0, min(len(order)-1, position+delta))]
		}
		return
	}
	if m.page == 4 && m.follow && m.diagnosticView == "logs" {
		m.pauseLogs()
	}
	m.cursors[m.page] = max(0, min(max(0, len(m.entries())-1), m.cursors[m.page]+delta))
}
func (m *Model) activate() tea.Cmd {
	if m.page == 1 && m.focus == focusGroups {
		groups := domain.Rows(m.data["groups"])
		if len(groups) == 0 {
			m.setMessage(m.tr("没有可选策略组。", "No strategy groups are available."), false)
			return nil
		}
		m.group = domain.Str(groups[min(m.groupCursor, len(groups)-1)]["name"])
		m.cursors[1] = 0
		m.focus = 0
		m.refreshNeeded = true
		return m.startRefresh()
	}
	if m.focus == 2 {
		m.focus = 0
		return nil
	}
	if m.focus == 1 {
		tools := m.toolbar()
		return m.dispatch(tools[m.toolCursor%len(tools)].action, nil)
	}
	r := m.focused()
	if r == nil {
		m.setMessage(m.tr("没有可选项目。", "No item is available."), false)
		return nil
	}
	switch m.page {
	case 0:
		return m.dispatch(domain.Str(r["action"]), nil)
	case 1:
		g := m.currentGroup()
		if !domain.Bool(g["manual"]) {
			m.setMessage(m.tr("此策略组由核心自动选择，不能手动切换。", "The core manages this group automatically."), true)
			return nil
		}
		return m.startTask("node.select", domain.Object{"name": r["name"], "group": g["name"]})
	case 2:
		return m.startTask("profile.switch", domain.Object{"id": r["id"]})
	case 3:
		m.preview(m.tr("流量明细", "Traffic details"), r)
	case 4:
		if m.diagnosticView == "resources" {
			return m.startTask("provider.update", domain.Object{"name": r["name"], "kind": r["kind"]})
		}
		m.preview(m.tr("日志详情", "Log details"), r)
	case 5:
		return m.editSetting(domain.Str(r["key"]), false)
	}
	return nil
}
func (m *Model) shortcut(k string) string {
	if m.page == 0 {
		return map[string]string{" ": "core.toggle", "space": "core.toggle", "T": "nodes.test_all", "t": "node.current_test", "M": "home.more", "m": "home.more", "P": "proxy.toggle", "U": "tun.toggle"}[k]
	}
	if m.page == 1 {
		return map[string]string{"T": "nodes.test_all", "t": "nodes.test_focused", "S": "nodes.sort", "s": "nodes.sort", "G": "nodes.group", "g": "nodes.group", "M": "nodes.more", "m": "nodes.more"}[k]
	}
	if m.page == 2 {
		return map[string]string{"A": "profiles.add", "a": "profiles.add", "R": "profiles.update_all", "U": "profiles.update", "D": "profiles.delete", "d": "profiles.delete", "M": "profiles.more", "m": "profiles.more"}[k]
	}
	if m.page == 3 {
		if k == "[" || k == "]" {
			delta := -1
			if k == "]" {
				delta = 1
			}
			m.stepDate(delta)
			return "refresh"
		}
		return map[string]string{"P": "traffic.period", "p": "traffic.period", "V": "traffic.rank", "v": "traffic.rank", "D": "traffic.date", "d": "traffic.date", "E": "traffic.export", "e": "traffic.export", "C": "stats.clear", "c": "stats.clear", "S": "traffic.sort", "h": "traffic.timeline", "g": "traffic.gaps"}[k]
	}
	if m.page == 4 {
		return map[string]string{"L": "logs.level", "l": "logs.level", "P": "logs.pause", "p": "logs.pause", "E": "logs.export", "e": "logs.export", "M": "logs.more", "m": "logs.more"}[k]
	}
	return map[string]string{"B": "backup.create", "b": "backup.create", "I": "backup.restore", "i": "backup.restore", "C": "stats.clear", "c": "stats.clear", "R": "settings.reset", "M": "settings.advanced", "m": "settings.advanced"}[k]
}

// The parent cursor previews a strategy group; only Enter changes its view.
func (m *Model) hierarchyKey(k string) (bool, tea.Cmd) {
	switch k {
	case "left", "right":
		if m.focus == 2 {
			delta := 1
			if k == "left" {
				delta = -1
			}
			m.move(delta)
			return true, m.startRefresh()
		}
		if m.focus == 1 {
			delta := 1
			if k == "left" {
				delta = -1
			}
			if m.toolCursor+delta < 0 {
				m.focus = 0
			} else if m.toolCursor+delta >= len(m.toolbar()) {
				m.focus = 2
			} else {
				m.toolCursor += delta
			}
		} else if m.focus == focusGroups {
			if k == "right" {
				m.focus = 0
			} else {
				m.focus = 2
			}
		} else if k == "left" {
			m.focus = focusGroups
		} else {
			m.focus = 1
		}
		return true, nil
	case "tab", "shift+tab":
		order := []int{focusGroups, 0, 1, 2}
		index := 0
		for i, focus := range order {
			if focus == m.focus {
				index = i
			}
		}
		delta := 1
		if k == "shift+tab" {
			delta = -1
		}
		m.focus = order[(index+delta+len(order))%len(order)]
		return true, nil
	case "up", "k", "down", "j", "pgup", "pgdown":
		if m.focus == 2 {
			if k == "down" || k == "j" {
				m.focus = focusGroups
			}
			return true, nil
		}
		if m.focus == 1 {
			if k == "up" || k == "k" || k == "pgup" {
				m.focus = 0
			}
			return true, nil
		}
		delta := 1
		if k == "up" || k == "k" || k == "pgup" {
			delta = -1
		}
		if k == "pgup" || k == "pgdown" {
			delta *= 8
		}
		cursor, count := m.cursors[1], len(m.nodes())
		if m.focus == focusGroups {
			cursor, count = m.groupCursor, len(domain.Rows(m.data["groups"]))
		}
		if delta < 0 && cursor == 0 {
			m.focus = 2
		} else if delta > 0 && cursor >= count-1 {
			m.focus = 1
		} else {
			m.move(delta)
		}
		return true, nil
	case "home", "end":
		if m.focus == focusGroups {
			m.groupCursor = 0
			if k == "end" {
				m.groupCursor = max(0, len(domain.Rows(m.data["groups"]))-1)
			}
			return true, nil
		}
	case "esc":
		if m.busy != "" && m.cancellable() {
			if m.cancel != nil {
				m.cancel()
			}
			m.setMessage(m.tr("已请求取消，等待任务结束。", "Cancellation requested; waiting for completion."), false)
			return true, nil
		}
		if m.searches[1] != "" {
			m.searches[1], m.cursors[1] = "", 0
			return true, m.startRefresh()
		}
		switch m.focus {
		case 0, 1:
			m.focus = focusGroups
		case focusGroups:
			m.focus = 2
		case 2:
			m.confirm(m.tr("退出界面？代理与采集器将继续运行。", "Exit the interface? Proxy and collector keep running."), "ui.exit", nil)
		}
		return true, nil
	}
	return false, nil
}

func (m *Model) workspaceKey(k string) (bool, tea.Cmd) {
	switch k {
	case "left", "right":
		if m.focus == 2 {
			delta := 1
			if k == "left" {
				delta = -1
			}
			m.move(delta)
			return true, m.startRefresh()
		}
		if m.focus == 1 {
			delta := 1
			if k == "left" {
				delta = -1
			}
			if m.toolCursor+delta < 0 {
				m.focus = 0
			} else if m.toolCursor+delta >= len(m.toolbar()) {
				m.focus = 2
			} else {
				m.toolCursor += delta
			}
		} else if k == "left" {
			m.focus = 2
		} else {
			m.focus = 1
		}
		return true, nil
	case "up", "k", "down", "j", "pgup", "pgdown":
		if m.focus == 2 {
			if k == "down" || k == "j" || k == "pgdown" {
				m.focus = 0
			}
			return true, nil
		}
		if m.focus == 1 {
			if k == "up" || k == "k" || k == "pgup" {
				m.focus = 0
			}
			return true, nil
		}
		delta := 1
		if k == "up" || k == "k" || k == "pgup" {
			delta = -1
		}
		if k == "pgup" || k == "pgdown" {
			delta *= 8
		}
		cursor, count := m.workspacePosition()
		if delta < 0 && cursor == 0 {
			m.focus = 2
		} else if delta > 0 && cursor >= count-1 {
			m.focus = 1
		} else {
			m.move(delta)
		}
		return true, nil
	case "esc":
		if m.busy != "" && m.cancellable() {
			if m.cancel != nil {
				m.cancel()
			}
			m.setMessage(m.tr("已请求取消，等待任务结束。", "Cancellation requested; waiting for completion."), false)
			return true, nil
		}
		if m.searches[m.page] != "" {
			m.searches[m.page], m.cursors[m.page] = "", 0
			return true, m.startRefresh()
		}
		if m.focus == 2 {
			m.confirm(m.tr("退出界面？代理与采集器将继续运行。", "Exit the interface? Proxy and collector keep running."), "ui.exit", nil)
		} else {
			m.focus = 2
		}
		return true, nil
	}
	return false, nil
}
func (m *Model) stepDate(delta int) {
	d := m.date
	if d == "" {
		d = domain.Str(domain.Obj(m.data["stats"])["date"])
	}
	t, e := time.Parse("2006-01-02", d)
	if e != nil {
		t = time.Now()
	}
	if m.period == "month" {
		t = t.AddDate(0, delta, 0)
	} else {
		days := delta
		if m.period == "week" {
			days *= 7
		}
		t = t.AddDate(0, 0, days)
	}
	m.date = t.Format("2006-01-02")
	m.cursors[3] = 0
	m.refreshNeeded = true
}
