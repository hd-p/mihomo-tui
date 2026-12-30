"""Six-page curses interface. Workers perform I/O; only the UI thread draws.

An exit request waits for the current transaction and restores unconfirmed TUN.
No worker is forcibly terminated and no service is stopped by ordinary exit.
"""

import curses
import importlib.util
import json
import locale
import os
from pathlib import Path
import queue
import re
import shlex
import subprocess
import threading
import time

from mihomo_common import redact, sanitize, secure_read


_SPEC = importlib.util.spec_from_file_location('_mihomo_legacy_visuals',
                                             Path(__file__).with_name('mihomo-tui.py'))
_VISUALS = importlib.util.module_from_spec(_SPEC)
_SPEC.loader.exec_module(_VISUALS)
cell_width, fit_cells = _VISUALS.cell_width, _VISUALS.fit_cells
VERSION = '1.0.0'
PAGES = (('仪表盘', 'Dashboard'), ('代理', 'Proxies'), ('配置', 'Profiles'),
         ('流量', 'Traffic'), ('设置', 'Settings'), ('诊断', 'Diagnostics'))
MODES = ('rule', 'global', 'direct')
ENUMS = {'language': ('zh', 'en'), 'theme': ('auto', 'dark', 'light'),
         'color_mode': ('auto', '256', '8', 'none'), 'glyph_mode': ('unicode', 'ascii')}
SETTING_ROWS = (
    ('language', '界面 · 语言', 'Display · Language'),
    ('theme', '界面 · 主题', 'Display · Theme'),
    ('accent', '界面 · 强调色', 'Display · Accent'),
    ('glyph_mode', '界面 · 字符', 'Display · Characters'),
    ('color_mode', '界面 · 颜色', 'Display · Color'),
    ('refresh_seconds', '刷新 · 间隔（秒）', 'Refresh · Interval (s)'),
    ('log_follow', '刷新 · 日志跟随', 'Refresh · Follow logs'),
    ('show_trend', '刷新 · 短时趋势', 'Refresh · Show trend'),
    ('test_url', '测速 · 测试地址', 'Latency · Test URL'),
    ('test_timeout_ms', '测速 · 超时（毫秒）', 'Latency · Timeout (ms)'),
    ('test_concurrency', '测速 · 并发数', 'Latency · Concurrency'),
    ('core_autostart', '启动 · 核心开机启动', 'Startup · Start core at boot'),
    ('auto_update_seconds', '配置 · 默认更新间隔（秒）', 'Profiles · Default update (s)'),
    ('retry_seconds', '配置 · 失败重试（秒）', 'Profiles · Retry interval (s)'),
    ('stats_sample_seconds', '统计 · 采样间隔（秒）', 'Traffic · Sample interval (s)'),
    ('stats_minute_days', '统计 · 分钟保留（天）', 'Traffic · Minute retention (days)'),
    ('stats_daily_days', '统计 · 日汇总保留（天）', 'Traffic · Daily retention (days)'),
    ('stats_timezone', '统计 · 时区', 'Traffic · Timezone'),
    ('backup', '备份 · 创建本地备份', 'Backup · Create local backup'),
    ('restore', '备份 · 选择内容恢复', 'Backup · Restore selected contents'),
    ('clear', '统计 · 清理历史', 'Traffic · Clear history'),
    ('control_url', '连接 · 控制接口', 'Connection · Controller URL'),
    ('control_token', '连接 · 认证密钥', 'Connection · Authentication'),
)
_FLAGS = re.compile('[\U0001f1e6-\U0001f1ff]')


def label(value):
    """A pure-text label; the original value remains the operation identifier."""
    return _FLAGS.sub('', redact(value)).strip()


def short(value, width, ascii_mode=False):
    value = label(value)
    if cell_width(value) <= width:
        return value
    mark = '.' if ascii_mode else '…'
    return fit_cells(value, max(0, width - 1)) + (mark if width else '')


def size(value):
    if value is None:
        return '—'
    try:
        number = max(0, float(value))
    except (TypeError, ValueError, OverflowError):
        return '—'
    for suffix in ('B', 'KB', 'MB', 'GB', 'TB'):
        if number < 1024 or suffix == 'TB':
            return ('%d %s' if suffix == 'B' else '%.1f %s') % (number, suffix)
        number /= 1024


def _safe_error(error, english=False):
    if any(kind.__name__ == 'SafeError' for kind in type(error).__mro__):
        return label(error)
    return 'Operation failed. Refresh and retry.' if english else '操作失败，请刷新后重试。'


def _json_lines(value):
    if isinstance(value, str):
        return [redact(line) for line in value.splitlines()]
    return [redact(line) for line in json.dumps(value, ensure_ascii=False, indent=2,
                                               default=str).splitlines()]


class SixPageModel:
    """Interactive state and a single I/O worker, independent of curses."""

    def __init__(self, backend, clock=time.monotonic):
        self.backend, self.clock = backend, clock
        self.page, self.focus = 0, 0
        self.cursors, self.offsets = [0] * 6, [0] * 6
        self.searches = [''] * 6
        self.data = {'core': {}, 'api': {'status': 'loading'}, 'mode': 'unknown',
                     'groups': [], 'nodes': [], 'profiles': [], 'stats': {},
                     'settings': {}, 'diagnostics': {}, 'system_proxy': {}, 'tun': {}}
        self.group = ''
        self.sort = 'subscription'
        self.period, self.date, self.rank = 'day', '', 'app'
        self.rank_sort = 'total'
        self.diagnostic_view, self.log_level, self.follow = 'logs', 'all', True
        self.dialog = None
        self.editor_request = None
        self.busy = None
        self.cancel_event = None
        self.running, self.exit_requested = True, False
        self.message, self.message_error = '正在读取状态…', False
        self.message_at = self.clock()
        self._events = queue.Queue()
        self._thread = None
        self._last_refresh = float('-inf')
        self._refresh_needed = False
        self._pending_until = None
        self._closed = False
        self._action_kind = None
        self._configured_follow = None
        self._exit_failed = False

    def tr(self, zh, en):
        return en if self.data.get('settings', {}).get('language') == 'en' else zh

    def page_label(self):
        return self.tr(*PAGES[self.page])

    def context(self):
        return {'group': self.group, 'search': self.searches[self.page], 'sort': self.sort,
                'period': self.period, 'date': self.date or None, 'rank': self.rank,
                'diagnostic_view': self.diagnostic_view, 'log_level': self.log_level,
                'log_search': self.searches[5], 'follow': self.follow}

    def set_message(self, message, error=False):
        self.message, self.message_error, self.message_at = label(message), error, self.clock()

    @property
    def pending(self):
        return bool(self.data.get('tun', {}).get('pending'))

    @property
    def remaining(self):
        if not self.pending:
            return 0
        if self._pending_until is None:
            return int(self.data.get('tun', {}).get('remaining', 0))
        return max(0, int(self._pending_until - self.clock() + .999))

    def current_group(self):
        groups = self.data.get('groups') or []
        return next((g for g in groups if g.get('name') == self.group), groups[0] if groups else {})

    def nodes(self):
        rows = list(self.data.get('nodes') or [])
        names = self.current_group().get('all')
        if names is not None:
            rows = [node for node in rows if node.get('name') in names]
        needle = self.searches[1].casefold()
        if needle:
            rows = [node for node in rows if needle in
                    (label(node.get('name', '')) + ' ' + label(node.get('type', ''))).casefold()]
        if self.sort == 'name':
            rows.sort(key=lambda node: label(node.get('name', '')).casefold())
        elif self.sort == 'delay':
            rows.sort(key=lambda node: (node.get('delay') is None,
                                       node.get('delay') if node.get('delay') is not None else 0,
                                       node.get('index', 0)))
        return rows

    def profiles(self):
        needle = self.searches[2].casefold()
        return [p for p in self.data.get('profiles', []) if not needle or
                needle in (str(p.get('name', '')) + ' ' + str(p.get('source', ''))).casefold()]

    def rankings(self):
        rows = list(self.data.get('stats', {}).get('rankings') or [])
        needle = self.searches[3].casefold()
        if needle:
            rows = [row for row in rows if needle in str(row.get('name', '')).casefold()]
        if self.rank_sort == 'name':
            rows.sort(key=lambda row: label(row.get('name', '')).casefold())
        else:
            rows.sort(key=lambda row: float(row.get(self.rank_sort) or 0), reverse=True)
        return rows

    def diagnostic_rows(self):
        diagnostic = self.data.get('diagnostics') or {}
        if self.diagnostic_view == 'logs':
            rows = diagnostic.get('logs') or []
            needle = self.searches[5].casefold()
            rows = [r if isinstance(r, dict) else {'message': str(r), 'level': ''} for r in rows]
            return [r for r in rows if (self.log_level == 'all' or
                    self.log_level == str(r.get('level', '')).lower()) and
                    (not needle or needle in str(r.get('message', '')).casefold())]
        if self.diagnostic_view == 'resources':
            return diagnostic.get('providers') or []
        if self.diagnostic_view == 'about':
            document = {'TUI': VERSION, **(diagnostic.get('about') or {})}
        else:
            document = {'core': self.data.get('core'), 'api': self.data.get('api'),
                        'system_proxy': self.data.get('system_proxy'), 'tun': self.data.get('tun'),
                        'status': diagnostic.get('status'), 'last_error': diagnostic.get('last_error')}
        return [{'message': line} for line in _json_lines(document)]

    def dashboard_rows(self):
        core = self.data.get('core') or {}
        rows = [
            {'name': self.tr('启动核心', 'Start core'), 'action': 'core.start', 'payload': {}},
            {'name': self.tr('停止核心', 'Stop core'), 'action': 'core.stop', 'payload': {}, 'confirm': True},
            {'name': self.tr('重启核心', 'Restart core'), 'action': 'core.restart', 'payload': {}},
            {'name': self.tr('出站模式', 'Outbound mode'), 'value': self.data.get('mode'), 'action': 'mode.next'},
            {'name': self.tr('系统代理（GNOME桌面应用）', 'System proxy (GNOME desktop apps)'),
             'value': self.enabled(self.data.get('system_proxy')), 'action': 'proxy.toggle'},
            {'name': 'TUN', 'value': self.enabled(self.data.get('tun')), 'action': 'tun.toggle'},
            {'name': self.tr('局域网代理', 'LAN proxy'), 'value':
             self.tr('开启', 'On') if core.get('allow_lan', core.get('lan', False)) else self.tr('关闭', 'Off'),
             'action': 'lan.toggle'},
            {'name': self.tr('手动检测出口', 'Detect public exit'), 'action': 'exit.detect', 'payload': {}},
        ]
        rows += [{'name': label(g.get('name')), 'value': label(g.get('now')),
                  'action': 'group.open', 'group': g.get('name')} for g in self.data.get('groups', [])]
        return rows

    def enabled(self, state):
        state = state or {}
        if state.get('available') is False:
            return self.tr('不可用', 'Unavailable')
        return self.tr('开启', 'On') if state.get('enabled') else self.tr('关闭', 'Off')

    def entries(self):
        return (self.dashboard_rows if self.page == 0 else self.nodes if self.page == 1 else
                self.profiles if self.page == 2 else self.rankings if self.page == 3 else
                lambda: list(SETTING_ROWS) if self.page == 4 else self.diagnostic_rows())()

    def focused(self):
        entries = self.entries()
        return entries[min(self.cursors[self.page], len(entries) - 1)] if entries else None

    def focused_node(self):
        rows = self.nodes()
        return rows[min(self.cursors[1], len(rows) - 1)] if rows else None

    def focused_profile(self):
        rows = self.profiles()
        return rows[min(self.cursors[2], len(rows) - 1)] if rows else None

    def move(self, amount):
        if self.focus == 2:
            self.page = (self.page + amount) % 6
            self._refresh_needed = True
            return
        if self.page == 1 and self.focus == 1:
            self.cycle_group(amount)
            return
        self.cursors[self.page] = max(0, min(len(self.entries()) - 1,
                                          self.cursors[self.page] + amount))
        if self.page == 5 and self.diagnostic_view == 'logs':
            self.follow = False

    def apply_snapshot(self, snapshot, page=None, context=None):
        node = self.focused_node()
        profile = self.focused_profile()
        node_name = node.get('name') if node else None
        profile_id = profile.get('id') if profile else None
        previous_pending = self.pending
        for key, value in snapshot.items():
            if (key in {'nodes', 'stats', 'diagnostics'} and page is not None and
                    (page != self.page or context != self.context())):
                continue
            self.data[key] = value
        groups = self.data.get('groups') or []
        incoming_group = snapshot.get('group')
        if incoming_group and (page is None or context == self.context()):
            self.group = incoming_group
        if not any(g.get('name') == self.group for g in groups):
            self.group = groups[0].get('name', '') if groups else ''
        configured_follow = self.data.get('settings', {}).get('log_follow', True)
        if configured_follow != self._configured_follow:
            self.follow = bool(configured_follow)
            self._configured_follow = configured_follow
        for index, identifier, rows, field in ((1, node_name, self.nodes(), 'name'),
                                               (2, profile_id, self.profiles(), 'id')):
            if index == 1 and identifier is None:
                identifier = self.current_group().get('now') or self.data.get('selected')
            self.cursors[index] = next((i for i, row in enumerate(rows) if row.get(field) == identifier),
                                      min(self.cursors[index], max(0, len(rows) - 1)))
        if self.page == 5 and self.diagnostic_view == 'logs' and self.follow:
            self.cursors[5] = max(0, len(self.diagnostic_rows()) - 1)
        if self.pending:
            try:
                remaining = min(90, max(0, float(self.data['tun'].get('remaining', 90))))
            except (TypeError, ValueError):
                remaining = 90
            self._pending_until = self.clock() + remaining
            if not previous_pending:
                self.dialog = None
        else:
            self._pending_until = None

    def _start(self, action, operation, page=None, context=None):
        if self.busy or not self.running or self.exit_requested and action != 'tun.rollback':
            return False
        self.busy, self._action_kind = action, action
        self.cancel_event = threading.Event()
        events = self._events
        def worker():
            result, error, snapshot = None, None, None
            try:
                result = operation()
            except Exception as exc:
                error = _safe_error(exc, self.tr('', 'en') == 'en')
            if action != 'refresh':
                try:
                    snapshot = self.backend.snapshot(page=page, context=context)
                except Exception:
                    pass
            events.put(('done', action, result, error, snapshot, page, context))
        self._thread = threading.Thread(target=worker, name='mihomo-tui-task', daemon=False)
        self._thread.start()
        return True

    def start_action(self, action, payload=None):
        remote = self.data.get('core', {}).get('scope') == 'remote'
        if remote and (action.startswith('core.') or action in {'mode.set', 'lan.set', 'proxy.set', 'tun.set',
                      'profile.switch', 'profile.update', 'profile.edit', 'profile.delete', 'backup.restore', 'exit.detect'}):
            self.set_message(self.tr('远程控制接口未提供本机服务与配置管理，请切回本地接口。',
                                     'Switch to the local controller to manage services and local profiles.'), True)
            return False
        if self.busy:
            self.set_message(self.tr('任务进行中；Esc 取消可取消的任务。', 'Task running; Esc requests cancellation.'))
            return False
        page, context, payload = self.page, self.context(), dict(payload or {})
        def progress(value):
            self._events.put(('progress', action, value))
        def operation():
            return self.backend.perform(action, payload, cancel_event=self.cancel_event, progress=progress)
        started = self._start(action, operation, page, context)
        if started:
            self.set_message(self.tr('正在执行：', 'Working: ') + action)
        return started

    def request_refresh(self, force=False):
        interval = self.data.get('settings', {}).get('refresh_seconds', 1)
        try:
            interval = max(.2, float(interval))
        except (TypeError, ValueError):
            interval = 1
        if self.busy or self.exit_requested or not force and self.clock() - self._last_refresh < interval:
            self._refresh_needed |= force
            return False
        self._last_refresh, self._refresh_needed = self.clock(), False
        page, context = self.page, self.context()
        return self._start('refresh', lambda: self.backend.snapshot(page=page, context=context), page, context)

    def drain(self):
        while True:
            try:
                event = self._events.get_nowait()
            except queue.Empty:
                break
            if event[0] == 'progress':
                progress = event[2]
                if isinstance(progress, dict):
                    text = '%s / %s' % (progress.get('done', progress.get('completed', '?')),
                                       progress.get('total', '?'))
                else:
                    text = label(progress)
                self.set_message(self.tr('任务进度：', 'Progress: ') + text)
                continue
            _, action, result, error, snapshot, page, context = event
            self.busy, self.cancel_event, self._action_kind = None, None, None
            if action == 'refresh' and not error:
                self.apply_snapshot(result or {}, page, context)
            elif snapshot is not None:
                self.apply_snapshot(snapshot, page, context)
            if error:
                self.set_message(error, True)
                if action == 'refresh':
                    self.data['api'] = {**self.data.get('api', {}), 'status': 'stale', 'message': error}
                elif action == 'tun.rollback' and self.exit_requested:
                    self._exit_failed = True
                    self.running = False
            elif action != 'refresh':
                self.set_message((result or {}).get('message', self.tr('操作已完成。', 'Operation complete.'))
                                 if isinstance(result, dict) else self.tr('操作已完成。', 'Operation complete.'))
                if action == 'profile.summary':
                    self.preview(self.tr('配置摘要（脱敏）', 'Profile summary (redacted)'), result)
                elif action == 'profile.editor_path':
                    path = result.get('path') if isinstance(result, dict) else result
                    self.editor_request = {'path': path, 'id': self._editor_id}
                elif action in {'backup.create', 'stats.export', 'diagnostic.export', 'profile.export'}:
                    if isinstance(result, dict) and result.get('path'):
                        self.set_message(self.tr('已保存：', 'Saved: ') + str(result['path']))
                if action == 'tun.rollback' and snapshot is None and isinstance(result, dict):
                    self.data['tun'] = result.get('tun', result)
                if action == 'tun.confirm' and snapshot is None and isinstance(result, dict):
                    self.data['tun'] = result.get('tun', result)
            if self.exit_requested:
                self._finish_exit()

    def request_exit(self):
        self.exit_requested = True
        self.dialog, self.editor_request = None, None
        if self.cancel_event is not None:
            self.cancel_event.set()
        if self.busy:
            self.set_message(self.tr('退出请求已记录，正在等待任务安全结束…', 'Waiting for the task to finish safely…'))
        else:
            self._finish_exit()

    def _finish_exit(self):
        if self.busy or self._exit_failed:
            return
        if self.pending:
            self.start_action('tun.rollback')
        else:
            self.running = False

    def close(self):
        if self._closed:
            return not self._exit_failed
        self.request_exit()
        while self.busy or self.running:
            self.drain()
            if self.busy:
                time.sleep(.02)
            elif self.running:
                self._finish_exit()
        self.backend.close()
        self._closed = True
        return not self._exit_failed

    def cycle_group(self, amount=1):
        groups = self.data.get('groups') or []
        if not groups:
            return
        index = next((i for i, g in enumerate(groups) if g.get('name') == self.group), 0)
        self.group = groups[(index + amount) % len(groups)].get('name', '')
        self.cursors[1], self.offsets[1] = 0, 0
        self._refresh_needed = True

    def confirm(self, title, action, payload=None):
        self.dialog = {'kind': 'confirm', 'title': title, 'action': action, 'payload': dict(payload or {})}

    def form(self, title, action, fields, payload=None):
        self.dialog = {'kind': 'form', 'title': title, 'action': action, 'fields': fields,
                       'values': {field['key']: str(field.get('value', '')) for field in fields},
                       'field': 0, 'cursor': len(str(fields[0].get('value', ''))),
                       'payload': dict(payload or {})}

    def preview(self, title, value):
        self.dialog = {'kind': 'preview', 'title': title, 'lines': _json_lines(value), 'offset': 0}

    def submit_dialog(self):
        dialog = self.dialog
        if not dialog:
            return
        if dialog['kind'] == 'confirm':
            self.dialog = None
            self.start_action(dialog['action'], dialog['payload'])
            return
        if dialog['kind'] != 'form':
            self.dialog = None
            return
        payload = dict(dialog['payload'])
        try:
            for field in dialog['fields']:
                value = dialog['values'][field['key']]
                if field.get('type') == 'int':
                    value = int(value)
                elif field.get('type') == 'float':
                    value = float(value)
                elif field.get('type') == 'bool':
                    if value.lower() not in {'true', 'false', '1', '0', 'yes', 'no', 'on', 'off'}:
                        raise ValueError
                    value = value.lower() in {'true', '1', 'yes', 'on'}
                if field.get('required') and not str(value).strip():
                    raise ValueError
                payload[field['key']] = value
        except (TypeError, ValueError, OverflowError):
            self.set_message(self.tr('输入格式有误，请检查必填项和数值。', 'Check required fields and number formats.'), True)
            return
        self.dialog = None
        if dialog['action'] == 'context.date':
            self.date = payload['date']
            self._refresh_needed = True
        elif dialog['action'] == 'backup.restore':
            self.confirm(self.tr('校验后覆盖选定内容？', 'Validate and replace selected contents?'),
                         dialog['action'], payload)
        else:
            self.start_action(dialog['action'], payload)

    def _search(self):
        self.dialog = {'kind': 'search', 'title': self.tr('搜索', 'Search'), 'text': self.searches[self.page],
                       'original': self.searches[self.page], 'cursor': len(self.searches[self.page])}

    def _input_key(self, key):
        dialog = self.dialog
        kind = dialog['kind']
        if kind == 'confirm':
            if key in {'ENTER', 'y', 'Y'}:
                self.submit_dialog()
            elif key in {'ESC', 'n', 'N'}:
                self.dialog = None
            return
        if kind == 'preview':
            if key in {'ESC', 'ENTER'}:
                self.dialog = None
            elif key == 'q':
                self.request_exit()
            elif key in {'UP', 'k', 'PGUP'}:
                dialog['offset'] = max(0, dialog['offset'] - (10 if key == 'PGUP' else 1))
            elif key in {'DOWN', 'j', 'PGDN'}:
                dialog['offset'] = min(max(0, len(dialog['lines']) - 1), dialog['offset'] + (10 if key == 'PGDN' else 1))
            elif key in {'HOME', 'END'}:
                dialog['offset'] = 0 if key == 'HOME' else max(0, len(dialog['lines']) - 1)
            return
        if key == 'ESC':
            if kind == 'search':
                self.searches[self.page] = dialog['original']
            self.dialog = None
            return
        if key == 'ENTER':
            if kind == 'search':
                self.searches[self.page] = dialog['text']
                self.dialog = None
                self._refresh_needed = True
            else:
                self.submit_dialog()
            return
        if kind == 'form' and key in {'TAB', 'BTAB', 'UP', 'DOWN'}:
            dialog['field'] = (dialog['field'] + (-1 if key in {'BTAB', 'UP'} else 1)) % len(dialog['fields'])
            dialog['cursor'] = len(dialog['values'][dialog['fields'][dialog['field']]['key']])
            return
        if kind == 'search':
            text, field_key = dialog['text'], None
        else:
            field_key = dialog['fields'][dialog['field']]['key']
            text = dialog['values'][field_key]
        cursor = max(0, min(dialog['cursor'], len(text)))
        if key == 'BACKSPACE':
            text, cursor = text[:max(0, cursor-1)] + text[cursor:], max(0, cursor-1)
        elif key == 'DELETE':
            text = text[:cursor] + text[cursor+1:]
        elif key == 'LEFT':
            cursor = max(0, cursor-1)
        elif key == 'RIGHT':
            cursor = min(len(text), cursor+1)
        elif key == 'HOME':
            cursor = 0
        elif key == 'END':
            cursor = len(text)
        elif key == 'CLEAR':
            text, cursor = '', 0
        elif isinstance(key, str) and len(key) == 1 and key.isprintable() and len(text) < 8192:
            text, cursor = text[:cursor] + key + text[cursor:], cursor + 1
        dialog['cursor'] = cursor
        if kind == 'search':
            dialog['text'] = text
            self.searches[self.page] = text
            self.cursors[self.page] = 0
        else:
            dialog['values'][field_key] = text

    def _activate(self):
        if self.focus == 2:
            self.focus = 0
            return
        if self.page == 1 and self.focus == 1:
            self.focus = 0
            return
        entry = self.focused()
        if entry is None:
            return
        if self.page == 0:
            action = entry['action']
            if action == 'group.open':
                self.page, self.group, self.focus = 1, entry['group'], 0
                self._refresh_needed = True
            elif action == 'mode.next':
                self.mode_next()
            elif action.endswith('.toggle'):
                self.toggle(action.split('.')[0])
            elif entry.get('confirm'):
                self.confirm(self.tr('停止核心？流量转发将中断。', 'Stop the core? Traffic forwarding will pause.'), action)
            else:
                self.start_action(action, entry.get('payload'))
        elif self.page == 1:
            group = self.current_group()
            if not group.get('manual', False):
                self.set_message(self.tr('此策略组由核心自动选择，不能手动切换。', 'The core manages this group automatically.'))
            else:
                self.start_action('node.select', {'name': entry['name'], 'group': group.get('name', '')})
        elif self.page == 2:
            self.start_action('profile.switch', {'id': entry['id']})
        elif self.page == 3:
            self.preview(self.tr('流量明细', 'Traffic details'), entry)
        elif self.page == 4:
            self.edit_setting(entry[0])
        elif self.diagnostic_view == 'resources':
            self.start_action('provider.update', {'name': entry.get('name'), 'kind': entry.get('kind', 'proxy')})
        else:
            self.preview(self.tr('详情', 'Details'), entry)

    def mode_next(self):
        current = self.data.get('mode')
        next_mode = MODES[(MODES.index(current) + 1) % len(MODES)] if current in MODES else 'rule'
        self.start_action('mode.set', {'mode': next_mode})

    def toggle(self, kind):
        if kind == 'lan':
            core = self.data.get('core') or {}
            enabled = bool(core.get('allow_lan', core.get('lan', False)))
        else:
            state = self.data.get('system_proxy' if kind == 'proxy' else 'tun') or {}
            enabled = bool(state.get('enabled'))
        self.start_action(kind + '.set', {'enabled': not enabled})

    def edit_setting(self, key):
        if key == 'backup':
            self.form(self.tr('创建备份', 'Create backup'), 'backup.create',
                      [self.field('path', '保存路径（留空自动）', 'Output path (blank = automatic)'),
                       self.field('include_stats', '包含历史统计 true/false', 'Include statistics true/false', 'false', 'bool')])
            return
        if key == 'restore':
            self.form(self.tr('恢复备份', 'Restore backup'), 'backup.restore',
                      [self.field('path', '备份文件', 'Backup file', required=True),
                       self.field('include_profiles', '恢复配置 true/false', 'Restore profiles true/false', 'true', 'bool'),
                       self.field('include_settings', '恢复设置 true/false', 'Restore settings true/false', 'true', 'bool'),
                       self.field('include_stats', '恢复统计 true/false', 'Restore statistics true/false', 'false', 'bool')])
            return
        if key == 'clear':
            self.confirm(self.tr('清空全部流量历史？此操作不可撤销。', 'Clear all traffic history? This cannot be undone.'), 'stats.clear')
            return
        value = self.data.get('settings', {}).get(key)
        if key in ENUMS:
            choices = ENUMS[key]
            following = choices[(choices.index(value) + 1) % len(choices)] if value in choices else choices[0]
            self.start_action('settings.set', {'key': key, 'value': following})
        elif isinstance(value, bool):
            self.start_action('settings.set', {'key': key, 'value': not value})
        else:
            field_type = 'int' if isinstance(value, int) else 'float' if isinstance(value, float) else 'str'
            if key in {'refresh_seconds', 'stats_sample_seconds'}:
                field_type = 'float'
            field = self.field('value', key, key, '' if key == 'control_token' else value or '', field_type,
                               sensitive=key in {'control_token', 'test_url'})
            self.form(self.tr('编辑设置 · ', 'Edit setting · ') + key, 'settings.set', [field], {'key': key})

    def field(self, key, zh, en, value='', kind='str', required=False, sensitive=False):
        return {'key': key, 'label': self.tr(zh, en), 'value': value, 'type': kind,
                'required': required, 'sensitive': sensitive}

    def profile_command(self, key):
        profile = self.focused_profile()
        if key in {'n', 'i'}:
            fields = [self.field('name', '显示名称', 'Display name', required=True),
                      self.field('url' if key == 'n' else 'path', '订阅链接' if key == 'n' else '本地YAML路径',
                                 'Subscription URL' if key == 'n' else 'Local YAML path', required=True,
                                 sensitive=key == 'n')]
            self.form(self.tr('新增订阅', 'Add subscription') if key == 'n' else self.tr('导入配置', 'Import profile'),
                      'profile.add_url' if key == 'n' else 'profile.add_local', fields)
            return
        if key == 'U':
            self.start_action('profile.update', {'scope': 'all'})
            return
        if not profile:
            self.set_message(self.tr('没有选中的配置。', 'No profile is focused.'))
            return
        payload = {'id': profile['id']}
        if key == 'u':
            self.start_action('profile.update', payload)
        elif key == 'c':
            current = next((p for p in self.data.get('profiles', []) if p.get('active')), None)
            if current:
                self.start_action('profile.update', {'id': current['id']})
        elif key == 'v':
            self.start_action('profile.summary', payload)
        elif key == 'N':
            self.form(self.tr('重命名', 'Rename profile'), 'profile.rename',
                      [self.field('name', '显示名称', 'Display name', profile.get('name', ''), required=True)], payload)
        elif key == 'm':
            fields = [self.field('url', '新订阅链接（留空保留）', 'New URL (blank = keep)', sensitive=True),
                      self.field('interval_seconds', '更新间隔秒（0跟随默认）', 'Update seconds (0 = default)',
                                 profile.get('interval_seconds', 0), 'int')]
            self.form(self.tr('订阅与更新', 'Subscription and update'), 'profile.metadata', fields, payload)
        elif key == 'e':
            self._editor_id = profile['id']
            self.start_action('profile.editor_path', payload)
        elif key == 'E':
            self.form(self.tr('导出完整配置（含凭据，私有文件）', 'Export full profile (private file, includes credentials)'),
                      'profile.export', [self.field('path', '保存路径', 'Output path', required=True)], payload)
        elif key == 'd':
            if profile.get('active'):
                alternatives = [p for p in self.data.get('profiles', []) if p['id'] != profile['id']]
                if not alternatives:
                    self.set_message(self.tr('当前配置需要替代配置后才能删除。', 'Add an alternative before deleting the active profile.'), True)
                    self.confirm(self.tr('删除将被拒绝：当前配置没有替代项。', 'Deletion will be refused: no replacement exists.'),
                                 'profile.delete', payload)
                    return
                payload['replacement'] = alternatives[0]['id']
                title = self.tr('切换到 %s 后删除当前配置？', 'Switch to %s, then delete the current profile?') % label(alternatives[0]['name'])
            else:
                title = self.tr('删除选中的配置？', 'Delete the focused profile?')
            self.confirm(title, 'profile.delete', payload)

    def help(self):
        keys = self.help_lines()
        self.preview(self.tr('按键帮助', 'Keyboard help'), '\n'.join(keys))

    def help_lines(self):
        common = self.tr('1–6 切页  Tab/Shift+Tab 切区  ↑↓ j/k 移动  PgUp/PgDn 翻页',
                         '1–6 pages  Tab/Shift+Tab regions  ↑↓ j/k move  PgUp/PgDn scroll')
        common2 = self.tr('Enter 操作  / 搜索  Esc 返回/取消测速  r 刷新  q 退出',
                          'Enter activate  / search  Esc back/cancel tests  r refresh  q quit')
        specific = (
            self.tr('o 启动  x 停止（确认） R 重启  m 循环模式  P 系统代理  T TUN  L 局域网',
                    'o start  x stop (confirm)  R restart  m cycle mode  P system proxy  T TUN  L LAN'),
            self.tr('g/G 策略组  t 当前行  c 使用中  a 本组测速  A 全部测速  s 排序  v 详情',
                    'g/G groups  t focused test  c current test  a group test  A all tests  s sort  v details'),
            self.tr('n 新订阅  i 本地导入  u/c/U 更新选中/当前/全部  N 重命名  m 链接/间隔  e 编辑  v 预览  E 导出  d 删除',
                    'n URL  i import  u/c/U update focused/current/all  N rename  m URL/interval  e edit  v preview  E export  d delete'),
            self.tr('p 日/周/月  v 应用/域名/节点排行  s 排序  d 日期  [/] 前/后范围  h 时间分布  g 中断  E CSV导出  D 清空（确认）',
                    'p day/week/month  v app/domain/node rank  s sort  d date  [/] previous/next range  h timeline  g gaps  E CSV  D clear (confirm)'),
            self.tr('Enter 修改  b 创建备份  I 选择内容恢复  D 清理统计；地址与认证分开保存',
                    'Enter edit  b create backup  I restore selected contents  D clear traffic; URL and token saved separately'),
            self.tr('v 日志/状态/资源/关于  l 日志级别  f 跟随/暂停  / 搜索  d 详情  E 导出日志  B 诊断包  Enter 更新资源',
                    'v logs/status/resources/about  l level  f follow/pause  / search  d details  E export logs  B bundle  Enter update resource'),
        )[self.page]
        return [common, common2, specific,
                self.tr('TUN 待确认：Enter 保留、Esc 恢复、q 恢复后退出。',
                        'Unconfirmed TUN: Enter keep, Esc restore, q restore then quit.'),
                self.tr('输入：Tab 切字段，Ctrl+U 清空，Enter 提交，Esc 取消。',
                        'Inputs: Tab next field, Ctrl+U clear, Enter submit, Esc cancel.'),
                self.tr('退出等待变更任务结束，保留核心和已确认的 TUN。',
                        'Exit waits for transactions and keeps the core and confirmed TUN running.')]

    def footer(self):
        prefix = self.tr('q退出 ?帮助 r刷新 ', 'q quit ? help r refresh ')
        specific = (
            self.tr('Enter操作 m模式 P系统代理 T虚拟网卡 L局域网', 'Enter activate m mode P proxy T TUN L LAN'),
            self.tr('Enter选择 t测速 a本组 A全部 g切组 /搜索 s排序', 'Enter select t test a group A all g groups /search s sort'),
            self.tr('Enter启用 n新增 u更新 v预览 e编辑 E导出 d删除', 'Enter activate n add u update v preview e edit E export d delete'),
            self.tr('p周期 v排行 s排序 d日期 h分布 E导出', 'p period v rank s sort d date h timeline E export'),
            self.tr('Enter编辑 b备份 I恢复 D清理', 'Enter edit b backup I restore D clear'),
            self.tr('v子页 l级别 f跟随 /搜索 E日志 B诊断包', 'v view l level f follow /search E logs B bundle'),
        )[self.page]
        return prefix + specific

    def handle_key(self, key):
        if key == -1 or key is None:
            return
        codes = {curses.KEY_UP: 'UP', curses.KEY_DOWN: 'DOWN', curses.KEY_LEFT: 'LEFT',
                 curses.KEY_RIGHT: 'RIGHT', curses.KEY_NPAGE: 'PGDN', curses.KEY_PPAGE: 'PGUP',
                 curses.KEY_HOME: 'HOME', curses.KEY_END: 'END', curses.KEY_BTAB: 'BTAB',
                 curses.KEY_BACKSPACE: 'BACKSPACE', curses.KEY_DC: 'DELETE', curses.KEY_ENTER: 'ENTER',
                 curses.KEY_RESIZE: 'RESIZE'}
        if isinstance(key, int):
            key = codes.get(key, chr(key) if 0 <= key <= 255 else '')
        key = {'\n': 'ENTER', '\r': 'ENTER', '\x1b': 'ESC', '\t': 'TAB',
               '\x7f': 'BACKSPACE', '\b': 'BACKSPACE', '\x15': 'CLEAR', '\x03': 'INTERRUPT'}.get(key, key)
        if key == 'RESIZE':
            return
        if self.pending and key in {'ENTER', 'ESC', 'q', 'INTERRUPT'}:
            if key in {'q', 'INTERRUPT'}:
                self.request_exit()
            elif not self.busy:
                self.start_action('tun.confirm' if key == 'ENTER' else 'tun.rollback')
            return
        if self.dialog:
            self._input_key(key)
            return
        if key in {'q', 'INTERRUPT'}:
            self.request_exit()
        elif key in {'1', '2', '3', '4', '5', '6'}:
            self.page, self.focus = int(key) - 1, 0
            self._refresh_needed = True
        elif key in {'TAB', 'BTAB'}:
            regions = (0, 1, 2) if self.page == 1 else (0, 2)
            index = regions.index(self.focus) if self.focus in regions else 0
            self.focus = regions[(index + (-1 if key == 'BTAB' else 1)) % len(regions)]
        elif key in {'UP', 'k', 'DOWN', 'j', 'PGUP', 'PGDN'}:
            self.move((-1 if key in {'UP', 'k', 'PGUP'} else 1) * (8 if key in {'PGUP', 'PGDN'} else 1))
        elif key in {'HOME', 'END'}:
            self.cursors[self.page] = 0 if key == 'HOME' else max(0, len(self.entries()) - 1)
            if self.page == 5:
                self.follow = key == 'END'
        elif key == 'ENTER':
            self._activate()
        elif key == '/':
            self._search()
        elif key == 'ESC':
            if self.cancel_event is not None and self.busy in {'node.test', 'nodes.test'}:
                self.cancel_event.set()
                self.set_message(self.tr('已请求取消，正在等待正在测试的节点结束。', 'Cancellation requested; waiting for active tests.'))
            else:
                self.searches[self.page] = ''
                self._refresh_needed = True
        elif key == 'r':
            self.request_refresh(force=True)
        elif key == '?':
            self.help()
        elif self.page == 0:
            if key in {'o', 'x', 'R'}:
                action = {'o': 'core.start', 'x': 'core.stop', 'R': 'core.restart'}[key]
                if key == 'x':
                    self.confirm(self.tr('停止核心？流量转发将中断。', 'Stop the core? Traffic forwarding will pause.'), action)
                else:
                    self.start_action(action)
            elif key == 'm':
                self.mode_next()
            elif key in {'P', 'T', 'L'}:
                self.toggle({'P': 'proxy', 'T': 'tun', 'L': 'lan'}[key])
        elif self.page == 1:
            if key in {'g', 'G', 'LEFT', 'RIGHT'}:
                self.cycle_group(-1 if key in {'G', 'LEFT'} else 1)
            elif key == 's':
                choices = ('subscription', 'name', 'delay')
                self.sort = choices[(choices.index(self.sort) + 1) % len(choices)]
            elif key == 'v' and self.focused_node():
                self.preview(self.tr('节点详情', 'Node details'), self.focused_node())
            elif key in {'t', 'c', 'a', 'A'}:
                node, group = self.focused_node(), self.current_group()
                if key == 't' and not node:
                    return
                payload = {'group': group.get('name', '')}
                if key in {'t', 'c'}:
                    payload.update(name=node['name'] if key == 't' else group.get('now'), scope='current')
                    self.start_action('node.test', payload)
                else:
                    payload['scope'] = 'all' if key == 'A' else 'group'
                    self.start_action('nodes.test', payload)
        elif self.page == 2:
            self.profile_command(key)
        elif self.page == 3:
            if key == 'p':
                periods = ('day', 'week', 'month')
                self.period = periods[(periods.index(self.period) + 1) % len(periods)]
                self._refresh_needed = True
            elif key == 'v':
                ranks = ('app', 'domain', 'node')
                self.rank = ranks[(ranks.index(self.rank) + 1) % len(ranks)]
                self._refresh_needed = True
            elif key == 's':
                sorts = ('total', 'name', 'upload', 'download')
                self.rank_sort = sorts[(sorts.index(self.rank_sort)+1) % len(sorts)]
            elif key in {'h', 'g'}:
                self.preview(self.tr('时间分布', 'Time distribution') if key == 'h' else self.tr('采集中断', 'Collection gaps'),
                             self.data.get('stats', {}).get('timeline' if key == 'h' else 'gaps', []))
            elif key == 'd':
                self.form(self.tr('统计日期', 'Traffic date'), 'context.date',
                          [self.field('date', 'YYYY-MM-DD（留空为今天）', 'YYYY-MM-DD (blank = today)', self.date)])
            elif key in {'[', ']'}:
                from datetime import date, timedelta
                try:
                    chosen = self.date or self.data.get('stats', {}).get('date')
                    current = date.fromisoformat(chosen) if chosen else date.today()
                except ValueError:
                    current = date.today()
                if self.period == 'month':
                    index = current.year * 12 + current.month - 1 + (-1 if key == '[' else 1)
                    current = date(index // 12, index % 12 + 1, 1)
                else:
                    current += timedelta(days=(7 if self.period == 'week' else 1) * (-1 if key == '[' else 1))
                self.date, self._refresh_needed = current.isoformat(), True
            elif key == 'E':
                self.form(self.tr('导出CSV', 'Export CSV'), 'stats.export',
                          [self.field('path', '保存路径（留空自动）', 'Output path (blank = automatic)')],
                          {'period': self.period, 'date': self.date or None, 'rank': self.rank})
            elif key == 'D':
                self.confirm(self.tr('清空全部流量历史？此操作不可撤销。', 'Clear all traffic history? This cannot be undone.'), 'stats.clear')
        elif self.page == 4:
            if key in {'b', 'I', 'D'}:
                self.edit_setting({'b': 'backup', 'I': 'restore', 'D': 'clear'}[key])
        elif self.page == 5:
            if key == 'v':
                views = ('logs', 'status', 'resources', 'about')
                self.diagnostic_view = views[(views.index(self.diagnostic_view) + 1) % len(views)]
                self.cursors[5], self.offsets[5] = 0, 0
                self._refresh_needed = True
            elif key == 'l':
                levels = ('all', 'debug', 'info', 'warning', 'error')
                self.log_level = levels[(levels.index(self.log_level) + 1) % len(levels)]
                self._refresh_needed = True
            elif key == 'f':
                self.follow = not self.follow
            elif key == 'd':
                self.preview(self.tr('详情', 'Details'), self.focused() or {})
            elif key in {'E', 'B'}:
                self.form(self.tr('脱敏导出', 'Redacted export'), 'diagnostic.export',
                          [self.field('path', '保存路径（留空自动）', 'Output path (blank = automatic)')],
                          {'kind': 'bundle' if key == 'B' else 'logs', 'log_level': self.log_level,
                           'log_search': self.searches[5]})


def init_theme(settings=None, terminal=curses):
    """Use bounded color pairs, honor light/auto/8-color/monochrome settings."""
    settings = settings or {}
    fallback = _VISUALS._mono_theme()
    if settings.get('color_mode') == 'none':
        return fallback
    try:
        if not terminal.has_colors():
            return fallback
        terminal.start_color()
        colors = terminal.COLORS
        if colors < 8 or terminal.COLOR_PAIRS <= 14:
            return fallback
        rich = colors >= 256 and settings.get('color_mode') != '8'
        theme = settings.get('theme', 'dark')
        background_hint = os.environ.get('COLORFGBG', '').split(';')[-1]
        light = theme == 'light' or theme == 'auto' and background_hint in {'7', '15'}
        if rich:
            background, surface, raised = (255, 254, 252) if light else (233, 235, 236)
            text, muted, border = (234, 240, 248) if light else (255, 246, 239)
            accent = settings.get('accent', '#ff504e')
            rgb = [int(accent[i:i+2], 16) for i in (1, 3, 5)] if re.fullmatch(r'#[0-9a-fA-F]{6}', accent) else [255, 80, 78]
            levels = (0, 95, 135, 175, 215, 255)
            nearest = [min(range(6), key=lambda i: abs(levels[i]-channel)) for channel in rgb]
            coral = 16 + 36 * nearest[0] + 6 * nearest[1] + nearest[2]
            healthy = 28 if light else 78
        else:
            background = surface = terminal.COLOR_WHITE if light else terminal.COLOR_BLACK
            text = muted = terminal.COLOR_BLACK if light else terminal.COLOR_WHITE
            raised = terminal.COLOR_CYAN
            border, coral, healthy = text, terminal.COLOR_RED, terminal.COLOR_GREEN
        palette = (('base', text, background), ('surface', text, surface), ('raised', text, raised),
                   ('muted', muted, background), ('border', border, background), ('coral', coral, background),
                   ('nav', background, coral), ('healthy', healthy, background),
                   ('healthy_surface', healthy, surface), ('healthy_raised', healthy, raised),
                   ('muted_raised', muted, raised), ('coral_raised', coral, raised), ('muted_surface', muted, surface))
        result = {}
        for index, (role, foreground, back) in enumerate(palette, 1):
            terminal.init_pair(index, foreground, back)
            result[role] = terminal.color_pair(index)
        result['nav'] |= curses.A_BOLD
        return result
    except (curses.error, AttributeError, ValueError):
        return fallback


class _Painter:
    def __init__(self, screen, model, theme):
        self.screen, self.model, self.theme = screen, model, theme
        self.rows, self.cols = screen.getmaxyx()
        self.ascii = model.data.get('settings', {}).get('glyph_mode') == 'ascii'

    def put(self, y, x, text, role='base', width=None, bold=False):
        if not 0 <= y < self.rows or not 0 <= x < self.cols - 1:
            return
        limit = min(self.cols - x - 1, width if width is not None else self.cols)
        if limit <= 0:
            return
        value = fit_cells(_FLAGS.sub('', redact(text)), limit)
        if self.ascii:
            value = value.translate(str.maketrans({'—': '-', '…': '.', '│': '|', '─': '-', '×': 'x', '·': ':'}))
        try:
            self.screen.addstr(y, x, value, self.theme.get(role, 0) | (curses.A_BOLD if bold else 0))
        except curses.error:
            pass

    def fill(self, y, x, height, width, role='base'):
        for row in range(max(0, y), min(self.rows, y + height)):
            self.put(row, max(0, x), ' ' * max(0, width), role, width)

    def box(self, y, x, height, width, title='', focused=False, role='surface'):
        if width < 4 or height < 3:
            return
        self.fill(y, x, height, width, role)
        horizontal, vertical = ('-', '|') if self.ascii else ('─', '│')
        corners = ('+', '+', '+', '+') if self.ascii else ('┌', '┐', '└', '┘')
        edge = 'coral' if focused else 'border'
        self.put(y, x, corners[0] + horizontal * (width - 2) + corners[1], edge, width)
        self.put(y+height-1, x, corners[2] + horizontal * (width-2) + corners[3], edge, width)
        for row in range(y+1, y+height-1):
            self.put(row, x, vertical, edge, 1)
            self.put(row, x+width-1, vertical, edge, 1)
        if title:
            self.put(y, x+2, ' ' + short(title, width-6, self.ascii) + ' ', edge, width-4, True)


def draw(screen, model, theme=None):
    """Responsive terminal cells, with independent focus and active markers."""
    theme = theme or _VISUALS._mono_theme()
    painter = _Painter(screen, model, theme)
    rows, cols = painter.rows, painter.cols
    tr, put, box = model.tr, painter.put, painter.box
    try:
        screen.bkgd(' ', theme['base'])
    except (curses.error, AttributeError):
        pass
    screen.erase()
    painter.fill(0, 0, rows, cols)
    if cols < 60 or rows < 15:
        put(0, 0, 'Mihomo · ' + tr('终端过小', 'Window too small'), bold=True)
        put(1, 0, tr('至少60列x15行；q退出', 'Minimum 60 columns x 15 rows; q quit'), 'muted')
        if model.pending:
            put(2, 0, 'TUN ' + tr('待确认', 'unconfirmed') + ': %ds' % model.remaining, 'coral')
            put(3, 0, tr('Enter保留 Esc恢复 q恢复后退出', 'Enter keep; Esc restore; q restore/quit'))
        if model.busy:
            put(4, 0, model.message, 'coral')
        try:
            screen.refresh()
        except curses.error:
            pass
        return
    wide = cols >= 110 and rows >= 28
    standard = cols >= 80 and rows >= 24
    rail = 16 if wide else 0
    left, width = (rail + 2, cols - rail - 4) if wide else (1, cols - 3)
    body_top = 9 if wide else 4 if standard else 3
    body_bottom = rows - 4
    core, api = model.data.get('core') or {}, model.data.get('api') or {}
    active = (tr('运行中', 'Running') if core.get('active') is True else tr('已停止', 'Stopped')
              if core.get('active') is False else tr('未提供', 'Not provided'))
    api_status = api.get('status', 'unknown')
    statuses = {'connected': tr('已连接', 'Connected'), 'ok': tr('已连接', 'Connected'),
                'stale': tr('缓存/失联', 'Cached/offline'), 'offline': tr('接口失联', 'API offline'),
                'auth_failed': tr('认证失败', 'Auth failed'), 'stopped': tr('服务已停止', 'Service stopped'),
                'authentication': tr('认证失败', 'Auth failed'), 'unreachable': tr('接口失联', 'API offline'),
                'unsupported': tr('接口未提供', 'API unsupported'), 'invalid_response': tr('接口格式错误', 'Invalid API response'),
                'loading': tr('读取中', 'Loading')}
    status = '%s  %s | API %s' % (active, model.data.get('mode', '—'), statuses.get(api_status, label(api_status)))
    if wide:
        painter.fill(0, 0, rows-1, rail, 'surface')
        put(1, 1, 'MIHOMO', 'surface', rail-2, True)
        put(2, 1, 'TUI ' + VERSION, 'muted_surface', rail-2)
        for index, names in enumerate(PAGES):
            role = 'nav' if model.page == index else 'muted_surface'
            y = 5 + index * 2
            painter.fill(y, 1, 1, rail-2, role)
            put(y, 1, ('> ' if index == model.page else '  ') + str(index+1) + ' ' + tr(*names), role, rail-2, index == model.page)
        put(rows-4, 1, tr('? 按键帮助', '? key help'), 'muted_surface', rail-2)
        put(rows-3, 1, tr('q 退出', 'q quit'), 'muted_surface', rail-2)
        put(1, left, model.page_label(), bold=True)
        put(2, left, status, 'muted', width)
        cards = [(tr('核心', 'Core'), active, core.get('version', '—')),
                 (tr('当前出口', 'Current exit'), label(model.current_group().get('now') or model.data.get('selected') or '—'),
                  label(model.current_group().get('name') or '—')),
                 (tr('系统代理', 'System proxy'), model.enabled(model.data.get('system_proxy')), tr('GNOME桌面应用', 'GNOME desktop apps')),
                 ('TUN', tr('待确认 %ds', 'Confirm %ds') % model.remaining if model.pending else model.enabled(model.data.get('tun')),
                  tr('虚拟网卡', 'Virtual interface'))]
        card_width = (width - 6) // 4
        for index, (title, value, detail) in enumerate(cards):
            x = left + index * (card_width + 2)
            actual = width - (x-left) if index == 3 else card_width
            box(4, x, 4, actual, title)
            put(5, x+2, short(value, actual-4, painter.ascii), 'surface', actual-4, True)
            put(6, x+2, short(detail, actual-4, painter.ascii), 'muted_surface', actual-4)
    else:
        put(0, 1, 'Mihomo · ' + model.page_label(), bold=True)
        if standard:
            x = 1
            for index, names in enumerate(PAGES):
                text = '%s%d %s' % ('>' if index == model.page else ' ', index+1, tr(*names))
                put(1, x, text, 'nav' if index == model.page else 'muted', cell_width(text))
                x += cell_width(text) + 1
            put(2, 1, status, 'muted', width)
            put(3, 1, tr('出口：', 'Exit: ') + label(model.current_group().get('now') or model.data.get('selected') or '—'), 'muted', width)
        else:
            put(1, 1, status, 'muted', width)
            put(2, 1, tr('1–6切页 ?帮助  出口 ', '1–6 pages ? help  Exit ') + label(model.current_group().get('now') or '—'), 'muted', width)

    detail_width = 26 if wide and model.page in {1, 2, 4} else 0
    main_width = width - detail_width - 2 if detail_width else width
    body_height = body_bottom - body_top
    subtitle = model.page_label()
    if model.page == 1:
        subtitle = tr('策略组 ', 'Group ') + label(model.current_group().get('name') or '—')
    elif model.page == 3:
        stats = model.data.get('stats') or {}
        date_range = '%s—%s' % (stats['range_start'], stats['range_end']) if stats.get('range_start') and stats.get('range_end') else model.date or tr('今天', 'today')
        subtitle = '%s / %s · %s' % (model.period, model.rank, date_range)
    elif model.page == 5:
        subtitle = model.diagnostic_view + ' · ' + model.log_level + (' · FOLLOW' if model.follow else ' · PAUSED')
    box(body_top, left, body_height, main_width, subtitle, focused=model.focus == 0, role='base')
    inner_left, inner_width = left+2, main_width-4
    list_top = body_top+1
    if model.page == 0:
        stats = model.data.get('stats') or {}
        traffic = core.get('traffic') or {}
        upload_rate = core.get('upload_rate', traffic.get('up', traffic.get('upload')))
        download_rate = core.get('download_rate', traffic.get('down', traffic.get('download')))
        put(list_top, inner_left, tr('实时 ↑ %s/s ↓ %s/s  连接 %s  内存 %s', 'Live ↑ %s/s ↓ %s/s  Connections %s  Memory %s') %
            (size(upload_rate), size(download_rate), core.get('connections', '—'), size(core.get('memory'))), 'muted', inner_width)
        put(list_top+1, inner_left, tr('本次核心 ↑ %s ↓ %s  今日 %s', 'Core session ↑ %s ↓ %s  Today %s') %
            (size(core.get('upload_total', core.get('uploadTotal'))), size(core.get('download_total', core.get('downloadTotal'))),
             size(stats.get('total'))), 'muted', inner_width)
        current = next((p for p in model.data.get('profiles', []) if p.get('active')), {})
        put(list_top+2, inner_left, tr('配置 ', 'Profile ') + label(current.get('name', '—')) +
            tr('  套餐 ', '  Subscription ') + subscription_summary(current.get('subscription_info'), tr), 'muted', inner_width)
        list_top += 3
        if standard:
            uptime = core.get('uptime')
            if isinstance(uptime, (int, float)) and uptime >= 0:
                seconds = int(uptime)
                uptime = '%02d:%02d:%02d' % (seconds//3600, seconds//60 % 60, seconds % 60)
            else:
                uptime = '—'
            put(list_top, inner_left, tr('运行 ', 'Uptime ') + uptime + '  ' +
                tr('代理 ', 'Proxy ') + label(model.data.get('local_proxy', '—')), 'muted', inner_width)
            list_top += 1
            exit_info = model.data.get('exit') or {}
            if exit_info:
                put(list_top, inner_left, tr('出口检测 ', 'Exit check ') + label(exit_info.get('ip') or exit_info.get('status', '—')) +
                    '  ' + label(exit_info.get('tested_at', '')), 'muted', inner_width)
                list_top += 1
    elif model.page == 1:
        group = model.current_group()
        group_label = '%s · %s · %s' % (label(group.get('type', '—')),
                          tr('手动选择', 'Manual') if group.get('manual') else tr('自动策略', 'Automatic'),
                          tr('排序 ', 'Sort ') + model.sort)
        put(list_top, inner_left, group_label, 'coral' if model.focus == 1 else 'muted', inner_width)
        put(list_top+1, inner_left, tr('>焦点 *使用中  搜索：', '>focus *active  Search: ') + model.searches[1], 'muted', inner_width)
        list_top += 2
    elif model.page == 2:
        put(list_top, inner_left, tr('原始规则与策略组保留；订阅凭据隐藏', 'Original rules/groups preserved; credentials hidden'), 'muted', inner_width)
        list_top += 1
    elif model.page == 3:
        stats = model.data.get('stats') or {}
        empty_reason = stats.get('empty_reason')
        if empty_reason:
            put(list_top, inner_left, empty_reason, 'muted', inner_width)
            put(list_top+1, inner_left, tr('没有历史数据；后台采集开始后建立统计。', 'No history. Collection establishes future statistics.'), 'muted', inner_width)
            list_top += 2
        else:
            collection = stats.get('status')
            collection_status = {'collecting': tr('采集中', 'Collecting'), 'stale': tr('采集中断', 'Collection interrupted'),
                                 'waiting': tr('等待采集', 'Waiting'), 'unavailable': tr('不可用', 'Unavailable')}.get(collection, label(collection or '—'))
            put(list_top, inner_left, '↑ %s   ↓ %s   %s %s' % (size(stats.get('upload')), size(stats.get('download')),
                tr('合计', 'Total'), size(stats.get('total'))) + '  ' + collection_status, 'base', inner_width, True)
            paths = stats.get('paths') or {}
            put(list_top+1, inner_left, tr('代理 %s  直连 %s  未分类 %s', 'Proxy %s  Direct %s  Unclassified %s') %
                (size(paths.get('proxy')), size(paths.get('direct')), size(paths.get('unclassified'))), 'muted', inner_width)
            coverage = stats.get('coverage')
            coverage_text = ('%.1f%%' % coverage) if isinstance(coverage, (int, float)) else '—'
            put(list_top+2, inner_left, tr('归因覆盖 ', 'Attribution ') + coverage_text + '  ' +
                tr('采集起点 ', 'Since ') + label(stats.get('started_at') or '—'), 'muted', inner_width)
            put(list_top+3, inner_left, tr('短连接可能遗漏；中断 %s · 时区 %s', 'Short connections may be missed; gaps %s · TZ %s') %
                (len(stats.get('gaps') or []), stats.get('timezone', '—')), 'muted', inner_width)
            list_top += 4
            if wide and body_height >= 15 and model.data.get('settings', {}).get('show_trend', True):
                timeline = (stats.get('timeline') or [])[-min(4, max(0, body_height-11)):]
                maximum = max((float(row.get('total') or 0) for row in timeline), default=0)
                for row in timeline:
                    bar = int(float(row.get('total') or 0) / maximum * 18) if maximum else 0
                    put(list_top, inner_left, '%s %-18s %s' % (label(row.get('label', '')), '#' * bar, size(row.get('total'))), 'muted', inner_width)
                    list_top += 1
    elif model.page == 4:
        put(list_top, inner_left, tr('Enter 编辑/循环选项 · b备份 I恢复', 'Enter edit/cycle choices · b backup I restore'), 'muted', inner_width)
        list_top += 1
    elif model.page == 5:
        last_error = (model.data.get('diagnostics') or {}).get('last_error') or api.get('message')
        put(list_top, inner_left, tr('当前问题：', 'Current issue: ') + label(last_error or tr('未发现', 'None reported')), 'coral' if last_error else 'muted', inner_width)
        list_top += 1
    entries = model.entries()
    visible = max(0, body_top+body_height-1-list_top)
    cursor = min(model.cursors[model.page], max(0, len(entries)-1))
    start = model.offsets[model.page]
    if cursor < start:
        start = cursor
    elif visible and cursor >= start+visible:
        start = cursor-visible+1
    start = max(0, min(start, max(0, len(entries)-visible)))
    model.offsets[model.page] = start
    for offset, entry in enumerate(entries[start:start+visible]):
        index, y = start+offset, list_top+offset
        focused = index == cursor and model.focus == 0
        role = 'raised' if focused else 'base'
        painter.fill(y, left+1, 1, main_width-2, role)
        put(y, left+1, '>' if focused else ' ', 'coral_raised' if focused else role, 1, focused)
        if model.page == 0:
            value = ('  ' + label(entry.get('value'))) if entry.get('value') is not None else ''
            put(y, inner_left, label(entry['name']) + value, role, inner_width, focused)
        elif model.page == 1:
            current = entry.get('name') == model.current_group().get('now')
            put(y, inner_left, '*' if current else ' ', 'healthy_raised' if focused else 'healthy', 1, current)
            delay = ('%d ms' % entry['delay']) if isinstance(entry.get('delay'), (int, float)) else (
                tr('失败/超时', 'Failed/timeout') if entry.get('tested') else tr('未测试', 'Untested'))
            if entry.get('status') in ('failed', 'timeout'):
                delay = (tr('失败 旧%dms', 'Fail old%dms') % entry['delay'] if isinstance(entry.get('delay'), (int,float))
                         else tr('失败/超时', 'Failed/timeout'))
            elif entry.get('status') == 'testing':
                delay = tr('测试中', 'Testing')
            protocol_width = 11 if main_width >= 58 else 0
            delay_width = 13
            name_width = inner_width-4-delay_width-protocol_width
            put(y, inner_left+2, short(entry.get('name'), name_width, painter.ascii), role, name_width, focused)
            if protocol_width:
                put(y, inner_left+2+name_width, short(entry.get('type', ''), protocol_width-1, painter.ascii), role, protocol_width)
            put(y, left+main_width-delay_width-2, delay, role, delay_width)
        elif model.page == 2:
            marker = '*' if entry.get('active') else ' '
            put(y, inner_left, marker + ' ' + short(entry.get('name'), inner_width-17, painter.ascii), role, inner_width-13, focused)
            put(y, left+main_width-15, entry.get('source', 'local'), 'muted_raised' if focused else 'muted', 12)
        elif model.page == 3:
            put(y, inner_left, short(entry.get('name', ''), inner_width-16, painter.ascii), role, inner_width-16, focused)
            put(y, left+main_width-16, size(entry.get('total')), role, 13)
        elif model.page == 4:
            key, zh, en = entry
            value = model.data.get('settings', {}).get(key)
            if key == 'control_token':
                value = tr('已设置', 'Configured') if value else tr('未设置', 'Unset')
            elif isinstance(value, bool):
                value = tr('开启', 'On') if value else tr('关闭', 'Off')
            value = label(value) if value is not None else tr('打开', 'Open')
            value_width = min(22, inner_width//3)
            put(y, inner_left, short(tr(zh, en), inner_width-value_width-2, painter.ascii), role, inner_width-value_width-2, focused)
            put(y, left+main_width-value_width-2, short(value, value_width-1, painter.ascii), role, value_width)
        else:
            if model.diagnostic_view == 'resources':
                value = '%s  %s  %s' % (entry.get('name', ''), entry.get('kind', ''), entry.get('status', '—'))
            else:
                value = '%s %s %s' % (entry.get('time', ''), entry.get('level', ''), entry.get('message', ''))
            put(y, inner_left, value.strip(), role, inner_width, focused)
    if not entries and model.page not in {3}:
        put(list_top, inner_left, tr('暂无数据；r 刷新，? 查看操作。', 'No data; r refresh, ? actions.'), 'muted', inner_width)
    if detail_width:
        x = left+main_width+2
        box(body_top, x, body_height, detail_width, tr('详情', 'Details'), role='base')
        focused = model.focused()
        lines = []
        if model.page == 1 and focused:
            lines = [label(focused.get('name')), label(focused.get('type')), tr('测试状态 ', 'Test status ') +
                     label(focused.get('status', '—')), tr('最近测试 ', 'Last test ') + label(focused.get('tested_at', '—')),
                     tr('使用中 ', 'Active ') + label(model.current_group().get('now', '—')),
                     tr('测速不改变节点', 'Tests keep node selection')]
        elif model.page == 2 and focused:
            lines = [label(focused.get('name')), label(focused.get('url_masked', 'local')),
                     tr('最近更新 ', 'Updated ') + label(focused.get('updated_at', '—')),
                     tr('节点/组/规则 ', 'Nodes/groups/rules ') + '%s/%s/%s' %
                     (focused.get('node_count', '—'), focused.get('group_count', '—'), focused.get('rule_count', '—')),
                     tr('更新间隔 ', 'Update interval ') + '%ss' % focused.get('interval_seconds', 0),
                     tr('套餐 ', 'Subscription ') + subscription_summary(focused.get('subscription_info'), tr),
                     tr('工具覆写 ', 'Managed overrides ') + label(', '.join(focused.get('managed_overrides') or [])),
                     tr('补充默认 ', 'Defaults added ') + label(focused.get('defaults_added') or tr('无', 'None')),
                     label(focused.get('last_error', ''))]
        elif model.page == 4 and focused:
            key = focused[0]
            lines = [tr(focused[1], focused[2]), key,
                     label(model.data.get('settings', {}).get(key, '')) if key != 'control_token' else tr('密钥默认隐藏', 'Token stays hidden'),
                     tr('Enter 保存设置', 'Enter save setting'),
                     tr('延迟测试非带宽测试', 'Latency is not bandwidth'),
                     tr('退出保留核心', 'Exit keeps the core')]
        for offset, line in enumerate(lines[:max(0, body_height-2)]):
            put(body_top+1+offset, x+2, short(line, detail_width-4, painter.ascii), 'muted', detail_width-4, offset == 0)
    timestamp = model.data.get('last_success_at') if model.data.get('cached') else model.data.get('updated_at')
    put(rows-4, left, '%s %d/%d  %s %s' % (model.page_label(), cursor+1 if entries else 0, len(entries),
        tr('缓存时间', 'Cached at') if model.data.get('cached') else tr('最后刷新', 'Updated'), label(timestamp or '—')), 'muted', width)
    message = model.message if model.message_error or model.busy or model.clock()-model.message_at < 6 else ''
    put(rows-3, left, message, 'coral' if model.message_error or model.exit_requested else 'base', width)
    hints = model.footer()
    if model.pending:
        hints = tr('Enter 保留  Esc 恢复  q 恢复后退出', 'Enter keep  Esc restore  q restore then quit')
    put(rows-2, left, hints, 'muted', width)
    if model.pending or model.dialog:
        _draw_dialog(painter, model, body_top, left, width, body_height)
    try:
        screen.refresh()
    except curses.error:
        pass


def _draw_dialog(painter, model, body_top, left, width, body_height):
    tr, put, box = model.tr, painter.put, painter.box
    if model.pending:
        dialog = {'kind': 'pending', 'title': tr('TUN 待确认', 'TUN confirmation')}
    else:
        dialog = model.dialog
    kind = dialog['kind']
    desired_height = 7 if kind in {'confirm', 'pending', 'search'} else min(18, 5+len(dialog.get('fields', []))*2) if kind == 'form' else 18
    height = min(max(5, desired_height), max(5, painter.rows-4))
    actual_width = min(84, width)
    y = max(1, min(painter.rows-height-1, body_top + max(0, (body_height-height)//2)))
    x = left+(width-actual_width)//2
    box(y, x, height, actual_width, dialog['title'], True, 'raised')
    if kind == 'pending':
        lines = [tr('剩余 %d 秒；未确认自动恢复', '%d seconds left; automatic restore when unconfirmed') % model.remaining,
                 tr('Enter 保留  Esc 恢复  q 恢复后退出', 'Enter keep  Esc restore  q restore then quit'), model.message]
    elif kind == 'confirm':
        lines = [dialog['title'], tr('Enter / y 确认    Esc / n 取消', 'Enter / y confirm    Esc / n cancel')]
    elif kind == 'search':
        text = dialog['text']
        cursor = dialog['cursor']
        lines = [text[:cursor] + '|' + text[cursor:], tr('Enter 保留搜索  Esc 取消', 'Enter keep search  Esc cancel')]
    elif kind == 'form':
        lines = []
        for index, field in enumerate(dialog['fields']):
            text = dialog['values'][field['key']]
            if field.get('sensitive'):
                text = '*' * min(len(text), 64)
            cursor = min(dialog['cursor'], len(text))
            value = text[:cursor]+'|'+text[cursor:] if index == dialog['field'] else text
            lines += [('> ' if index == dialog['field'] else '  ') + field['label'], '  ' + value]
        visible = height-3
        start = max(0, min(dialog['field']*2 - visible+2, max(0, len(lines)-visible)))
        lines = lines[start:start+visible]
        put(y+height-2, x+2, tr('Tab 切字段  Ctrl+U 清空  Enter 提交  Esc 取消', 'Tab field  Ctrl+U clear  Enter submit  Esc cancel'), 'muted_raised', actual_width-4)
    else:
        lines = dialog['lines'][dialog['offset']:dialog['offset']+height-3]
        put(y+height-2, x+2, tr('↑↓ PgUp/PgDn 浏览  Esc 关闭', '↑↓ PgUp/PgDn scroll  Esc close'), 'muted_raised', actual_width-4)
    for offset, line in enumerate(lines[:height-3]):
        put(y+1+offset, x+2, short(line, actual_width-4, painter.ascii), 'raised', actual_width-4, kind == 'pending' and offset == 0)


def subscription_summary(info, tr):
    if not isinstance(info, dict):
        return label(info) if info else tr('未提供', 'Not provided')
    used = info.get('used')
    if used is None and isinstance(info.get('upload'), (int, float)) and isinstance(info.get('download'), (int, float)):
        used = info['upload'] + info['download']
    text = '%s / %s' % (size(used), size(info.get('total')))
    if info.get('expires_at'):
        text += '  ' + tr('到期 ', 'Expires ') + label(info['expires_at'])[:10]
    return text


def _run_editor(screen, model):
    """Invoke a local editor as arguments, never via a shell or URL command."""
    request, model.editor_request = model.editor_request, None
    if not request or not request.get('path'):
        model.set_message(model.tr('无法准备配置草稿。', 'Could not prepare a profile draft.'), True)
        return
    try:
        editor = shlex.split(os.environ.get('VISUAL') or os.environ.get('EDITOR') or 'nano')
        if not editor:
            raise ValueError
        curses.def_prog_mode()
        curses.endwin()
        result = subprocess.run(editor + [str(request['path'])], check=False)
        if result.returncode:
            model.set_message(model.tr('编辑器未正常结束；配置保持不变。', 'Editor failed; profile unchanged.'), True)
            return
        data = secure_read(request['path'], expected_uid=os.geteuid(), private=True).decode('utf-8')
        active = next((p.get('active') for p in model.data.get('profiles', []) if p.get('id') == request['id']), False)
        model.confirm(model.tr('校验并保存%s？', 'Validate and save%s?') %
                      (model.tr('，同时应用当前配置', ', applying the active profile') if active else ''),
                      'profile.edit', {'id': request['id'], 'text': data, 'apply': bool(active)})
    except Exception as exc:
        model.set_message(_safe_error(exc, model.tr('', 'en') == 'en'), True)
    finally:
        try:
            curses.reset_prog_mode()
            screen.clear()
        except curses.error:
            pass


def run_tui(backend):
    """Run the default six-page UI and always finish transactions before cleanup."""
    model, result = SixPageModel(backend), 0
    try:
        locale.setlocale(locale.LC_ALL, '')
        def screen_main(screen):
            try:
                curses.curs_set(0)
            except curses.error:
                pass
            screen.keypad(True)
            screen.timeout(100)
            if hasattr(curses, 'set_escdelay'):
                curses.set_escdelay(30)
            signature, theme = None, None
            model.request_refresh(force=True)
            while model.running:
                model.drain()
                if not model.running:
                    break
                settings = model.data.get('settings') or {}
                current = tuple(settings.get(k) for k in ('theme', 'color_mode', 'accent'))
                if current != signature:
                    theme, signature = init_theme(settings), current
                if model.editor_request and not model.busy and not model.exit_requested:
                    _run_editor(screen, model)
                draw(screen, model, theme)
                try:
                    key = screen.get_wch()
                except curses.error:
                    key = -1
                model.handle_key(key)
                if not model.dialog and not model.editor_request and not model.exit_requested:
                    model.request_refresh(force=model._refresh_needed)
        curses.wrapper(screen_main)
    except (KeyboardInterrupt, EOFError):
        result = 130
    except Exception:
        result = 1
    finally:
        try:
            if not model.close():
                result = 1
        except Exception:
            result = 1
    return result
