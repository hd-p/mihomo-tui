package ui

import (
	"mihomo-tui/internal/domain"
	"strings"
	"testing"
)

func TestInitialRefreshDoesNotRemainLoading(t *testing.T) {
	b := &fakeBackend{data: fixture()}
	m := NewModel(b)
	finish(m, m.startRefresh())
	if m.busy != "" || strings.Contains(m.message, "正在读取") {
		t.Fatal("indefinite loading", m.message)
	}
}
func TestDisconnectedControllerIsAnErrorAfterSnapshot(t *testing.T) {
	s := fixture()
	s["api"] = domain.Object{"status": "unreachable", "message": "接口失联"}
	m := NewModel(&fakeBackend{data: s})
	finish(m, m.startRefresh())
	if !m.messageError || !strings.Contains(m.message, "失联") {
		t.Fatal("controller failure hidden")
	}
}
func TestUnknownTunReadKeepsPendingDeadline(t *testing.T) {
	m := NewModel(&fakeBackend{})
	s := fixture()
	s["tun"] = domain.Object{"pending": true, "remaining": 30, "enabled": true}
	m.applySnapshot(s, -1, nil)
	deadline := m.pendingUntil
	m.applySnapshot(domain.Object{"tun": domain.Object{"pending": nil, "enabled": nil, "available": false}}, -1, nil)
	if !m.pending() || !m.pendingUntil.Equal(deadline) {
		t.Fatal("unknown read discarded pending safety state")
	}
}
