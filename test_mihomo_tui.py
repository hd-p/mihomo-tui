"""Local model/render tests; adapters are synthetic and never use a network."""

import curses
import importlib.util
from pathlib import Path
import threading
import time
import unittest


HELPER = Path(__file__).with_name("mihomo-tui.py")
SPEC = importlib.util.spec_from_file_location("test_tui_helper", HELPER) if HELPER.exists() else None
MODULE = importlib.util.module_from_spec(SPEC) if SPEC else None
if MODULE is not None:
    SPEC.loader.exec_module(MODULE)


class SafeError(Exception):
    pass


class SyntheticControl:
    def __init__(self):
        self.entries = [{"name": "香港甲", "type": "VLESS"},
                        {"name": "美国乙", "type": "Trojan"},
                        {"name": "日本丙", "type": "Shadowsocks"}]
        self.selected = "香港甲"
        self.mode = "rule"
        self.delays = {"香港甲": 180, "美国乙": None, "日本丙": 35}
        self.mutation_threads = []
        self.read_threads = []
        self.gate = None
        self.started = threading.Event()
        self.error = None
        self.tested = None

    def nodes(self):
        self.read_threads.append(threading.get_ident())
        self.started.set()
        if self.gate is not None:
            self.gate.wait(3)
        if self.error is not None:
            raise self.error
        return [dict(item) for item in self.entries], self.selected

    def status(self):
        return {"mode": self.mode, "selected": self.selected, "node_count": 3,
                "selected_is_metadata": False, "tun_enabled": False}

    def select(self, value):
        self.mutation_threads.append(threading.get_ident())
        if value not in {item["name"] for item in self.entries}:
            raise SafeError("节点无效。")
        self.selected = value
        return value

    def set_mode(self, mode):
        self.mutation_threads.append(threading.get_ident())
        self.mode = mode
        return mode

    def test(self, value=None):
        self.tested = self.selected if value is None else value
        if self.delays[self.tested] is None:
            raise SafeError("延迟测试失败或超时。")
        return self.tested, self.delays[self.tested]

    def test_all(self, cancel_event=None):
        return [{"index": 3, "name": "日本丙", "delay": 35},
                {"index": 1, "name": "香港甲", "delay": 180},
                {"index": 2, "name": "美国乙", "delay": None}]


class SyntheticProxy:
    def __init__(self):
        self.enabled = False
        self.available = True
        self.changes = 0

    def status(self):
        return {"enabled": self.enabled, "available": self.available,
                "mode": "manual" if self.enabled else "none"}

    def set_enabled(self, enabled):
        self.enabled = enabled
        self.changes += 1
        return self.status()


class SyntheticTun:
    def __init__(self):
        self.enabled = False
        self.pending = False
        self.available = True
        self.remaining = 0
        self.changes = 0
        self.rollbacks = 0
        self.confirmations = 0

    def status(self):
        return {"enabled": self.enabled, "pending": self.pending,
                "remaining": self.remaining, "available": self.available}

    def set_enabled(self, enabled):
        self.enabled = enabled
        self.pending = enabled
        self.remaining = 90 if enabled else 0
        self.changes += 1
        return self.status()

    def confirm(self):
        self.pending = False
        self.remaining = 0
        self.confirmations += 1
        return self.status()

    def rollback(self):
        self.enabled = False
        self.pending = False
        self.remaining = 0
        self.rollbacks += 1
        return self.status()


class Screen:
    def __init__(self, rows=15, cols=60):
        self.rows, self.cols = rows, cols
        self.writes = []
        self.styles = []

    def getmaxyx(self):
        return self.rows, self.cols

    def erase(self):
        self.writes = []
        self.styles = []

    def addstr(self, y, x, text, *_attrs):
        if y < 0 or y >= self.rows or x < 0 or x + MODULE.cell_width(text) >= self.cols:
            raise AssertionError("render escaped screen bounds")
        self.writes.append((y, x, text))
        self.styles.append((y, x, text, _attrs[0] if _attrs else 0))

    def refresh(self):
        pass

    def row_text(self, row):
        return " ".join(text for y, _x, text in self.writes if y == row)


class ColorTerminal:
    """Bounded terminal palette; no real terminal initialization is performed."""

    COLOR_BLACK, COLOR_RED, COLOR_GREEN, COLOR_WHITE = 0, 1, 2, 7

    def __init__(self, colors=256, available=True, fail=False):
        self.COLORS = colors
        self.COLOR_PAIRS = 64
        self.available = available
        self.fail = fail
        self.pairs = []

    def has_colors(self):
        return self.available

    def start_color(self):
        if self.fail:
            raise curses.error("synthetic unsupported palette")

    def init_pair(self, pair, foreground, background):
        if not (0 < pair < self.COLOR_PAIRS and 0 <= foreground < self.COLORS
                and 0 <= background < self.COLORS):
            raise AssertionError("invalid terminal palette index")
        self.pairs.append((pair, foreground, background))

    def color_pair(self, pair):
        return pair << 8

    def init_color(self, *_args):
        raise AssertionError("theme must not modify the user's terminal palette")


class TuiTests(unittest.TestCase):
    def setUp(self):
        self.assertIsNotNone(MODULE, "mihomo-tui.py is missing")
        self.control = SyntheticControl()
        self.proxy = SyntheticProxy()
        self.tun = SyntheticTun()
        self.model = MODULE.TuiModel(self.control, self.proxy, self.tun)

    def settle(self):
        deadline = time.monotonic() + 2
        while self.model.busy and time.monotonic() < deadline:
            self.model.drain()
            time.sleep(0.002)
        self.model.drain()
        self.assertFalse(self.model.busy, "local worker did not finish")

    def load(self):
        self.assertTrue(self.model.request_refresh(force=True))
        self.settle()

    def test_open_and_close_leave_existing_settings_unchanged(self):
        self.tun.enabled = True
        self.load()
        self.model.handle_key(ord("q"))
        self.assertFalse(self.model.running)
        self.assertEqual((self.control.selected, self.control.mode), ("香港甲", "rule"))
        self.assertEqual((self.proxy.changes, self.tun.changes, self.tun.rollbacks), (0, 0, 0))
        self.assertTrue(self.tun.enabled)

    def test_all_results_sort_without_changing_original_node_numbers(self):
        self.load()
        self.model.handle_key(ord("a"))
        self.settle()
        self.assertEqual([(row["index"], row["name"], row["delay"]) for row in self.model.nodes],
                         [(3, "日本丙", 35), (1, "香港甲", 180), (2, "美国乙", None)])
        self.assertEqual(self.control.selected, "香港甲")
        self.assertEqual(self.control.mode, "rule")

    def test_enter_after_sorted_tests_selects_the_displayed_node_by_name(self):
        self.load()
        self.model.handle_key(ord("a"))
        self.settle()
        self.model.handle_key(curses.KEY_UP)
        self.model.handle_key(10)
        self.assertEqual(self.control.selected, "日本丙")
        self.assertEqual(self.control.mutation_threads, [threading.get_ident()])

    def test_selected_and_current_delay_tests_target_distinct_nodes(self):
        self.load()
        self.model.handle_key(ord("j"))
        self.model.handle_key(ord("t"))
        self.settle()
        self.assertEqual(self.control.tested, "美国乙")
        self.assertIn("失败", self.model.message)
        self.model.handle_key(ord("c"))
        self.settle()
        self.assertEqual(self.control.tested, "香港甲")
        self.assertEqual(self.control.selected, "香港甲")

    def test_modes_and_settings_use_keyboard_navigation(self):
        self.load()
        self.model.handle_key(9)
        self.model.handle_key(curses.KEY_DOWN)
        self.model.handle_key(10)
        self.assertEqual(self.control.mode, "global")
        self.assertEqual(self.control.mutation_threads, [threading.get_ident()])
        self.model.handle_key(curses.KEY_RIGHT)
        self.model.handle_key(10)
        self.assertTrue(self.proxy.enabled)
        self.model.handle_key(curses.KEY_LEFT)
        self.assertEqual(self.model.tab, 1)

    def test_tun_modal_requires_confirmation_and_blocks_other_mutations(self):
        self.load()
        self.model.handle_key(9)
        self.model.handle_key(9)
        self.model.handle_key(ord("j"))
        self.model.handle_key(10)
        self.assertTrue(self.tun.pending)
        self.model.handle_key(curses.KEY_LEFT)
        self.model.handle_key(ord("j"))
        self.assertEqual((self.proxy.changes, len(self.control.mutation_threads)), (0, 0))
        self.model.handle_key(10)
        self.assertTrue(self.tun.enabled)
        self.assertFalse(self.tun.pending)
        self.assertEqual(self.tun.confirmations, 1)
        self.model.handle_key(ord("q"))
        self.assertEqual(self.tun.rollbacks, 0)

    def test_escape_and_quit_rollback_only_pending_tun(self):
        for key in (27, ord("q")):
            with self.subTest(key=key):
                self.tun.enabled = self.tun.pending = True
                self.model.tun_status = self.tun.status()
                self.model.handle_key(key)
                self.assertFalse(self.tun.enabled)
                self.assertFalse(self.tun.pending)
        self.assertEqual(self.tun.rollbacks, 2)

    def test_pending_rollback_failure_keeps_ui_open_for_retry(self):
        self.tun.enabled = self.tun.pending = True
        self.model.tun_status = self.tun.status()
        def fail():
            raise SafeError("恢复失败，请重试。")
        self.tun.rollback = fail
        self.model.handle_key(ord("q"))
        self.assertTrue(self.model.running)
        self.assertTrue(self.model.tun_status["pending"])
        self.assertIn("失败", self.model.message)

    def test_quit_is_responsive_while_a_read_waits(self):
        self.control.gate = threading.Event()
        self.assertTrue(self.model.request_refresh(force=True))
        self.assertTrue(self.control.started.wait(0.5))
        began = time.monotonic()
        self.model.handle_key(ord("q"))
        self.assertLess(time.monotonic() - began, 0.1)
        self.assertFalse(self.model.running)
        self.assertNotEqual(self.control.read_threads[0], threading.get_ident())
        self.control.gate.set()

    def test_repeated_refresh_does_not_create_more_workers(self):
        self.control.gate = threading.Event()
        self.assertTrue(self.model.request_refresh())
        self.assertTrue(self.control.started.wait(0.5))
        for _ in range(20):
            self.assertFalse(self.model.request_refresh())
        self.assertEqual(len(self.control.read_threads), 1)
        self.control.gate.set()
        self.settle()
        self.assertFalse(self.model.request_refresh())

    def test_unknown_exception_never_exposes_credentials(self):
        self.control.error = RuntimeError("Bearer synthetic-secret https://private.invalid/sub")
        self.load()
        self.assertNotIn("synthetic-secret", self.model.message)
        self.assertNotIn("private.invalid", self.model.message)
        self.assertIn("失败", self.model.message)

    def test_labels_and_unicode_truncation_are_safe_in_cells(self):
        self.assertEqual(MODULE.safe_text("甲\x1b\x07\n乙\u202e"), "甲乙")
        self.assertNotIn("private.invalid", MODULE.safe_text("https://private.invalid/sub"))
        self.assertEqual(MODULE.cell_width("A中🚀e\u0301"), 6)
        self.assertEqual(MODULE.fit_cells("A中🚀e\u0301", 4), "A中")
        self.assertEqual(MODULE.fit_cells("e\u0301x", 1), "e\u0301")

    def test_chinese_and_emoji_render_within_small_and_resized_screens(self):
        self.control.entries[0]["name"] = "香港🚀" * 45 + "\x1b\n"
        self.load()
        for size in ((15, 60), (24, 80), (8, 35), (2, 2)):
            with self.subTest(size=size):
                screen = Screen(*size)
                MODULE.draw(screen, self.model)
                self.assertTrue(screen.writes)
                self.assertFalse(any("\x1b" in text or "\n" in text for _y, _x, text in screen.writes))

    def test_unavailable_setting_cannot_mutate(self):
        self.proxy.available = False
        self.load()
        self.model.handle_key(9)
        self.model.handle_key(9)
        self.model.handle_key(10)
        self.assertFalse(self.proxy.enabled)
        self.assertEqual(self.proxy.changes, 0)
        self.assertIn("不可用", self.model.message)

    def test_pending_status_poll_updates_after_external_auto_rollback(self):
        now = [100.0]
        self.model = MODULE.TuiModel(self.control, self.proxy, self.tun, clock=lambda: now[0])
        self.tun.enabled = self.tun.pending = True
        self.tun.remaining = 90
        self.load()
        self.assertTrue(self.model.pending)
        now[0] += 2
        self.tun.enabled = self.tun.pending = False
        self.tun.remaining = 0
        self.model.drain()
        self.settle()
        self.assertFalse(self.model.pending)
        self.assertFalse(self.model.tun_status["enabled"])

    def test_stale_pending_poll_cannot_reopen_confirmed_modal(self):
        now = [100.0]
        self.model = MODULE.TuiModel(self.control, self.proxy, self.tun, clock=lambda: now[0])
        self.tun.enabled = self.tun.pending = True
        self.tun.remaining = 90
        self.load()
        now[0] += 2
        gate = threading.Event()
        started = threading.Event()
        original = self.tun.status
        def delayed_status():
            snapshot = original()
            started.set()
            gate.wait(2)
            return snapshot
        self.tun.status = delayed_status
        self.model.drain()
        self.assertTrue(started.wait(0.5))
        self.tun.status = original
        self.model.handle_key(10)
        gate.set()
        self.settle()
        self.assertFalse(self.model.pending)
        self.assertTrue(self.model.tun_status["enabled"])

    def test_pending_modal_keeps_rollback_error_visible(self):
        self.load()
        self.tun.enabled = self.tun.pending = True
        self.model.tun_status = self.tun.status()
        def fail():
            raise SafeError("恢复失败，请重试。")
        self.tun.rollback = fail
        self.model.handle_key(27)
        for size in ((15, 60), (8, 35)):
            with self.subTest(size=size):
                screen = Screen(*size)
                MODULE.draw(screen, self.model)
                self.assertTrue(any("恢复失败" in text for _y, _x, text in screen.writes))

    def test_unavailable_adapter_reason_is_displayed_and_sanitized(self):
        self.proxy.available = False
        self.tun.available = False
        self.proxy.status = lambda: {"enabled": False, "available": False, "mode": "unknown",
                                     "message": "桌面会话尚未启动。\x1b[31m\n"}
        self.tun.status = lambda: {"enabled": False, "pending": False, "remaining": 0,
                                   "available": False, "message": "TUN 服务权限未安装。\x07"}
        self.load()
        self.assertIn("桌面会话尚未启动", self.model.message)
        self.assertIn("TUN 服务权限未安装", self.model.message)
        self.assertNotIn("\x1b", self.model.message)
        self.assertNotIn("\n", self.model.message)
        self.model.tab = 2
        screen = Screen()
        MODULE.draw(screen, self.model)
        text = " ".join(item[2] for item in screen.writes)
        self.assertIn("桌面会话尚未启动", text)
        self.assertIn("TUN 服务权限未安装", text)
        self.model.handle_key(10)
        self.assertIn("桌面会话尚未启动", self.model.message)
        self.model.handle_key(ord("j"))
        self.model.handle_key(10)
        self.assertIn("TUN 服务权限未安装", self.model.message)
        self.assertEqual((self.proxy.changes, self.tun.changes), (0, 0))

    def test_quit_and_close_signal_batch_cancellation_before_more_requests_start(self):
        class CancellableControl(SyntheticControl):
            def __init__(self):
                super().__init__()
                self.cancel_event = None
                self.batch_started = threading.Event()
                self.release = threading.Event()
                self.launched = []

            def test_all(self, cancel_event=None):
                self.cancel_event = cancel_event
                completed = []
                for index in range(1, 21):
                    if cancel_event is not None and cancel_event.is_set():
                        break
                    self.launched.append(index)
                    self.batch_started.set()
                    self.release.wait(2)
                    completed.append({"index": index, "name": "节点%d" % index, "delay": 10})
                return completed

        for action in ("quit", "close"):
            with self.subTest(action=action):
                control = CancellableControl()
                model = MODULE.TuiModel(control, self.proxy, self.tun)
                self.assertTrue(model.request_test(all_nodes=True))
                self.assertTrue(control.batch_started.wait(0.5))
                try:
                    began = time.monotonic()
                    if action == "quit":
                        model.handle_key(ord("q"))
                        self.assertFalse(model.running)
                    else:
                        self.assertTrue(model.close())
                    self.assertLess(time.monotonic() - began, 0.1)
                    self.assertIsNotNone(control.cancel_event, "batch received no cancellation event")
                    self.assertTrue(control.cancel_event.is_set(), "batch cancellation was not signaled")
                finally:
                    control.release.set()
                self.model = model
                self.settle()
                self.assertEqual(control.launched, [1], "unstarted requests ran after UI exit")

    def test_redesign_keeps_navigation_real_summary_and_original_indices_visible(self):
        self.load()
        for size in ((36, 120), (24, 80), (15, 60)):
            for tab in range(3):
                with self.subTest(size=size, tab=tab):
                    self.model.tab = tab
                    screen = Screen(*size)
                    MODULE.draw(screen, self.model)
                    text = " ".join(item[2] for item in screen.writes)
                    for label in ("代理", "出站", "网络", "香港甲", "规则", "系统代理", "TUN", "q"):
                        self.assertIn(label, text)
                    self.assertNotIn("运行中", text, "controller selection does not establish service health")
                    self.assertNotIn("42ms", text, "Stitch's sample delay must not appear as live data")
                    if tab == 0:
                        self.assertIn("原编号", text)
                        self.assertIn("美国乙", text)

    def test_redesign_separates_keyboard_focus_from_current_connection(self):
        self.load()
        self.model.handle_key(ord("j"))
        screen = Screen(36, 120)
        MODULE.draw(screen, self.model)
        current = [y for y in range(screen.rows) if "香港甲" in screen.row_text(y)
                   and "✓" in screen.row_text(y)]
        focused = [y for y in range(screen.rows) if "美国乙" in screen.row_text(y)
                   and "▸" in screen.row_text(y)]
        self.assertTrue(current, "current connection lost its independent marker")
        self.assertTrue(focused, "keyboard focus has no independent marker")
        self.assertNotEqual(current[0], focused[0])
        self.assertTrue(any(y == focused[0] and attrs & curses.A_REVERSE
                            for y, _x, _text, attrs in screen.styles))
        self.assertEqual(self.control.selected, "香港甲")

    def test_redesign_shows_both_markers_when_focused_node_is_current(self):
        self.load()
        screen = Screen(36, 120)
        MODULE.draw(screen, self.model)
        self.assertTrue(any("香港甲" in screen.row_text(y) and "▸" in screen.row_text(y)
                            and "✓" in screen.row_text(y) for y in range(screen.rows)))

    def test_redesign_clips_long_current_name_without_losing_other_status_blocks(self):
        self.control.entries[0]["name"] = "香港🚀线路" * 35
        self.control.selected = self.control.entries[0]["name"]
        self.load()
        screen = Screen(36, 120)
        MODULE.draw(screen, self.model)
        text = " ".join(item[2] for item in screen.writes)
        for label in ("当前节点", "出站模式", "规则", "系统代理", "TUN", "VLESS", "Trojan", "未测"):
            self.assertIn(label, text)

    def test_redesign_renders_zero_failure_and_untested_delays_without_fake_values(self):
        self.load()
        self.model.nodes[0].update(delay=0, tested=True)
        self.model.nodes[1].update(delay=None, tested=True)
        screen = Screen(36, 120)
        MODULE.draw(screen, self.model)
        text = " ".join(item[2] for item in screen.writes)
        self.assertIn("0 ms", text)
        self.assertIn("失败/超时", text)
        self.assertIn("未测", text)

    def test_theme_palette_limits_and_monochrome_fallback_render_safely(self):
        self.load()
        self.assertTrue(hasattr(MODULE, "init_theme"), "theme initializer is missing")
        for terminal in (ColorTerminal(256), ColorTerminal(8), ColorTerminal(0, available=False),
                         ColorTerminal(256, fail=True)):
            with self.subTest(colors=terminal.COLORS, available=terminal.available, fail=terminal.fail):
                theme = MODULE.init_theme(terminal)
                screen = Screen(36, 120)
                MODULE.draw(screen, self.model, theme=theme)
                self.assertTrue(screen.writes)
                if terminal.available and not terminal.fail:
                    self.assertTrue(terminal.pairs)
                else:
                    self.assertEqual(terminal.pairs, [])
                    self.assertTrue(any(attrs & curses.A_REVERSE for _y, _x, _text, attrs in screen.styles))

    def test_redesign_resize_and_pending_error_remain_visible_across_all_sizes(self):
        self.load()
        self.tun.enabled = self.tun.pending = True
        self.tun.remaining = 72
        self.model.tun_status = self.tun.status()
        self.model.message = "恢复失败，请重试。"
        screen = Screen(36, 120)
        for rows, cols in ((36, 120), (24, 80), (15, 60), (8, 35), (36, 120)):
            with self.subTest(size=(rows, cols)):
                screen.rows, screen.cols = rows, cols
                MODULE.draw(screen, self.model)
                text = " ".join(item[2] for item in screen.writes)
                for label in ("72", "Enter", "Esc", "恢复失败"):
                    self.assertIn(label, text)

    def test_compact_mode_and_network_content_stay_above_the_frame_bottom(self):
        self.load()
        for tab, content in ((1, "直连 (direct)"), (2, "开启后需确认；90 秒")):
            with self.subTest(tab=tab):
                self.model.tab = tab
                screen = Screen(15, 60)
                MODULE.draw(screen, self.model)
                matches = [y for y, _x, text in screen.writes if content in text]
                self.assertTrue(matches)
                self.assertTrue(all(y < 10 for y in matches), "content overwrote the frame bottom")

    def test_unfocused_panel_titles_use_readable_text_color(self):
        self.load()
        terminal = ColorTerminal()
        theme = MODULE.init_theme(terminal)
        screen = Screen(36, 120)
        MODULE.draw(screen, self.model, theme=theme)
        for title in ("当前节点", "出站模式", "系统代理", "TUN"):
            matches = [attrs & curses.A_COLOR for _y, _x, text, attrs in screen.styles
                       if text.strip() == title]
            self.assertTrue(matches, "panel title is missing")
            self.assertTrue(all(attrs in (theme["muted"] & curses.A_COLOR,
                                          theme["muted_surface"] & curses.A_COLOR) for attrs in matches),
                            "panel title used the dim outline color")

    def test_tall_compact_mode_cards_start_inside_the_outer_frame(self):
        self.load()
        self.model.tab = 1
        screen = Screen(30, 60)
        MODULE.draw(screen, self.model)
        titles = [y for y, _x, text in screen.writes if text.strip() == "规则"]
        self.assertTrue(titles)
        self.assertTrue(all(y > 4 for y in titles), "mode card overwrote its outer frame title")


if __name__ == "__main__":
    unittest.main()
