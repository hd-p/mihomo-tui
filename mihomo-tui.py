#!/usr/bin/python3
"""Chinese curses controls. Workers only read/test; mutations stay on main thread."""

from contextlib import nullcontext
import curses
import locale
import queue
import re
import sys
import threading
import time
import unicodedata


MODE_ROWS = (("rule", "规则", "按现有规则转发流量"),
             ("global", "全局", "进入 Mihomo 的流量走代理"),
             ("direct", "直连", "进入 Mihomo 的流量直接联网"))
TERMINAL_ESCAPE = re.compile(r"\x1b(?:\[[0-?]*[ -/]*[@-~]|\][^\x07\x1b]*(?:\x07|\x1b\\)|.)")


def safe_text(value):
    """Remove terminal controls and subscription URL labels before rendering."""
    value = TERMINAL_ESCAPE.sub("", str(value))
    if re.search(r"https?://", value, re.I):
        return "[官网链接说明项，链接已隐藏]"
    return "".join(char for char in value if char.isprintable())[:160]


def _clusters(value):
    result = []
    regional = False
    for char in str(value):
        code = ord(char)
        attached = (unicodedata.category(char) in {"Mn", "Me"}
                    or 0x1F3FB <= code <= 0x1F3FF)
        is_regional = 0x1F1E6 <= code <= 0x1F1FF
        if result and (attached or is_regional and regional):
            result[-1] += char
            regional = False
        else:
            result.append(char)
            regional = is_regional
    return result


def _cluster_width(cluster):
    width = 0
    for char in cluster:
        code = ord(char)
        if unicodedata.category(char) in {"Mn", "Me", "Cf", "Cc"}:
            continue
        if 0x1F3FB <= code <= 0x1F3FF:
            continue
        width += 2 if (unicodedata.east_asian_width(char) in {"W", "F"}
                       or 0x1F000 <= code <= 0x1FAFF) else 1
    if "\ufe0f" in cluster or "\u20e3" in cluster:
        width = max(2, width)
    if len(cluster) == 2 and all(0x1F1E6 <= ord(char) <= 0x1F1FF for char in cluster):
        width = 2
    return width


def cell_width(value):
    return sum(_cluster_width(cluster) for cluster in _clusters(value))


def fit_cells(value, limit):
    """Fit whole Chinese/emoji/combining clusters in terminal cells."""
    result, used = [], 0
    for cluster in _clusters(value):
        width = _cluster_width(cluster)
        if used + width > max(0, limit):
            break
        if width or result:
            result.append(cluster)
            used += width
    return "".join(result)


def _error_text(error):
    # Only the adapters' deliberate SafeError messages are fit for display.
    if any(kind.__name__ == "SafeError" for kind in type(error).__mro__):
        return safe_text(error) or "本地操作失败，请刷新状态后重试。"
    return "本地操作失败，请刷新状态后重试。"


class TuiModel:
    """UI state owned by one thread, with queued immutable worker results."""

    def __init__(self, control, system_proxy, tun_manager, clock=time.monotonic):
        self.control, self.system_proxy, self.tun_manager = control, system_proxy, tun_manager
        self.clock = clock
        module = sys.modules.get(type(control).__module__)
        self.printable = getattr(module, "printable", safe_text)
        self.mutation_lock = getattr(module, "mutation_lock", nullcontext)
        self.nodes = []
        self.status = {"mode": "未知", "selected": "", "node_count": 0}
        self.proxy_status = {"enabled": False, "available": False, "mode": "未知"}
        self.tun_status = {"enabled": False, "pending": False, "remaining": 0, "available": False}
        self.tab = 0
        self.cursors = [0, 0, 0]
        self.message = "正在读取本地状态…"
        self.running = True
        self.busy = None
        self._events = queue.Queue()
        self._last_refresh = float("-inf")
        self._refresh_needed = False
        self._epoch = 0
        self._owner = threading.get_ident()
        self._pending_until = None
        self._tun_checked = self.clock()
        self._batch_cancel = None

    def label(self, value):
        return safe_text(self.printable(safe_text(value)))

    @property
    def selected_node(self):
        if self.nodes:
            return self.nodes[min(self.cursors[0], len(self.nodes) - 1)]
        return None

    @property
    def pending(self):
        return bool(self.tun_status.get("pending"))

    @property
    def remaining(self):
        if not self.pending:
            return 0
        if self._pending_until is None:
            return max(0, int(self.tun_status.get("remaining", 0)))
        return max(0, int(self._pending_until - self.clock() + 0.999))

    def _set_tun(self, status):
        self.tun_status = dict(status)
        if self.pending:
            try:
                seconds = max(0, min(90, float(status.get("remaining", 90))))
            except (ValueError, TypeError):
                seconds = 90
            self._pending_until = self.clock() + seconds
        else:
            self._pending_until = None
        self._tun_checked = self.clock()

    def _start(self, kind, operation, data=None):
        if self.busy or not self.running:
            return False
        self.busy = kind
        epoch = self._epoch
        events = self._events
        def worker():
            try:
                result, error = operation(), None
            except Exception as exception:
                result, error = None, _error_text(exception)
            events.put((kind, epoch, result, error, data))
        threading.Thread(target=worker, name="mihomo-tui-read", daemon=True).start()
        return True

    def request_refresh(self, force=False):
        now = self.clock()
        if self.busy or not force and now - self._last_refresh < 0.75:
            return False
        self._last_refresh = now
        self._refresh_needed = False
        def read():
            # Read adapters independently so controller failure still exposes TUN rollback.
            result, errors = {}, []
            for key, read_status in (("proxy", self.system_proxy.status),
                                     ("tun", self.tun_manager.status)):
                try:
                    result[key] = read_status()
                    if not result[key].get("available", True) and result[key].get("message"):
                        errors.append(safe_text(result[key]["message"]))
                except Exception as error:
                    errors.append(_error_text(error))
            try:
                result["nodes"], selected = self.control.nodes()
                result["status"] = self.control.status()
                result["status"]["selected"] = selected
            except Exception as error:
                errors.append(_error_text(error))
            result["errors"] = errors
            return result
        started = self._start("refresh", read)
        if started:
            self.message = "正在刷新本地状态…"
        return started

    def request_test(self, current=False, all_nodes=False):
        if self.busy:
            self.message = "已有读取或测速正在进行，请稍后重试。"
            return False
        if all_nodes:
            self.message = "全部节点测速中… 最多并发 4 个，q 可退出"
            cancel_event = threading.Event()
            started = self._start("all", lambda: self.control.test_all(cancel_event=cancel_event))
            if started:
                self._batch_cancel = cancel_event
            return started
        row = self.selected_node
        if not current and row is None:
            self.message = "没有可测试节点，请先刷新列表。"
            return False
        name = None if current else row["name"]
        self.message = "当前节点测速中…" if current else "选中节点测速中…"
        return self._start("test", lambda: self.control.test(name), name)

    def _replace_nodes(self, incoming):
        focus = self.selected_node["name"] if self.selected_node else self.status.get("selected")
        delays = {row["name"]: (row.get("delay"), row.get("tested", False)) for row in self.nodes}
        self.nodes = []
        for index, item in enumerate(incoming, 1):
            if not isinstance(item, dict) or not isinstance(item.get("name"), str):
                continue
            delay, tested = delays.get(item["name"], (None, False))
            self.nodes.append({"index": index, "name": item["name"], "type": item.get("type", ""),
                               "delay": delay, "tested": tested})
        self._focus(focus)

    def _focus(self, name):
        self.cursors[0] = next((index for index, row in enumerate(self.nodes) if row["name"] == name),
                               min(self.cursors[0], max(0, len(self.nodes) - 1)))

    def drain(self):
        while True:
            try:
                kind, epoch, result, error, data = self._events.get_nowait()
            except queue.Empty:
                break
            self.busy = None
            if kind == "all":
                self._batch_cancel = None
            if error:
                if kind == "test":
                    name = data if data is not None else self.status.get("selected")
                    for row in self.nodes:
                        if row["name"] == name:
                            row.update(delay=None, tested=True)
                self.message = "错误：" + error
            elif kind == "refresh" and epoch == self._epoch:
                if "status" in result:
                    self.status = dict(result["status"])
                    self._replace_nodes(result.get("nodes", []))
                if "proxy" in result:
                    self.proxy_status = dict(result["proxy"])
                if "tun" in result:
                    self._set_tun(result["tun"])
                self.message = ("错误：" + "；".join(result["errors"]) if result["errors"]
                                else "状态已刷新。Enter 选择或切换，测速不改变节点和模式。")
            elif kind == "tun" and epoch == self._epoch:
                was_pending = self.pending
                self._set_tun(result)
                if not result.get("available", True) and result.get("message"):
                    self.message = "错误：" + safe_text(result["message"])
                elif was_pending and not self.pending:
                    self.message = ("TUN 已保留。" if self.tun_status.get("enabled")
                                    else "TUN 确认窗口已结束，已自动恢复。")
            elif kind == "all":
                focus = self.selected_node["name"] if self.selected_node else None
                measured = {item["name"]: item for item in result if isinstance(item, dict)
                            and isinstance(item.get("name"), str)}
                for row in self.nodes:
                    if row["name"] in measured:
                        item = measured[row["name"]]
                        row.update(delay=item.get("delay"), tested=True)
                self.nodes.sort(key=lambda row: (not row.get("tested") or row["delay"] is None,
                                                 row["delay"] if row["delay"] is not None else 0,
                                                 row["index"]))
                self._focus(focus)
                succeeded = sum(item.get("delay") is not None for item in measured.values())
                self.message = "测速完成：成功 %d，失败 %d；按延迟排序，编号不变。" % (
                    succeeded, len(measured) - succeeded)
            elif kind == "test":
                name, delay = result
                for row in self.nodes:
                    if row["name"] == name:
                        row.update(delay=delay, tested=True)
                self.message = "%s：%d ms，节点和模式未改变。" % (self.label(name), delay)
        if self._refresh_needed and not self.busy:
            self.request_refresh()
        if self.pending and not self.busy and self.clock() - self._tun_checked >= 1:
            self._tun_checked = self.clock()
            self._start("tun", self.tun_manager.status)

    def _mutate(self, action):
        if threading.get_ident() != self._owner:
            raise RuntimeError("UI mutation must run on its main thread")
        self._epoch += 1
        try:
            action()
        except Exception as error:
            self.message = "错误：" + _error_text(error)

    def _rollback(self):
        try:
            self._epoch += 1
            self._set_tun(self.tun_manager.rollback())
            if self.pending:
                self.message = "TUN 回滚尚未完成，请重试。"
                return False
            self.message = "TUN 已恢复之前的状态。"
            return True
        except Exception as error:
            self.message = "错误：" + _error_text(error)
            return False

    def _activate(self):
        if self.tab == 0:
            row = self.selected_node
            if row is None:
                self.message = "没有可选节点，请先刷新。"
                return
            with self.mutation_lock():
                name = self.control.select(row["name"])
            self.status["selected"] = name
            self.message = "已选择：" + self.label(name)
        elif self.tab == 1:
            mode = MODE_ROWS[self.cursors[1]][0]
            with self.mutation_lock():
                self.status["mode"] = self.control.set_mode(mode)
            self.message = "已切换为%s模式。" % MODE_ROWS[self.cursors[1]][1]
        elif self.cursors[2] == 0:
            if not self.proxy_status.get("available"):
                self.message = safe_text(self.proxy_status.get("message")
                                         or "系统代理不可用，请检查桌面会话。")
                return
            self.proxy_status = dict(self.system_proxy.set_enabled(not self.proxy_status.get("enabled")))
            self.message = "系统代理已%s。" % ("开启" if self.proxy_status.get("enabled") else "关闭")
        else:
            if not self.tun_status.get("available"):
                self.message = safe_text(self.tun_status.get("message")
                                         or "TUN 不可用，请检查安装与服务权限。")
                return
            self._set_tun(self.tun_manager.set_enabled(not self.tun_status.get("enabled")))
            self.message = ("请确认连接正常：Enter 保留 TUN，Esc 回滚。" if self.pending
                            else "TUN 已%s。" % ("开启" if self.tun_status.get("enabled") else "关闭"))

    def handle_key(self, key):
        if key in (ord("q"), ord("Q")):
            self._cancel_batch()
            if not self.pending or self._rollback():
                self.running = False
            return
        if key == curses.KEY_RESIZE or key == -1:
            return
        if self.pending:
            if key in (10, 13, curses.KEY_ENTER):
                def confirm():
                    self._set_tun(self.tun_manager.confirm())
                    self.message = "TUN 已保留。" if not self.pending else "TUN 仍待确认，请重试。"
                self._mutate(confirm)
            elif key == 27:
                self._rollback()
            else:
                self.message = "TUN 待确认：Enter 保留，Esc 回滚，q 回滚后退出。"
            return
        if key in (curses.KEY_LEFT, curses.KEY_BTAB):
            self.tab = (self.tab - 1) % 3
        elif key in (curses.KEY_RIGHT, 9):
            self.tab = (self.tab + 1) % 3
        elif key in (curses.KEY_UP, ord("k"), curses.KEY_DOWN, ord("j")):
            count = len(self.nodes) if self.tab == 0 else 3 if self.tab == 1 else 2
            step = -1 if key in (curses.KEY_UP, ord("k")) else 1
            self.cursors[self.tab] = min(max(0, self.cursors[self.tab] + step), max(0, count - 1))
        elif key in (10, 13, curses.KEY_ENTER):
            self._mutate(self._activate)
        elif key in (ord("r"), ord("R")):
            if not self.request_refresh():
                self.message = "刷新正在进行或请求过快，请稍后重试。"
        elif key in (ord("t"), ord("T")):
            self.request_test()
        elif key in (ord("c"), ord("C")):
            self.request_test(current=True)
        elif key in (ord("a"), ord("A")):
            self.request_test(all_nodes=True)

    def _cancel_batch(self):
        if self._batch_cancel is not None:
            self._batch_cancel.set()

    def close(self):
        """Interrupted screen sessions must relinquish unconfirmed TUN changes."""
        self._cancel_batch()
        if self.pending:
            return self._rollback()
        return True


def _mono_theme():
    return {"base": 0, "surface": 0, "raised": curses.A_REVERSE,
            "muted": curses.A_DIM, "muted_surface": curses.A_DIM,
            "border": curses.A_DIM, "coral": curses.A_BOLD,
            "nav": curses.A_BOLD | curses.A_REVERSE, "healthy": curses.A_BOLD,
            "healthy_surface": curses.A_BOLD, "healthy_raised": curses.A_BOLD | curses.A_REVERSE,
            "muted_raised": curses.A_REVERSE, "coral_raised": curses.A_BOLD | curses.A_REVERSE}


def init_theme(terminal=curses):
    """Initialize bounded color pairs once; never rewrite the terminal palette."""
    fallback = _mono_theme()
    try:
        if not terminal.has_colors():
            return fallback
        terminal.start_color()
        colors, pairs = terminal.COLORS, terminal.COLOR_PAIRS
        if colors < 8 or pairs <= len(fallback):
            return fallback
        if colors >= 256:
            background, surface, raised = 233, 235, 236
            text, muted, border, coral, healthy = 255, 246, 237, 203, 78
        else:
            background = surface = terminal.COLOR_BLACK
            raised = terminal.COLOR_WHITE
            text = muted = border = terminal.COLOR_WHITE
            coral, healthy = terminal.COLOR_RED, terminal.COLOR_GREEN
        palette = (("base", text, background), ("surface", text, surface),
                   ("raised", background if colors < 256 else text, raised),
                   ("muted", muted, background), ("border", border, background),
                   ("coral", coral, background), ("nav", background, coral),
                   ("healthy", healthy, background), ("healthy_surface", healthy, surface),
                   ("healthy_raised", healthy if colors >= 256 else background, raised),
                   ("muted_raised", muted if colors >= 256 else background, raised),
                   ("coral_raised", coral, raised), ("muted_surface", muted, surface))
        result = {}
        for pair, (role, foreground, back) in enumerate(palette, 1):
            terminal.init_pair(pair, foreground, back)
            result[role] = terminal.color_pair(pair)
        result["nav"] |= curses.A_BOLD
        return result
    except (curses.error, AttributeError, ValueError):
        return fallback


def _short(value, width):
    value = safe_text(value)
    if cell_width(value) <= max(0, width):
        return value
    return fit_cells(value, max(0, width - 1)) + ("…" if width > 0 else "")


def draw(screen, model, theme=None):
    """Render the Stitch design with real model values and cell-based geometry."""
    theme = theme or _mono_theme()
    rows, cols = screen.getmaxyx()
    if hasattr(screen, "bkgd"):
        try:
            screen.bkgd(" ", theme["base"])
        except curses.error:
            pass
    screen.erase()

    def put(y, x, text, role="base", width=None, bold=False):
        if not (0 <= y < rows - 1 and 0 <= x < cols - 1):
            return
        limit = min(cols - x - 1, width if width is not None else cols)
        if limit <= 0:
            return
        value = fit_cells(safe_text(text), limit)
        if not value:
            return
        try:
            screen.addstr(y, x, value, theme[role] | (curses.A_BOLD if bold else 0))
        except curses.error:
            pass  # A resize may invalidate coordinates between getmaxyx and addstr.

    def fill(y, x, height, width, role="base"):
        for line in range(max(0, y), min(rows - 1, y + height)):
            left = max(0, x)
            length = min(cols - 1, x + width) - left
            if length > 0:
                try:
                    screen.addstr(line, left, " " * length, theme[role])
                except curses.error:
                    pass

    def box(y, x, height, width, title="", role="surface", focused=False):
        if height < 3 or width < 4:
            return
        fill(y, x, height, width, role)
        border = "coral" if focused else "border"
        put(y, x, "╭" + "─" * (width - 2) + "╮", border, width)
        put(y + height - 1, x, "╰" + "─" * (width - 2) + "╯", border, width)
        for line in range(y + 1, y + height - 1):
            put(line, x, "│", border, 1)
            put(line, x + width - 1, "│", border, 1)
        if title:
            put(y, x + 2, " " + _short(title, width - 6) + " ",
                "coral" if focused else "muted", width - 4, True)

    def setting_value(status, tun=False):
        if tun and model.pending:
            return "待确认 %d 秒" % model.remaining
        if not status.get("available"):
            return "读取中" if model.busy == "refresh" and not model.nodes else "不可用"
        return "开启" if status.get("enabled") else "关闭"

    def refresh():
        try:
            screen.refresh()
        except curses.error:
            pass

    fill(0, 0, rows - 1, cols - 1)
    if cols < 60 or rows < 15:
        put(0, 0, "Mihomo · 终端过小", bold=True)
        put(1, 0, "至少 60 列 × 15 行；q 退出", "muted")
        if model.pending:
            put(2, 0, "TUN 待确认：%d 秒后自动回滚" % model.remaining, "coral", bold=True)
            put(3, 0, model.message)
            put(4, 0, "Enter 保留 | Esc 撤销", bold=True)
            put(5, 0, "q 撤销后退出", "muted")
        refresh()
        return

    wide = cols >= 105 and rows >= 24
    standard = cols >= 80 and rows >= 24
    compact = not standard
    rail = 14 if wide else 9 if standard else 0
    left = rail + 2 if rail else 1
    width = cols - left - 2 if rail else cols - 2
    body_top = 8 if wide else 10 if standard else 4
    body_bottom = rows - 6 if standard else rows - 5
    labels = ("代理", "出站", "网络")
    mode = dict((code, name) for code, name, _description in MODE_ROWS).get(model.status.get("mode"), "未知")
    current_name = model.status.get("selected") or ("读取中" if model.busy else "未选择")
    current = next((row for row in model.nodes if row["name"] == model.status.get("selected")), None)
    proxy_value = setting_value(model.proxy_status)
    tun_value = setting_value(model.tun_status, tun=True)

    if rail:
        fill(0, 0, rows - 2, rail, "surface")
        put(1, 1, "Mihomo", "surface", rail - 2, True)
        for line in range(rows - 2):
            put(line, rail, "│", "border", 1)
        for index, label in enumerate(labels):
            y = 4 + index * 2
            role = "nav" if index == model.tab else "muted_surface"
            fill(y, 1, 1, rail - 2, role)
            put(y, 1, ("▸ " if index == model.tab else "  ") + label, role, rail - 2, True)
        put(rows - 4, 1, "Tab 切页", "muted_surface", rail - 2)
        put(rows - 3, 1, "q 退出", "muted_surface", rail - 2)
        put(1, left, labels[model.tab], bold=True)
        if wide:
            put(1, left + width - 33, "a 全部测速  t 测选中  r 刷新", "coral", 33)
        else:
            put(1, left + width - 16, "r 刷新  q 退出", "muted", 16)

    if wide:
        small = 18
        card_widths = (width - small * 3 - 6, small, small, small)
        values = (model.label(current_name), mode, proxy_value, tun_value)
        titles = ("当前节点", "出站模式", "系统代理", "TUN")
        x = left
        for index, (card_width, title, value) in enumerate(zip(card_widths, titles, values)):
            box(3, x, 4, card_width, title)
            role = "healthy_surface" if index == 0 and current or index > 1 and value == "开启" else "surface"
            if index == 3 and model.pending:
                role = "coral"
            put(4, x + 2, _short(value, card_width - 4), role, card_width - 4, True)
            extra = (model.label(current["type"]) if current else "未选择可用节点") if index == 0 else (
                model.status.get("mode", "未知") if index == 1 else
                "桌面应用" if index == 2 else "虚拟网卡")
            if index == 0 and model.status.get("selected_is_metadata"):
                extra = "说明项，非代理节点"
            put(5, x + 2, _short(extra, card_width - 4), "surface", card_width - 4)
            x += card_width + 2
    elif standard:
        box(3, left, 3, width, "当前节点")
        put(4, left + 2, _short(model.label(current_name), width - 4), "surface", width - 4, True)
        card_width = (width - 4) // 3
        x = left
        for index, (title, value) in enumerate((("出站模式", mode), ("系统代理", proxy_value), ("TUN", tun_value))):
            size = width - (x - left) if index == 2 else card_width
            box(6, x, 3, size, title)
            put(7, x + 2, value, "surface", size - 4, True)
            x += size + 2
    else:
        put(0, left, "Mihomo · " + labels[model.tab], bold=True)
        put(1, left, "当前：" + model.label(current_name), width=width)
        put(2, left, "出站 %s · 系统代理 %s · TUN %s" % (mode, proxy_value, tun_value), "muted", width)
        x = left
        for index, label in enumerate(labels):
            value = "[ %s ]" % label if index == model.tab else "  %s  " % label
            put(3, x, value, "nav" if index == model.tab else "muted")
            x += cell_width(value) + 2

    frame_height = body_bottom - body_top + 1
    if model.tab == 0:
        box(body_top, left, frame_height, width, "节点列表 · %d" % len(model.nodes), "base")
        number_x, name_x = left + 3, left + 10
        current_x = left + width - 6
        delay_x = current_x - 11
        protocol_x = delay_x - 13 if width >= 64 else None
        name_width = (protocol_x or delay_x) - name_x - 2
        header = body_top + 1
        put(header, number_x, "原编号", "muted", 7)
        put(header, name_x, "节点", "muted", name_width)
        if protocol_x is not None:
            put(header, protocol_x, "协议", "muted", 12)
        put(header, delay_x, "延迟", "muted", 10)
        put(header, current_x, "当前", "muted", 4)
        visible = max(1, frame_height - 3)
        cursor = model.cursors[0]
        start = max(0, min(cursor - visible // 2, max(0, len(model.nodes) - visible)))
        for offset, node in enumerate(model.nodes[start:start + visible]):
            index = start + offset
            y = body_top + 2 + offset
            focused = index == cursor
            role = "raised" if focused else "base"
            muted_role = "muted_raised" if focused else "muted"
            healthy_role = "healthy_raised" if focused else "healthy"
            fill(y, left + 1, 1, width - 2, role)
            if focused:
                put(y, left + 1, "▸", "coral_raised", 1, True)
            put(y, number_x, "%02d" % node["index"], muted_role, 7)
            put(y, name_x, _short(model.label(node["name"]), name_width), role, name_width, focused)
            if protocol_x is not None:
                put(y, protocol_x, _short(model.label(node["type"]), 12), role, 12)
            delay = ("%d ms" % node["delay"] if node.get("delay") is not None else
                     "失败/超时" if node.get("tested") else "未测")
            delay_role = healthy_role if node.get("delay") is not None and node["delay"] <= 100 else (
                muted_role if node.get("delay") is None else role)
            put(y, delay_x, delay, delay_role, 10)
            if node["name"] == model.status.get("selected"):
                put(y, current_x + 1, "✓", healthy_role, 1, True)
        if not model.nodes:
            put(body_top + 2, left + 2, "没有可选节点；r 刷新或先应用有效订阅。", "muted", width - 4)
    elif model.tab == 1:
        box(body_top, left, frame_height, width, "出站模式", "base")
        roomy = frame_height >= 16
        for index, (code, name, description) in enumerate(MODE_ROWS):
            focused = index == model.cursors[1]
            y = body_top + (2 if roomy else 1 if compact else 2) + index * (5 if roomy else 2)
            role = "raised" if focused else "surface" if roomy else "base"
            if roomy:
                box(y - 1, left + 2, 4, width - 4, name, role, focused)
                x = left + 4
            else:
                fill(y, left + 1, 1, width - 2, role)
                x = left + 2
            if focused:
                put(y, x, "▸", "coral_raised", 1, True)
            put(y, x + 2, "%s (%s)" % (name, code), role, width - 22, focused)
            if code == model.status.get("mode"):
                put(y, left + width - 14, "✓ 当前", "healthy_raised" if focused else
                    "healthy_surface" if roomy else "healthy", 10, True)
            if y + 1 < body_bottom:
                put(y + 1, x, description, "muted_raised" if focused else
                    "muted_surface" if roomy else "muted", width - 6)
    else:
        box(body_top, left, frame_height, width, "网络设置", "base")
        roomy = frame_height >= 16
        for index, (name, status) in enumerate((("系统代理", model.proxy_status), ("TUN", model.tun_status))):
            focused = index == model.cursors[2]
            y = body_top + 2 + index * (8 if roomy else 2 if compact else 3)
            role = "raised" if focused else "surface" if roomy else "base"
            value = setting_value(status, tun=index == 1)
            detail = (safe_text(status.get("message")) if status.get("message")
                      else "仅设置桌面会话代理" if index == 0 else "开启后需确认；90 秒未确认自动恢复")
            if roomy:
                box(y - 1, left + 2, 6, width - 4, name, role, focused)
                x = left + 4
            else:
                fill(y, left + 1, 1, width - 2, role)
                x = left + 2
            if focused:
                put(y, x, "▸", "coral_raised", 1, True)
            put(y, x + 2, "%s：%s  %s" % (name, value,
                "Enter 切换" if status.get("available") else "不可用"), role, width - 8, focused)
            put(y + 1, x, detail, "muted_raised" if focused else
                "muted_surface" if roomy else "muted", width - 6)
            if roomy:
                put(y + 2, x, "保持当前节点与出站模式", "muted_raised" if focused else "muted_surface", width - 6)

    detail_row = rows - 5 if standard else rows - 4
    message_row = rows - 4 if standard else rows - 3
    keys_row = rows - 3 if standard else rows - 2
    detail = ("原编号 %d · %s · %d/%d · ▸ 焦点  ✓ 当前" % (model.selected_node["index"],
              model.label(model.selected_node["type"]), model.cursors[0] + 1, len(model.nodes))
              if model.tab == 0 and model.selected_node else
              "切换出站模式不会选择其他节点" if model.tab == 1 else "Enter 切换选中的网络设置")
    put(detail_row, left, detail, "muted", width)
    put(message_row, left, model.message, "coral" if "错误" in model.message or "失败" in model.message else "base", width)
    keys = "↑↓ j/k  Enter 应用  Tab 切页  t/c/a 测速  r 刷新  q 退出"
    if model.pending:
        overlay_height = min(7, frame_height)
        overlay_width = min(76, width)
        overlay_x = left + (width - overlay_width) // 2
        overlay_y = body_top + (frame_height - overlay_height) // 2
        box(overlay_y, overlay_x, overlay_height, overlay_width, "TUN 待确认", "raised", True)
        put(overlay_y + 1, overlay_x + 2, "剩余 %d 秒，未确认将自动回滚" % model.remaining,
            "coral_raised", overlay_width - 4, True)
        put(overlay_y + 2, overlay_x + 2, model.message, "raised", overlay_width - 4)
        put(overlay_y + 3, overlay_x + 2, "Enter 保留  Esc 撤销  q 撤销后退出", "raised", overlay_width - 4, True)
        if overlay_height >= 7:
            put(overlay_y + 5, overlay_x + 2, "确认连接正常后再保留。", "muted_raised", overlay_width - 4)
        keys = "Enter 保留  Esc 撤销  q 撤销后退出"
    put(keys_row, left, keys, "muted", width)
    if standard:
        state = " · 读取/测速中…" if model.busy else " · 测速不会自动切换节点"
        put(rows - 2, left, "%d 个节点%s" % (len(model.nodes), state), "muted", width)
    refresh()


def run_tui(control, system_proxy, tun_manager):
    """Run the UI; return an exit code without leaking adapter diagnostics."""
    model = TuiModel(control, system_proxy, tun_manager)
    result = 0
    try:
        locale.setlocale(locale.LC_ALL, "")
        def screen_main(screen):
            try:
                curses.curs_set(0)
            except curses.error:
                pass
            screen.keypad(True)
            screen.timeout(100)
            if hasattr(curses, "set_escdelay"):
                curses.set_escdelay(30)
            theme = init_theme()
            model.request_refresh(force=True)
            while model.running:
                model.drain()
                draw(screen, model, theme=theme)
                model.handle_key(screen.getch())
        curses.wrapper(screen_main)
    except (KeyboardInterrupt, EOFError):
        result = 130
    except Exception:
        result = 1
    finally:
        if not model.close():
            result = 1
    if result == 1:
        print("错误：终端界面未完成，请检查终端或刷新本地状态。", file=sys.stderr)
    return result
