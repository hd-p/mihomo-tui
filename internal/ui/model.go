// Package ui provides the native six page terminal interface.
package ui

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/charmbracelet/bubbles/spinner"
	"github.com/charmbracelet/bubbles/textinput"
	"github.com/charmbracelet/bubbles/viewport"
	tea "github.com/charmbracelet/bubbletea"
	"math"
	"mihomo-tui/internal/domain"
	"sort"
	"strings"
	"time"
)

type Backend interface {
	Snapshot(context.Context, int, domain.Object) (domain.Object, error)
	Perform(context.Context, string, domain.Object, func(domain.Object)) (domain.Object, error)
	Close() error
}

var backendPages = [6]int{0, 1, 2, 3, 5, 4}

const focusGroups = 3

type tickMsg time.Time
type taskProgress struct {
	id    int
	value domain.Object
}
type taskResult struct {
	id                        int
	action                    string
	result, snapshot, context domain.Object
	page                      int
	err, readErr              error
}
type intent struct {
	action  string
	payload domain.Object
}
type menuItem struct {
	label, action string
	payload       domain.Object
}
type field struct {
	key, label, kind string
	required, secret bool
	input            textinput.Model
}
type dialog struct {
	parent              *dialog
	kind, title, action string
	payload             domain.Object
	items               []menuItem
	fields              []field
	index               int
	text                string
}

// Model is exposed so embedders can render a read-only preview without a terminal.
type Model struct {
	backend                                                             Backend
	data                                                                domain.Object
	page, focus, toolCursor                                             int
	groupCursor                                                         int
	cursors                                                             [6]int
	searches                                                            [6]string
	group, sort, period, date, rank, rankSort, diagnosticView, logLevel string
	follow, advanced                                                    bool
	width, height                                                       int
	viewport                                                            viewport.Model
	spinner                                                             spinner.Model
	dialog                                                              *dialog
	message                                                             string
	messageError                                                        bool
	busy                                                                string
	taskID                                                              int
	taskEvents                                                          chan tea.Msg
	taskFinished                                                        chan taskResult
	cancel                                                              context.CancelFunc
	queued                                                              *intent
	refreshNeeded                                                       bool
	lastRefresh                                                         time.Time
	exitRequested, quitting                                             bool
	finalErr                                                            error
	pendingUntil                                                        time.Time
	rollbackDue                                                         bool
	rollbackAttempted                                                   bool
	pausedLogs, latestLogs                                              []domain.Object
	seenLogs                                                            map[string]bool
	logNew                                                              int
	configuredFollow                                                    *bool
	restoreOptions                                                      domain.Object
	editorID                                                            string
}

func NewModel(b Backend) *Model {
	s := spinner.New()
	s.Spinner = spinner.Line
	m := &Model{backend: b, data: domain.Object{"core": domain.Object{}, "api": domain.Object{"status": "loading"}, "settings": domain.Object{}, "mode": "unknown", "groups": []domain.Object{}, "nodes": []domain.Object{}, "profiles": []domain.Object{}, "stats": domain.Object{}, "diagnostics": domain.Object{}, "system_proxy": domain.Object{}, "tun": domain.Object{}}, sort: "subscription", period: "day", rank: "app", rankSort: "total", diagnosticView: "logs", logLevel: "all", follow: true, width: 100, height: 30, viewport: viewport.New(100, 20), spinner: s, message: "正在读取状态…", seenLogs: map[string]bool{}}
	m.cursors[0] = 7
	m.syncViewport()
	return m
}

func Run(b Backend) error {
	if b == nil {
		return fmt.Errorf("缺少界面后端")
	}
	m := NewModel(b)
	p := tea.NewProgram(m, tea.WithAltScreen())
	final, err := p.Run()
	// An unexpected terminal failure still finishes the single transaction and
	// restores pending TUN before closing backend resources.
	if err != nil {
		m.safeClose()
		_ = b.Close()
		return err
	}
	if f, ok := final.(*Model); ok {
		m = f
	}
	closeErr := b.Close()
	if m.finalErr != nil {
		return m.finalErr
	}
	return closeErr
}
func (m *Model) safeClose() {
	if m.cancel != nil && m.cancellable() {
		m.cancel()
	}
	if m.busy != "" && m.taskFinished != nil {
		v := <-m.taskFinished
		m.busy = ""
		if v.action == "refresh" && v.err == nil {
			m.applySnapshot(v.result, -1, nil)
		} else if v.snapshot != nil {
			m.applySnapshot(v.snapshot, -1, nil)
		}
	}
	if m.pending() {
		_, e := m.backend.Perform(context.Background(), "tun.rollback", domain.Object{}, nil)
		if e != nil {
			m.finalErr = e
		}
	}
}
func (m *Model) Init() tea.Cmd { return tea.Batch(tick(), m.startRefresh(), m.spinner.Tick) }
func tick() tea.Cmd            { return tea.Tick(time.Second, func(t time.Time) tea.Msg { return tickMsg(t) }) }
func (m *Model) tr(zh, en string) string {
	if domain.Str(domain.Obj(m.data["settings"])["language"]) == "en" {
		return en
	}
	return zh
}
func (m *Model) context() domain.Object {
	return domain.Object{"group": m.group, "search": m.searches[m.page], "sort": m.sort, "period": m.period, "date": m.date, "rank": m.rank, "diagnostic_view": m.diagnosticView, "log_level": m.logLevel, "log_search": m.searches[4], "follow": m.follow}
}
func same(a, b domain.Object) bool {
	x, _ := json.Marshal(a)
	y, _ := json.Marshal(b)
	return string(x) == string(y)
}
func (m *Model) pending() bool { return domain.Bool(domain.Obj(m.data["tun"])["pending"]) }
func (m *Model) remaining() int {
	if !m.pending() {
		return 0
	}
	return max(0, int(math.Ceil(time.Until(m.pendingUntil).Seconds())))
}
func (m *Model) currentGroup() domain.Object {
	gs := domain.Rows(m.data["groups"])
	for _, g := range gs {
		if domain.Str(g["name"]) == m.group {
			return g
		}
	}
	if len(gs) > 0 {
		return gs[0]
	}
	return domain.Object{}
}
func (m *Model) nodes() []domain.Object {
	rows := append([]domain.Object{}, domain.Rows(m.data["nodes"])...)
	allowed := map[string]bool{}
	g := m.currentGroup()
	filter := g["all"] != nil
	switch all := g["all"].(type) {
	case []string:
		for _, s := range all {
			allowed[s] = true
		}
	case []any:
		for _, s := range all {
			allowed[domain.Str(s)] = true
		}
	}
	needle := strings.ToLower(m.searches[1])
	out := rows[:0]
	for _, r := range rows {
		if filter && !allowed[domain.Str(r["name"])] {
			continue
		}
		if needle != "" && !strings.Contains(strings.ToLower(domain.Sanitize(r["name"])+" "+domain.Sanitize(r["type"])), needle) {
			continue
		}
		out = append(out, r)
	}
	if m.sort == "name" {
		sort.SliceStable(out, func(i, j int) bool {
			return strings.ToLower(domain.Str(out[i]["name"])) < strings.ToLower(domain.Str(out[j]["name"]))
		})
	} else if m.sort == "delay" {
		sort.SliceStable(out, func(i, j int) bool {
			a, b := out[i]["delay"], out[j]["delay"]
			if a == nil {
				return false
			}
			if b == nil {
				return true
			}
			return domain.Num(a) < domain.Num(b)
		})
	}
	return out
}
func (m *Model) profiles() []domain.Object {
	rows := []domain.Object{}
	needle := strings.ToLower(m.searches[2])
	for _, r := range domain.Rows(m.data["profiles"]) {
		if needle == "" || strings.Contains(strings.ToLower(domain.Str(r["name"])+" "+domain.Str(r["source"])), needle) {
			rows = append(rows, r)
		}
	}
	return rows
}
func (m *Model) rankings() []domain.Object {
	rows := []domain.Object{}
	for _, r := range domain.Rows(domain.Obj(m.data["stats"])["rankings"]) {
		if m.searches[3] == "" || strings.Contains(strings.ToLower(domain.Str(r["name"])), strings.ToLower(m.searches[3])) {
			rows = append(rows, r)
		}
	}
	sort.SliceStable(rows, func(i, j int) bool {
		if m.rankSort == "name" {
			return domain.Str(rows[i]["name"]) < domain.Str(rows[j]["name"])
		}
		return domain.Num(rows[i][m.rankSort]) > domain.Num(rows[j][m.rankSort])
	})
	return rows
}
func (m *Model) logs() []domain.Object {
	d := domain.Obj(m.data["diagnostics"])
	if m.diagnosticView == "resources" {
		return domain.Rows(d["providers"])
	}
	if m.diagnosticView != "logs" {
		o := d["about"]
		if m.diagnosticView == "status" {
			o = domain.Object{"core": m.data["core"], "api": m.data["api"], "system_proxy": m.data["system_proxy"], "tun": m.data["tun"], "status": d["status"], "last_error": d["last_error"]}
		}
		b, _ := json.MarshalIndent(o, "", "  ")
		rows := []domain.Object{}
		for _, s := range strings.Split(string(b), "\n") {
			rows = append(rows, domain.Object{"message": domain.Redact(s)})
		}
		return rows
	}
	rows := []domain.Object{}
	for _, r := range domain.Rows(d["logs"]) {
		level := strings.ToLower(domain.Str(r["level"]))
		if m.logLevel != "all" && m.logLevel != level {
			continue
		}
		if m.searches[4] != "" && !strings.Contains(strings.ToLower(domain.Str(r["message"])), strings.ToLower(m.searches[4])) {
			continue
		}
		rows = append(rows, r)
	}
	return rows
}
func (m *Model) entries() []domain.Object {
	switch m.page {
	case 0:
		return m.homeRows()
	case 1:
		return m.nodes()
	case 2:
		return m.profiles()
	case 3:
		return m.rankings()
	case 4:
		return m.logs()
	default:
		return m.settingRows()
	}
}
func (m *Model) focused() domain.Object {
	rows := m.entries()
	if len(rows) == 0 {
		return nil
	}
	return rows[min(m.cursors[m.page], len(rows)-1)]
}
func (m *Model) applySnapshot(s domain.Object, page int, c domain.Object) {
	prevPending := m.pending()
	groupFocusName := ""
	if groups := domain.Rows(m.data["groups"]); len(groups) > 0 {
		groupFocusName = domain.Str(groups[min(m.groupCursor, len(groups)-1)]["name"])
	}
	node, profile := "", ""
	if rows := m.nodes(); len(rows) > 0 {
		node = domain.Str(rows[min(m.cursors[1], len(rows)-1)]["name"])
	}
	if rows := m.profiles(); len(rows) > 0 {
		profile = domain.Str(rows[min(m.cursors[2], len(rows)-1)]["id"])
	}
	if node == "" {
		node = domain.Str(s["selected"])
	}
	valid := page < 0 || page == m.page && same(c, m.context())
	if _, hasMap := s["all_nodes"]; hasMap {
		// The registry and its freshness metadata form one snapshot. Missing
		// flags on a successful refresh must not inherit an earlier error.
		delete(m.data, "all_nodes_cached")
		delete(m.data, "all_nodes_error")
	}
	for k, v := range s {
		if k == "tun" && prevPending {
			incoming := domain.Obj(v)
			if _, ok := incoming["pending"].(bool); !ok {
				kept := domain.Clone(domain.Obj(m.data["tun"]))
				for key, value := range incoming {
					kept[key] = value
				}
				kept["pending"] = true
				kept["state_unknown"] = true
				v = kept
			}
		}
		if (k == "nodes" || k == "stats" || k == "diagnostics") && !valid {
			continue
		}
		if k == "diagnostics" && m.pausedLogs != nil {
			d := domain.Clone(domain.Obj(v))
			m.latestLogs = domain.Rows(d["logs"])
			for _, r := range m.latestLogs {
				b, _ := json.Marshal(r)
				key := string(b)
				if !m.seenLogs[key] {
					m.logNew++
					m.seenLogs[key] = true
				}
			}
			if len(m.seenLogs) > 20000 {
				m.seenLogs = map[string]bool{}
				for _, r := range m.latestLogs {
					b, _ := json.Marshal(r)
					m.seenLogs[string(b)] = true
				}
			}
			d["logs"] = m.pausedLogs
			v = d
		}
		m.data[k] = v
	}
	if g := domain.Str(s["group"]); g != "" && valid {
		m.group = g
	}
	groups := domain.Rows(m.data["groups"])
	found := false
	for _, g := range groups {
		found = found || domain.Str(g["name"]) == m.group
	}
	if !found {
		m.group = ""
		if len(groups) > 0 {
			m.group = domain.Str(groups[0]["name"])
		}
	}
	m.groupCursor = max(0, min(m.groupCursor, max(0, len(groups)-1)))
	for i, g := range groups {
		if domain.Str(g["name"]) == groupFocusName || groupFocusName == "" && domain.Str(g["name"]) == m.group {
			m.groupCursor = i
			break
		}
	}
	cfg := domain.Obj(m.data["settings"])
	if v, ok := cfg["log_follow"].(bool); ok && (m.configuredFollow == nil || *m.configuredFollow != v) {
		m.follow = v
		m.configuredFollow = &v
	}
	for _, p := range []struct {
		page    int
		id, key string
		rows    []domain.Object
	}{{1, node, "name", m.nodes()}, {2, profile, "id", m.profiles()}} {
		m.cursors[p.page] = min(m.cursors[p.page], max(0, len(p.rows)-1))
		for i, r := range p.rows {
			if domain.Str(r[p.key]) == p.id {
				m.cursors[p.page] = i
				break
			}
		}
	}
	if m.page == 4 && m.follow && m.diagnosticView == "logs" {
		m.cursors[4] = max(0, len(m.logs())-1)
	}
	if m.pending() {
		if domain.Bool(domain.Obj(m.data["tun"])["state_unknown"]) {
			return
		}
		r := domain.Num(domain.Obj(m.data["tun"])["remaining"])
		if !prevPending {
			m.rollbackAttempted = false
		}
		if domain.Obj(m.data["tun"])["remaining"] == nil {
			r = 90
			if prevPending {
				r = time.Until(m.pendingUntil).Seconds()
			}
		}
		m.pendingUntil = time.Now().Add(time.Duration(min(90.0, max(0.0, r)) * float64(time.Second)))
		if !prevPending {
			m.dialog = nil
		}
	} else {
		m.pendingUntil = time.Time{}
		m.rollbackDue = false
		m.rollbackAttempted = false
	}
	for i := 0; i < 6; i++ {
		if m.cursors[i] < 0 {
			m.cursors[i] = 0
		}
	}
}
func (m *Model) setMessage(s string, bad bool) { m.message = domain.Redact(s); m.messageError = bad }
func (m *Model) pauseLogs() {
	m.follow = false
	m.pausedLogs = append([]domain.Object{}, domain.Rows(domain.Obj(m.data["diagnostics"])["logs"])...)
	m.latestLogs = m.pausedLogs
	m.logNew = 0
	m.seenLogs = map[string]bool{}
	for _, r := range m.pausedLogs {
		b, _ := json.Marshal(r)
		m.seenLogs[string(b)] = true
	}
}
func (m *Model) resumeLogs() {
	m.follow = true
	if m.pausedLogs != nil {
		d := domain.Clone(domain.Obj(m.data["diagnostics"]))
		d["logs"] = m.latestLogs
		m.data["diagnostics"] = d
	}
	m.pausedLogs = nil
	m.logNew = 0
	m.cursors[4] = max(0, len(m.logs())-1)
	m.refreshNeeded = true
}
