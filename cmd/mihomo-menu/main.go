package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"github.com/charmbracelet/lipgloss"
	"github.com/muesli/termenv"
	"mihomo-tui/internal/backend"
	"mihomo-tui/internal/domain"
	"mihomo-tui/internal/ui"
	"os"
	"os/exec"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
)

func main() {
	if e := run(os.Args[1:]); e != nil {
		fmt.Fprintln(os.Stderr, "操作未完成：", domain.Redact(e))
		os.Exit(1)
	}
}
func printJSON(v any) error { return json.NewEncoder(os.Stdout).Encode(v) }
func run(args []string) error {
	if len(args) > 0 && (args[0] == "--version" || args[0] == "version") {
		fmt.Println("mihomo-menu " + domain.Version + " (Go)")
		return nil
	}
	if len(args) > 0 && args[0] == "preview" {
		return preview(args[1:])
	}
	if len(args) > 0 && (args[0] == "--classic" || args[0] == "--legacy" || args[0] == "--plain") {
		path := "/usr/local/libexec/mihomo-tui-python-previous/mihomo-control.py"
		cmd := exec.Command(path, args...)
		cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
		return cmd.Run()
	}
	if os.Geteuid() != 0 {
		return errors.New("请运行mihomo-menu启动器验证管理员权限")
	}
	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGTERM, syscall.SIGINT)
	defer cancel()
	opts := backend.Options{}
	if len(args) > 2 && args[0] == "snapshot" {
		flags := flag.NewFlagSet("snapshot", flag.ContinueOnError)
		flags.StringVar(&opts.GeoDBFile, "geo-db", "", "离线IP定位数据库路径（只读）")
		if err := flags.Parse(args[2:]); err != nil {
			return err
		}
		if flags.NArg() > 0 {
			return errors.New("快照参数无效")
		}
	}
	b, e := backend.New(opts)
	if e != nil {
		return e
	}
	if len(args) == 0 || args[0] == "tui" {
		if e = b.Bootstrap(ctx); e != nil {
			_ = b.Close()
			return e
		}
		return ui.Run(b)
	}
	defer b.Close()
	command := args[0]
	value := ""
	if len(args) > 1 {
		value = args[1]
	}
	switch command {
	case "collect":
		return b.Collect(ctx, value == "--once")
	case "snapshot":
		page := 0
		if len(args) > 1 {
			page, _ = strconv.Atoi(args[1])
		}
		s, e := b.Snapshot(ctx, page, nil)
		if e != nil {
			return e
		}
		return printJSON(s)
	case "status":
		s, e := b.Snapshot(ctx, 0, nil)
		if e != nil {
			return e
		}
		fmt.Printf("模式：%v\n当前节点：%v\n核心：%v\n", s["mode"], s["selected"], domain.Obj(s["core"])["state"])
		return nil
	case "list":
		s, e := b.Snapshot(ctx, 1, nil)
		if e != nil {
			return e
		}
		for _, n := range domain.Rows(s["nodes"]) {
			fmt.Printf("%v  %v  %v\n", n["index"], n["name"], n["type"])
		}
		return nil
	case "tun":
		var result domain.Object
		switch value {
		case "prepare":
			result, e = b.TunPrepare(ctx)
		case "confirm":
			result, e = b.TunConfirm(ctx)
		case "rollback":
			pending := len(args) > 2 && args[2] == "--pending-only"
			result, e = b.TunRollback(ctx, pending)
		case "on", "off":
			result, e = b.TunSet(ctx, value == "on")
		case "status", "":
			result, e = b.TunStatus(ctx)
		default:
			return errors.New("TUN操作无效")
		}
		if e != nil {
			return e
		}
		return printJSON(result)
	case "mode":
		r, e := b.Perform(ctx, "mode.set", domain.Object{"mode": value}, nil)
		if e != nil {
			return e
		}
		return printJSON(r)
	case "system-proxy":
		if value == "" || value == "status" {
			s, e := b.Snapshot(ctx, 0, nil)
			if e != nil {
				return e
			}
			return printJSON(s["system_proxy"])
		}
		if value != "on" && value != "off" {
			return errors.New("系统代理操作无效")
		}
		r, e := b.Perform(ctx, "proxy.set", domain.Object{"enabled": value == "on"}, nil)
		if e != nil {
			return e
		}
		return printJSON(r)
	case "test", "test-all", "select":
		s, e := b.Snapshot(ctx, 1, nil)
		if e != nil {
			return e
		}
		group := domain.Str(s["group"])
		name := value
		if value == "" {
			name = domain.Str(s["selected"])
		}
		if index, e := strconv.Atoi(value); e == nil {
			for _, row := range domain.Rows(s["nodes"]) {
				if domain.Int(row["index"]) == index {
					name = domain.Str(row["name"])
				}
			}
		}
		action := "node.test"
		payload := domain.Object{"group": group, "name": name}
		if command == "select" {
			action = "node.select"
		}
		if command == "test-all" {
			action = "nodes.test"
			payload["scope"] = "all"
		}
		r, e := b.Perform(ctx, action, payload, nil)
		if e != nil {
			return e
		}
		return printJSON(r)
	default:
		return errors.New("未知操作；运行mihomo-menu打开界面")
	}
}
func preview(args []string) error {
	f := flag.NewFlagSet("preview", flag.ContinueOnError)
	path := f.String("fixture", "", "公开现场快照JSON")
	size := f.String("size", "120x36", "列x行")
	page := f.Int("page", 1, "页面1–6")
	color := f.Bool("color", false, "强制源稿真彩色用于预览")
	if e := f.Parse(args); e != nil {
		return e
	}
	parts := strings.Split(*size, "x")
	if len(parts) != 2 {
		return errors.New("窗口尺寸无效")
	}
	cols, e := strconv.Atoi(parts[0])
	if e != nil {
		return e
	}
	rows, e := strconv.Atoi(parts[1])
	if e != nil || cols < 1 || rows < 1 || cols > 300 || rows > 100 || *page < 1 || *page > 6 {
		return errors.New("窗口或页面无效")
	}
	raw, e := os.ReadFile(*path)
	if e != nil {
		return e
	}
	var fixture domain.Object
	decoder := json.NewDecoder(strings.NewReader(string(raw)))
	decoder.UseNumber()
	if e = decoder.Decode(&fixture); e != nil {
		return e
	}
	snapshot := fixture
	if snapshots, ok := fixture["snapshots"].([]any); ok {
		backendPages := []int{0, 1, 2, 3, 5, 4}
		index := backendPages[*page-1]
		if index >= len(snapshots) {
			return errors.New("现场快照缺少页面")
		}
		snapshot = domain.Obj(snapshots[index])
	}
	if *color {
		lipgloss.SetColorProfile(termenv.TrueColor)
	}
	fmt.Print(ui.Preview(snapshot, *page-1, cols, rows))
	return nil
}
