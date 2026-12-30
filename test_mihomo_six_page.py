"""Six-page interactions and rendering with synthetic, blocked backend operations."""

import curses
import importlib.util
from pathlib import Path
import threading
import time
import unittest


PATH = Path(__file__).with_name('mihomo_six_page.py')
SPEC = importlib.util.spec_from_file_location('six_page_tested', PATH) if PATH.exists() else None
UI = importlib.util.module_from_spec(SPEC) if SPEC else None
if UI:
    SPEC.loader.exec_module(UI)


class Backend:
    def __init__(self):
        self.calls = []
        self.gate = None
        self.started = threading.Event()
        self.finished = threading.Event()
        self.closed = False
        self.data = {
            'core': {'active': True, 'enabled': True, 'version': 'v1.19.35',
                     'uptime': 120, 'connections': 2, 'memory': 1048576},
            'api': {'status': 'connected'}, 'mode': 'rule', 'selected': '🇭🇰 香港01',
            'groups': [{'name': '默认出口', 'type': 'Selector', 'now': '🇭🇰 香港01',
                        'manual': True, 'all': ['🇭🇰 香港01', '美国02']}],
            'nodes': [{'index': 1, 'name': '🇭🇰 香港01', 'type': 'VLESS', 'delay': 60,
                       'tested': True, 'status': 'available'},
                      {'index': 2, 'name': '美国02', 'type': 'Trojan', 'delay': None,
                       'tested': False, 'status': 'untested'}],
            'system_proxy': {'enabled': False, 'available': False},
            'tun': {'enabled': False, 'pending': False, 'remaining': 0},
            'profiles': [{'id': 'one', 'name': '常用订阅', 'source': 'remote', 'active': True,
                          'updated_at': '2026-12-27', 'url_masked': 'https://site/[hidden]'}],
            'stats': {'upload': 1024, 'download': 2048, 'total': 3072,
                      'paths': {'proxy': 2000, 'direct': 1000, 'unclassified': 72},
                      'timeline': [{'label': '09:00', 'upload': 1024, 'download': 2048, 'total': 3072}],
                      'rankings': [{'name': '未知应用', 'upload': 1024, 'download': 2048, 'total': 3072}],
                      'coverage': 87.5, 'started_at': '2026-12-27 09:00', 'gaps': [],
                      'status': 'collecting', 'timezone': 'Asia/Shanghai', 'empty_reason': ''},
            'settings': {'language': 'zh', 'theme': 'dark', 'color_mode': 'none',
                         'glyph_mode': 'unicode', 'accent': '#ff504e', 'refresh_seconds': 1,
                         'test_concurrency': 4, 'test_timeout_ms': 5000, 'log_follow': True,
                         'show_trend': True, 'core_autostart': True, 'control_token': '***'},
            'diagnostics': {'logs': [{'time': '09:00', 'level': 'info', 'message': '核心已启动'}],
                            'providers': [{'name': 'subscription', 'kind': 'proxy', 'status': 'ready'}],
                            'about': {'version': '1.0', 'config': '/etc/mihomo/config.yaml'}},
            'updated_at': '09:00',
        }

    def snapshot(self, page=0, context=None):
        return dict(self.data)

    def perform(self, action, payload=None, cancel_event=None, progress=None):
        self.calls.append((action, dict(payload or {}), threading.get_ident()))
        self.started.set()
        if self.gate:
            self.gate.wait(5)
        if progress:
            progress({'done': 1, 'total': 2})
        if action == 'tun.set':
            self.data['tun'] = {'enabled': True, 'pending': True, 'remaining': 90}
        elif action == 'tun.confirm':
            self.data['tun'] = {'enabled': True, 'pending': False, 'remaining': 0}
        elif action == 'tun.rollback':
            self.data['tun'] = {'enabled': False, 'pending': False, 'remaining': 0}
        elif action == 'mode.set':
            self.data['mode'] = payload['mode']
        self.finished.set()
        return {'message': '操作已完成'}

    def close(self):
        self.closed = True


class Screen:
    def __init__(self, rows, cols):
        self.rows, self.cols, self.writes = rows, cols, []

    def getmaxyx(self):
        return self.rows, self.cols

    def erase(self):
        self.writes = []

    def addstr(self, y, x, value, *_attrs):
        assert 0 <= y < self.rows and 0 <= x < self.cols
        assert x + UI.cell_width(value) < self.cols, (x, value, self.cols)
        self.writes.append((y, x, value))

    def bkgd(self, *args):
        pass

    def refresh(self):
        pass

    def text(self):
        return '\n'.join(value for _, _, value in self.writes)


class SixPageTests(unittest.TestCase):
    def test_warning_filter_matches_backend_level(self):
        self.model.page=5
        self.model.data['diagnostics']['logs']=[{'level':'warning','message':'警告内容'}]
        for _ in range(3): self.model.handle_key('l')
        self.assertEqual(self.model.log_level,'warning')
        self.assertEqual(len(self.model.diagnostic_rows()),1)

    def test_failed_retest_is_visible_even_with_previous_delay(self):
        self.model.page=1
        self.model.data['nodes'][0].update(status='failed',delay=60,tested=True)
        screen=Screen(24,80)
        UI.draw(screen,self.model)
        self.assertIn('失败',str(screen.writes))

    def setUp(self):
        self.assertIsNotNone(UI, 'six-page implementation is missing')
        self.backend = Backend()
        self.model = UI.SixPageModel(self.backend)
        self.model.apply_snapshot(self.backend.snapshot())

    def settle(self, model=None):
        model = model or self.model
        deadline = time.monotonic() + 3
        while model.busy and time.monotonic() < deadline:
            time.sleep(.005)
            model.drain()
        self.assertFalse(model.busy)

    def tearDown(self):
        if getattr(self, 'backend', None) and self.backend.gate:
            self.backend.gate.set()
        if getattr(self, 'model', None):
            self.model.close()

    def test_number_keys_select_all_six_pages(self):
        for index in range(6):
            self.model.handle_key(str(index + 1))
            self.assertEqual(self.model.page, index)

    def test_form_digits_are_input_and_never_navigation(self):
        self.model.page = 2
        self.model.handle_key('n')
        self.assertTrue(self.model.dialog)
        for key in '123456':
            self.model.handle_key(key)
        self.assertEqual(self.model.page, 2)
        self.assertEqual(self.model.dialog['values']['name'], '123456')

    def test_search_matches_protocol_and_retains_raw_operation_name(self):
        self.model.page = 1
        self.model.handle_key('/')
        for key in 'vless':
            self.model.handle_key(key)
        self.model.handle_key('\n')
        self.assertEqual(len(self.model.nodes()), 1)
        self.model.handle_key('\n')
        self.settle()
        self.assertIn(('node.select', {'name': '🇭🇰 香港01', 'group': '默认出口'}),
                      [(a, p) for a, p, _ in self.backend.calls])

    def test_refresh_preserves_focused_name_independently_of_current(self):
        self.model.page = 1
        self.model.move(1)
        self.assertEqual(self.model.focused_node()['name'], '美国02')
        replacement = dict(self.backend.data)
        replacement['nodes'] = list(reversed(replacement['nodes']))
        self.model.apply_snapshot(replacement)
        self.assertEqual(self.model.focused_node()['name'], '美国02')
        self.assertEqual(self.model.data['selected'], '🇭🇰 香港01')

    def test_automatic_group_has_no_manual_select_action(self):
        self.model.page = 1
        self.model.data['groups'][0]['manual'] = False
        self.model.handle_key('\n')
        self.settle()
        self.assertNotIn('node.select', [action for action, _, _ in self.backend.calls])

    def test_core_stop_requires_explicit_confirmation(self):
        self.model.page = 0
        self.model.handle_key('x')
        self.assertEqual(self.model.dialog['kind'], 'confirm')
        self.assertEqual(self.backend.calls, [])
        self.model.handle_key('\x1b')
        self.assertEqual(self.backend.calls, [])
        self.model.handle_key('x')
        self.model.handle_key('\n')
        self.settle()
        self.assertEqual(self.backend.calls[0][0], 'core.stop')

    def test_action_runs_off_ui_thread_and_exit_waits_for_transaction(self):
        self.backend.gate = threading.Event()
        self.model.start_action('profile.switch', {'id': 'two'})
        self.assertTrue(self.backend.started.wait(1))
        self.model.handle_key('q')
        self.assertTrue(self.model.running)
        self.assertTrue(self.model.exit_requested)
        self.backend.gate.set()
        self.settle()
        self.model.drain()
        self.assertTrue(self.backend.finished.is_set())
        self.assertFalse(self.model.running)
        self.assertNotEqual(self.backend.calls[0][2], threading.get_ident())

    def test_tun_pending_confirm_remains_enabled_on_exit(self):
        self.model.apply_snapshot({**self.backend.data, 'tun': {'enabled': True, 'pending': True, 'remaining': 70}})
        self.model.handle_key('\n')
        self.settle()
        self.model.handle_key('q')
        self.settle()
        self.assertIn('tun.confirm', [a for a, _, _ in self.backend.calls])
        self.assertNotIn('tun.rollback', [a for a, _, _ in self.backend.calls])

    def test_tun_pending_q_rolls_back_before_exit(self):
        self.backend.data['tun'] = {'enabled': True, 'pending': True, 'remaining': 70}
        self.model.apply_snapshot(self.backend.data)
        self.model.handle_key('q')
        self.settle()
        self.model.drain()
        self.assertIn('tun.rollback', [a for a, _, _ in self.backend.calls])
        self.assertFalse(self.model.running)

    def test_q_during_tun_enable_rolls_back_new_pending_state(self):
        self.backend.gate = threading.Event()
        self.model.start_action('tun.set', {'enabled': True})
        self.assertTrue(self.backend.started.wait(1))
        self.model.handle_key('q')
        self.backend.gate.set()
        deadline = time.monotonic() + 3
        while self.model.running and time.monotonic() < deadline:
            self.model.drain()
            time.sleep(.005)
        self.assertFalse(self.model.running)
        self.assertEqual([a for a, _, _ in self.backend.calls], ['tun.set', 'tun.rollback'])

    def test_all_pages_fit_three_sizes_and_tiny_window(self):
        for rows, cols in [(28, 110), (24, 80), (15, 60), (8, 30), (1, 1)]:
            for page in range(6):
                self.model.page = page
                screen = Screen(rows, cols)
                UI.draw(screen, self.model)
                if rows > 10:
                    self.assertIn(self.model.page_label(), screen.text())

    def test_plain_text_labels_remove_flags_and_keep_current_marker(self):
        self.model.page = 1
        self.model.data['settings']['glyph_mode'] = 'ascii'
        screen = Screen(24, 80)
        UI.draw(screen, self.model)
        text = screen.text()
        self.assertNotIn('🇭🇰', text)
        self.assertIn('香港01', text)
        self.assertIn('*', text)
        self.assertIn('>', text)
        self.assertNotIn('╭', text)

    def test_language_setting_changes_navigation_and_key_hints(self):
        self.model.data['settings']['language'] = 'en'
        screen = Screen(28, 110)
        UI.draw(screen, self.model)
        self.assertIn('Dashboard', screen.text())
        self.assertIn('Proxies', screen.text())
        self.assertIn('quit', screen.text())

    def test_failed_refresh_preserves_cached_state_and_timestamp(self):
        def broken(*args, **kwargs):
            raise RuntimeError('credential should never be rendered')
        self.backend.snapshot = broken
        self.model.request_refresh(force=True)
        self.settle()
        self.assertEqual(self.model.data['updated_at'], '09:00')
        self.assertEqual(self.model.data['api']['status'], 'stale')
        self.assertNotIn('credential', self.model.message)

    def test_empty_traffic_does_not_draw_simulated_totals(self):
        self.model.page = 3
        self.model.data['stats'] = {'empty_reason': '采集尚未开始', 'status': 'empty'}
        screen = Screen(24, 80)
        UI.draw(screen, self.model)
        self.assertIn('采集尚未开始', screen.text())
        self.assertNotIn('0 B', screen.text())

    def test_clear_history_and_profile_delete_are_confirmed(self):
        self.model.page = 3
        self.model.handle_key('D')
        self.assertEqual(self.model.dialog['kind'], 'confirm')
        self.model.handle_key('\x1b')
        self.model.page = 2
        self.model.handle_key('d')
        self.assertEqual(self.model.dialog['kind'], 'confirm')
        self.assertEqual(self.backend.calls, [])

    def test_statistics_period_and_rank_cycle_are_in_snapshot_context(self):
        self.model.page = 3
        self.model.handle_key('p')
        self.model.handle_key('v')
        self.assertEqual(self.model.context()['period'], 'week')
        self.assertEqual(self.model.context()['rank'], 'domain')

    def test_log_follow_pause_preserves_position_on_refresh(self):
        self.model.page = 5
        self.model.handle_key('f')
        self.assertFalse(self.model.context()['follow'])
        self.model.cursors[5] = 0
        replacement = dict(self.backend.data)
        replacement['diagnostics'] = {**replacement['diagnostics'],
            'logs': replacement['diagnostics']['logs'] + [{'level': 'warn', 'message': '新增日志'}]}
        self.model.apply_snapshot(replacement)
        self.assertEqual(self.model.cursors[5], 0)

    def test_profile_metadata_form_sends_interval_as_integer(self):
        self.model.page = 2
        self.model.handle_key('m')
        dialog = self.model.dialog
        dialog['values']['url'] = 'https://example.test/subscription'
        dialog['values']['interval_seconds'] = '3600'
        self.model.submit_dialog()
        self.settle()
        action, payload, _ = self.backend.calls[0]
        self.assertEqual(action, 'profile.metadata')
        self.assertEqual(payload['interval_seconds'], 3600)

    def test_cancel_batch_sets_cancellation_without_killing_task(self):
        self.backend.gate = threading.Event()
        self.model.page = 1
        self.model.handle_key('A')
        self.assertTrue(self.backend.started.wait(1))
        self.model.handle_key('\x1b')
        self.assertTrue(self.model.cancel_event.is_set())
        self.assertTrue(self.model.busy)
        self.backend.gate.set()
        self.settle()

    def test_backend_selected_group_wins_over_global_array_order(self):
        snapshot = dict(self.backend.data)
        snapshot['groups'] = [{'name': 'GLOBAL', 'type': 'Selector', 'manual': True,
                               'all': ['默认出口'], 'now': '默认出口'}] + snapshot['groups']
        snapshot['group'] = '默认出口'
        fresh = UI.SixPageModel(self.backend)
        fresh.apply_snapshot(snapshot)
        self.assertEqual(fresh.group, '默认出口')
        self.assertEqual(len(fresh.nodes()), 2)
        fresh.close()

    def test_follow_setting_is_applied_without_overriding_manual_pause(self):
        self.model.data['settings']['log_follow'] = False
        self.model.apply_snapshot(self.backend.data)
        self.assertFalse(self.model.follow)
        self.model.page = 5
        self.model.handle_key('f')
        self.model.apply_snapshot(self.backend.data)
        self.assertTrue(self.model.follow)

    def test_tab_changes_region_and_preserves_page(self):
        for page in [0, 2, 3, 4, 5]:
            self.model.page = page
            self.model.focus = 0
            self.model.handle_key('\t')
            self.assertEqual(self.model.page, page)
            self.assertNotEqual(self.model.focus, 0)

    def test_failed_tun_restore_returns_failure_without_endless_exit(self):
        self.backend.data['tun'] = {'enabled': True, 'pending': True, 'remaining': 10}
        self.model.apply_snapshot(self.backend.data)
        def failure(*args, **kwargs):
            raise RuntimeError('restore failed')
        self.backend.perform = failure
        self.model.request_exit()
        self.settle()
        self.assertFalse(self.model.running)
        self.assertFalse(self.model.close())

    def test_unknown_remote_core_is_never_reported_stopped_or_controlled(self):
        self.model.data['core'] = {'active': None, 'scope': 'remote'}
        screen = Screen(24, 80)
        UI.draw(screen, self.model)
        status = '\n'.join(value for y, _, value in screen.writes if y == 2)
        self.assertIn('未提供', status)
        self.assertNotIn('已停止', status)
        self.model.handle_key('o')
        self.settle()
        self.assertEqual(self.backend.calls, [])

    def test_rank_sort_and_timeline_are_available_from_traffic_page(self):
        self.model.page = 3
        self.model.data['stats']['rankings'] += [
            {'name': 'A', 'total': 1, 'upload': 1, 'download': 0},
            {'name': 'B', 'total': 20, 'upload': 2, 'download': 18}]
        self.assertEqual(self.model.rankings()[0]['total'], 3072)
        self.model.handle_key('s')
        self.assertEqual(self.model.rankings()[0]['name'], 'A')
        self.model.handle_key('h')
        self.assertEqual(self.model.dialog['kind'], 'preview')
        self.assertIn('09:00', '\n'.join(self.model.dialog['lines']))
        self.model.handle_key('\x1b')
        self.model.handle_key('g')
        self.assertEqual(self.model.dialog['kind'], 'preview')

    def test_page_specific_actions_are_visible_in_footer(self):
        expected = ['T', 'A', 'u', 'E', 'I', 'B']
        for page, key in enumerate(expected):
            self.model.page = page
            screen = Screen(24, 80)
            UI.draw(screen, self.model)
            footer = '\n'.join(v for y, _, v in screen.writes if y == 22)
            self.assertIn(key, footer)
            self.assertIn('q', footer)

    def test_dashboard_exposes_uptime_proxy_address_and_exit_result(self):
        self.model.data['local_proxy'] = '127.0.0.1:7890'
        self.model.data['exit'] = {'ip': '203.0.113.2', 'status': 'available'}
        screen = Screen(28, 110)
        UI.draw(screen, self.model)
        self.assertIn('127.0.0.1:7890', screen.text())
        self.assertIn('203.0.113.2', screen.text())
        self.assertIn('00:02:00', screen.text())

    def test_traffic_displays_actual_range_and_collector_status(self):
        self.model.page = 3
        self.model.data['stats'].update(range_start='2026-12-21', range_end='2026-12-27', status='stale')
        screen = Screen(28, 110)
        UI.draw(screen, self.model)
        self.assertIn('2026-12-21', screen.text())
        self.assertIn('2026-12-27', screen.text())
        self.assertIn('中断', screen.text())

    def test_color_and_theme_choices_use_bounded_terminal_pairs(self):
        class Terminal:
            COLORS, COLOR_PAIRS = 256, 64
            COLOR_BLACK, COLOR_WHITE, COLOR_RED, COLOR_GREEN, COLOR_CYAN = 0, 7, 1, 2, 6
            def __init__(self): self.pairs = []
            def has_colors(self): return True
            def start_color(self): pass
            def init_pair(self, *args): self.pairs.append(args)
            def color_pair(self, index): return index << 8
        terminal = Terminal()
        UI.init_theme({'color_mode': 'none'}, terminal)
        self.assertEqual(terminal.pairs, [])
        UI.init_theme({'theme': 'light', 'accent': '#ff504e'}, terminal)
        light = list(terminal.pairs)
        self.assertTrue(all(0 <= fg < 256 and 0 <= bg < 256 for _, fg, bg in light))
        self.assertEqual(light[0][2], 255)
        terminal.pairs = []
        UI.init_theme({'theme': 'dark', 'color_mode': '8'}, terminal)
        self.assertTrue(all(0 <= fg < 8 and 0 <= bg < 8 for _, fg, bg in terminal.pairs))

    def test_background_fill_retains_spaces_for_full_row_focus(self):
        screen = Screen(24, 80)
        UI.draw(screen, self.model)
        self.assertTrue(any(value == ' ' * 75 for _, _, value in screen.writes))

    def test_every_documented_action_key_can_be_handled_and_rendered(self):
        keys = [list('oxRmPTL') + ['\n'], list('gGstcaAv') + ['\n'],
                list('niucUvNmeEd') + ['\n'], list('pvshgd[]ED') + ['\n'],
                list('bID') + ['\n'], list('vlfdEB') + ['\n']]
        for page, page_keys in enumerate(keys):
            for key in page_keys:
                backend = Backend()
                model = UI.SixPageModel(backend)
                model.apply_snapshot(backend.snapshot())
                model.page = page
                try:
                    model.handle_key(key)
                    self.settle(model)
                    for rows, cols in [(28, 110), (24, 80), (15, 60)]:
                        UI.draw(Screen(rows, cols), model)
                    if model.pending:
                        model.handle_key('\x1b')
                        self.settle(model)
                finally:
                    model.close()

    def test_initial_proxy_focus_can_locate_current_beyond_first_row(self):
        fresh = UI.SixPageModel(self.backend)
        data = dict(self.backend.data)
        data['groups'][0]['now'] = '美国02'
        fresh.apply_snapshot(data)
        self.assertEqual(fresh.focused_node()['name'], '美国02')
        fresh.close()


if __name__ == '__main__':
    unittest.main()
