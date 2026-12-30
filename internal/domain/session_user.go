package domain

import (
	"errors"
	"os"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
)

// SessionUser selects the caller, never a machine-specific desktop account.
// sudo supplies SUDO_USER; an explicit override supports service launches.
func SessionUser() (*user.User, error) {
	name := os.Getenv("MIHOMO_DESKTOP_USER")
	if name == "" {
		name = os.Getenv("SUDO_USER")
	}
	var u *user.User
	var err error
	if name != "" {
		if strings.ContainsAny(name, "\x00\r\n\t /") || strings.HasPrefix(name, "-") {
			return nil, errors.New("桌面用户无效")
		}
		u, err = user.Lookup(name)
	} else {
		u, err = user.Current()
	}
	if err != nil || u == nil || !filepath.IsAbs(u.HomeDir) || filepath.Clean(u.HomeDir) != u.HomeDir {
		return nil, errors.New("无法确定桌面用户")
	}
	if _, err = strconv.Atoi(u.Uid); err != nil {
		return nil, errors.New("桌面用户编号无效")
	}
	return u, nil
}

func SubscriptionPath() string {
	if path := os.Getenv("MIHOMO_SUBSCRIPTION_FILE"); filepath.IsAbs(path) {
		return filepath.Clean(path)
	}
	if u, err := SessionUser(); err == nil {
		return filepath.Join(u.HomeDir, "mihomo", "subscription-url.txt")
	}
	return "/var/lib/mihomo-tui/subscription-url.txt"
}
