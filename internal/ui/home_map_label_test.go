package ui

import "testing"

func TestHomeMapShortLabelsKeepRealNodeIdentity(t *testing.T) {
	for _, name := range []string{"【日本01】", "| 香港01", "丨新加坡01"} {
		if got := homeMapNodeLabel(name); got == "" {
			t.Errorf("real node %q became an empty selection label", name)
		}
	}
	if got := homeMapNodeLabel("🇯🇵【亚洲】新加坡02丨Trojan"); got != "新加坡02" {
		t.Errorf("map label retains subscription decorations: %q", got)
	}
}
