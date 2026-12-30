package ui

import "testing"

func TestInspectReportsQuitLifecycle(t *testing.T) {
	m := NewModel(nil)
	if quitting, ok := m.Inspect()["quitting"].(bool); !ok || quitting {
		t.Fatal("active model must report quitting=false")
	}
	key(m, "q")
	if quitting, ok := m.Inspect()["quitting"].(bool); !ok || !quitting {
		t.Fatal("closed model must report quitting=true")
	}
}
