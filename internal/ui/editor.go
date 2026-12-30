package ui

import (
	"fmt"
	tea "github.com/charmbracelet/bubbletea"
	"mihomo-tui/internal/domain"
	"os"
	"os/exec"
	"strings"
)

type editorDone struct {
	path string
	err  error
}

func (m *Model) launchEditor(path string) tea.Cmd {
	if m.exitRequested {
		return m.finishExit()
	}
	if path == "" {
		m.setMessage(m.tr("后端未返回可编辑配置路径。", "Backend did not return an editable profile path."), true)
		return nil
	}
	editor := os.Getenv("VISUAL")
	if editor == "" {
		editor = os.Getenv("EDITOR")
	}
	if editor == "" {
		editor = "vi"
	}
	parts := strings.Fields(editor)
	if len(parts) == 0 {
		m.setMessage(m.tr("编辑器设置无效。", "Editor setting is invalid."), true)
		return nil
	}
	m.busy = "editor"
	m.setMessage(m.tr("退出编辑器后校验并保存配置。", "Exit the editor to validate and save the profile."), false)
	args := append(append([]string{}, parts[1:]...), path)
	return tea.ExecProcess(exec.Command(parts[0], args...), func(e error) tea.Msg { return editorDone{path, e} })
}
func (m *Model) finishEditor(v editorDone) tea.Cmd {
	m.busy = ""
	if m.exitRequested {
		return m.finishExit()
	}
	if v.err != nil {
		m.setMessage(m.tr("编辑器未正常结束。", "The editor did not exit successfully."), true)
		return nil
	}
	b, e := domain.PrivateRead(v.path, 8<<20, true)
	if e != nil {
		m.setMessage(fmt.Sprint(e), true)
		return nil
	}
	active := false
	for _, p := range domain.Rows(m.data["profiles"]) {
		if domain.Str(p["id"]) == m.editorID {
			active = domain.Bool(p["active"])
		}
	}
	return m.startTask("profile.edit", domain.Object{"id": m.editorID, "text": string(b), "apply": active})
}
