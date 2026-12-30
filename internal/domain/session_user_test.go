package domain

import (
	"os/user"
	"path/filepath"
	"testing"
)

func TestSessionUserUsesExplicitCallerWithoutFixedAccount(t *testing.T) {
	current, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("SUDO_USER", "missing-test-user.invalid")
	t.Setenv("MIHOMO_DESKTOP_USER", current.Username)
	u, err := SessionUser()
	if err != nil || u.Uid != current.Uid {
		t.Fatal("explicit caller was ignored")
	}
	t.Setenv("MIHOMO_SUBSCRIPTION_FILE", "")
	if SubscriptionPath() != filepath.Join(current.HomeDir, "mihomo", "subscription-url.txt") {
		t.Fatal("subscription path doesn't use caller home")
	}
}

func TestSessionUserRejectsInvalidOrUnknownOverrides(t *testing.T) {
	for _, name := range []string{"../user", "-user", "user\nother", "missing-test-user.invalid"} {
		t.Setenv("MIHOMO_DESKTOP_USER", name)
		if _, err := SessionUser(); err == nil {
			t.Fatalf("accepted invalid user %q", name)
		}
	}
}
