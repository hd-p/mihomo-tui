"""Beginner-first terminal interactions over the existing transactional backend.

The visible page order follows Stitch; backend page indexes remain stable.
All operations use SixPageModel's single I/O worker and safe exit lifecycle.
"""
import curses
import json
import locale
import time

from mihomo_six_page import (SixPageModel, SETTING_ROWS, ENUMS, label,
                             _run_editor, _safe_error, _VISUALS, cell_width, fit_cells)

VERSION = '1.2.0'
NAV_ORDER = (0, 1, 2, 3, 5, 4)
PAGE_NAMES = (('首页', 'Home'), ('节点选择', 'Nodes'), ('订阅管理', 'Subscriptions'),
              ('流量查看', 'Traffic'), ('设置', 'Settings'), ('日志', 'Logs'))
BASIC_SETTINGS = (
    ('theme', '主题', 'Theme'), ('language', '语言', 'Language'),
    ('mixed_port', '入站端口', 'Proxy listening port'),
    ('test_timeout_ms', '延时测试超时时间', 'Test timeout (ms)'),
    ('stats_sample_seconds', '采样间隔', 'Sample interval (s)'),
    ('stats_minute_days', '保留期限', 'Detailed history (days)'),
    ('stats_timezone', '统计时区', 'Statistics timezone'),
)


class BeginnerModel(SixPageModel):
    def __init__(self, backend, clock=time.monotonic):
        super().__init__(backend, clock)
        self.cursors[0] = 3
        self.tool_cursor = 0
        self.advanced = False
        self.log_new = 0
        self._paused_logs = None
        self._latest_logs = []
        self._seen_logs = set()
        self.restore_options = {}
        self._queued_action = None
        self.needs_repaint = True

    def page_label(self):
        return self.tr(*PAGE_NAMES[self.page])

    def setting_rows(self):
        basic = list(BASIC_SETTINGS)
        if self.advanced:
            keys = {row[0] for row in basic} | {'backup', 'restore', 'clear'}
            basic += [row for row in SETTING_ROWS if row[0] not in keys]
        return basic

    def mode_label(self):
        return {'rule': self.tr('规则', 'Rule'), 'global': self.tr('全局', 'Global'),
                'direct': self.tr('直连', 'Direct')}.get(self.data.get('mode'), self.tr('未知', 'Unknown'))

    def dashboard_rows(self):
        return [
            {'name': self.tr('代理总开关', 'Core switch'), 'action': 'core.toggle',
             'value': self.tr('运行中', 'Running') if self.data.get('core', {}).get('active') is True else
                      self.tr('已停止', 'Stopped') if self.data.get('core', {}).get('active') is False else self.tr('读取中', 'Loading')},
            {'name': self.tr('系统代理', 'System proxy'), 'action': 'proxy.toggle',
             'value': self.enabled(self.data.get('system_proxy'))},
            {'name': self.tr('虚拟网卡 TUN', 'Virtual interface TUN'), 'action': 'tun.toggle',
             'value': self.enabled(self.data.get('tun'))},
            {'name': self.tr('规则模式 (Rule)', 'Rule mode'), 'action': 'mode.rule'},
            {'name': self.tr('全局模式 (Global)', 'Global mode'), 'action': 'mode.global'},
            {'name': self.tr('直连模式 (Direct)', 'Direct mode'), 'action': 'mode.direct'},
            {'name': self.tr('一键测速', 'Test nodes'), 'action': 'nodes.test_all'},
            {'name': self.tr('切换节点', 'Choose node'), 'action': 'node.open',
             'value': label(self.current_group().get('now') or self.data.get('selected') or self.tr('未选择', 'Not selected'))},
            {'name': self.tr('流量详情', 'View traffic details'), 'action': 'traffic.open'},
        ]

    def entries(self):
        return self.setting_rows() if self.page == 4 else super().entries()

    def toolbar(self):
        def item(id, zh, en, key):
            return {'id': id, 'name': self.tr(zh, en), 'key': key}
        pages = {
            0: [item('core.toggle', '停止代理' if self.data.get('core',{}).get('active') else '启动代理', 'Switch', 'Space'),
                item('nodes.test_all', '一键测速', 'Test nodes', 'T'),item('node.open', '切换节点', 'Choose node', '2'),
                item('home.more', '更多网络选项', 'More', 'M')],
            1: [item('nodes.test_all', '测试全部', 'Test all', 'T'), item('search', '搜索', 'Search', '/'),
                item('nodes.sort', '排序', 'Sort', 'S'), item('nodes.group', '策略组', 'Group', 'G'),
                item('nodes.more', '更多', 'More', 'M')],
            2: [item('profiles.add', '添加订阅', 'Add', 'A'), item('profiles.update_all', '更新全部', 'Update all', 'R'),
                item('profiles.update', '更新选中', 'Update selected', 'U'), item('profiles.more', '更多', 'More', 'M')],
            3: [item('traffic.period', '日/周/月', 'Range', 'P'), item('traffic.rank', '应用/域名/节点', 'Rank', 'V'),
                item('traffic.date', '日期', 'Date', 'D'), item('traffic.export', '导出', 'Export', 'E'),
                item('stats.clear', '清空历史', 'Clear', 'C')],
            5: [item('logs.level', '日志级别', 'Level', 'L'),
                item('logs.pause', '暂停跟随' if self.follow else '继续跟随', 'Pause' if self.follow else 'Follow', 'P'),
                item('search', '搜索', 'Search', '/'), item('logs.export', '导出日志', 'Export', 'E'),
                item('logs.more', '诊断工具', 'Diagnostics', 'M')],
            4: [item('backup.create', '备份', 'Backup', 'B'), item('backup.restore', '恢复', 'Restore', 'I'),
                item('stats.clear', '清空历史', 'Clear', 'C'), item('settings.reset', '恢复默认', 'Defaults', 'R'),
                item('settings.advanced', '收起高级' if self.advanced else '高级设置', 'Basic' if self.advanced else 'Advanced', 'M')],
        }
        return pages[self.page]

    def menu(self, title, items, index=0):
        self.dialog = {'kind': 'menu', 'title': title, 'items': items, 'index': index}

    def menu_item(self, zh, en, action, payload=None):
        return {'name': self.tr(zh, en), 'action': action, 'payload': dict(payload or {})}

    def navigate(self, page):
        self.page, self.focus, self.tool_cursor = page, 0, 0
        self._refresh_needed = True
        self.needs_repaint = True

    def start_action(self, action, payload=None):
        if self.busy == 'refresh' and not self.exit_requested:
            if self._queued_action is None:
                self._queued_action = (action, dict(payload or {}))
                self.set_message(self.tr('正在读取状态，随后执行所选操作…', 'Reading status; your action is next…'))
                return True
            self.set_message(self.tr('已有操作等待执行，请稍候。', 'An action is already waiting.'))
            return False
        started = super().start_action(action, payload)
        if started:
            self.set_message(self.tr('正在处理，请稍候…', 'Working, please wait…'))
        return started

    def drain(self):
        super().drain()
        if self._queued_action is not None and not self.busy:
            action, payload = self._queued_action
            self._queued_action = None
            if not self.exit_requested and self.running:
                self.start_action(action, payload)

    def request_exit(self):
        self._queued_action = None
        super().request_exit()

    @staticmethod
    def _log_key(row):
        return json.dumps(row, ensure_ascii=False, sort_keys=True, default=str)

    def pause_logs(self):
        self.follow = False
        self._paused_logs = list(self.data.get('diagnostics', {}).get('logs') or [])
        self._latest_logs = list(self._paused_logs)
        self._seen_logs = {self._log_key(row) for row in self._paused_logs}
        self.log_new = 0

    def resume_logs(self):
        self.follow = True
        if self._paused_logs is not None:
            self.data['diagnostics'] = {**self.data.get('diagnostics', {}), 'logs': self._latest_logs}
        self._paused_logs = None
        self.log_new = 0
        self.cursors[5] = max(0, len(self.diagnostic_rows()) - 1)
        self._refresh_needed = True

    def apply_snapshot(self, snapshot, page=None, context=None):
        snapshot = dict(snapshot)
        if self._paused_logs is not None:
            diagnostic = snapshot.get('diagnostics')
            if diagnostic is not None:
                if page is None or page == 5 and self.page == 5 and context == self.context():
                    self._latest_logs = list(diagnostic.get('logs') or [])
                    for row in self._latest_logs:
                        key = self._log_key(row)
                        if key not in self._seen_logs:
                            self.log_new += 1
                            self._seen_logs.add(key)
                # Bound memory independently of a long SSH session.
                if len(self._seen_logs) > 20000:
                    self._seen_logs = {self._log_key(row) for row in self._latest_logs}
                snapshot['diagnostics'] = {**diagnostic, 'logs': self._paused_logs}
        super().apply_snapshot(snapshot, page, context)

    def move(self, amount):
        if self.focus == 2:
            index = NAV_ORDER.index(self.page)
            self.navigate(NAV_ORDER[(index + amount) % 6])
            self.focus = 2
        elif self.focus == 1:
            self.tool_cursor = (self.tool_cursor + amount) % len(self.toolbar())
        else:
            if self.page == 5 and self.follow and self.diagnostic_view == 'logs':
                self.pause_logs()
            super().move(amount)

    def _activate(self):
        if self.focus == 2:
            self.focus = 0
        elif self.focus == 1:
            tool = self.toolbar()[self.tool_cursor % len(self.toolbar())]
            self.dispatch(tool['id'], tool.get('payload'))
        elif self.page == 0:
            row = self.focused()
            if row: self.dispatch(row['action'])
        else:
            super()._activate()

    def _input_key(self, key):
        if self.dialog['kind'] != 'menu':
            # Esc is a consistent close operation in any dialog.
            if key == 'q' and self.dialog['kind'] == 'preview':
                self.dialog = None
                return
            return super()._input_key(key)
        dialog = self.dialog
        if key == 'ESC':
            self.dialog = None
        elif key in {'UP', 'k', 'DOWN', 'j', 'HOME', 'END'}:
            length = len(dialog['items'])
            if length:
                dialog['index'] = (0 if key == 'HOME' else length-1 if key == 'END' else
                                   (dialog['index'] + (-1 if key in {'UP', 'k'} else 1)) % length)
        elif key == 'ENTER' and dialog['items']:
            item = dialog['items'][dialog['index']]
            self.dialog = None
            self.dispatch(item['action'], item.get('payload'))

    def submit_dialog(self):
        if self.dialog and self.dialog.get('action') == 'restore.path' and self.dialog['kind'] == 'form':
            path = self.dialog['values']['path'].strip()
            if not path:
                self.set_message(self.tr('请填写备份文件路径。', 'Enter a backup path.'), True)
                return
            self.restore_options = {'path': path, 'include_profiles': True,
                                    'include_settings': True, 'include_stats': False}
            self.restore_menu()
            return
        super().submit_dialog()

    def restore_menu(self, index=0):
        rows = []
        for key, zh, en in [('include_profiles', '订阅与配置', 'Profiles'),
                            ('include_settings', '界面与设置', 'Settings'),
                            ('include_stats', '流量历史', 'Traffic history')]:
            rows.append(self.menu_item(('[x] ' if self.restore_options.get(key) else '[ ] ') + zh,
                                       ('[x] ' if self.restore_options.get(key) else '[ ] ') + en,
                                       'restore.toggle', {'key': key}))
        rows.append(self.menu_item('开始恢复（下一步确认）', 'Restore (confirm next)', 'restore.confirm'))
        self.menu(self.tr('选择要恢复的内容', 'Choose restore contents'), rows, index)

    def edit_setting(self, key):
        cfg = self.data.get('settings') or {}
        if key == 'mixed_port':
            self.form(self.tr('代理接入端口 · 请先关闭系统代理和 TUN', 'Proxy port · disable proxy and TUN first'),
                      'settings.port', [self.field('port', '端口（1–65535）', 'Port (1–65535)', cfg.get('mixed_port') or '', 'int', True)])
        elif key in {'theme', 'language'}:
            names = {'theme': [('dark', '深色', 'Dark'), ('light', '浅色', 'Light'), ('auto', '跟随终端', 'Terminal')],
                     'language': [('zh', '中文', 'Chinese'), ('en', 'English', 'English')]}
            self.menu(self.tr('选择设置', 'Choose setting'), [self.menu_item(zh, en, 'settings.set', {'key': key, 'value': value})
                                                           for value, zh, en in names[key]])
        elif key in {'stats_sample_seconds', 'stats_minute_days', 'stats_daily_days', 'test_timeout_ms'}:
            choices = {'stats_sample_seconds': (5, 10, 30), 'stats_minute_days': (30, 90, 365),
                       'stats_daily_days': (90, 365, 3650), 'test_timeout_ms': (3000, 5000, 10000)}[key]
            title = next((self.tr(row[1], row[2]) for row in self.setting_rows() if row[0] == key), key)
            self.menu(title, [self.menu_item(str(value), str(value), 'settings.set', {'key': key, 'value': value})
                              for value in choices] + [self.menu_item('自定义…', 'Custom…', 'settings.custom', {'key': key})])
        elif key in {'backup', 'restore', 'clear'}:
            self.dispatch({'backup': 'backup.create', 'restore': 'backup.restore', 'clear': 'stats.clear'}[key])
        else:
            super().edit_setting(key)

    def dispatch(self, action, payload=None):
        p = dict(payload or {})
        if action == 'core.toggle':
            if self.data.get('core', {}).get('active'):
                self.confirm(self.tr('停止代理核心？将先恢复已接管的系统代理与 TUN。',
                                     'Stop core? Managed proxy and TUN will be restored first.'), 'core.stop')
            else:
                self.start_action('core.start')
        elif action == 'core.restart':
            self.confirm(self.tr('重启核心？连接会短暂中断。', 'Restart core? Connections will pause briefly.'), action)
        elif action == 'mode.menu':
            self.menu(self.tr('选择网络模式', 'Choose routing mode'), [
                self.menu_item('规则（推荐） · 按配置规则处理', 'Rule · follow configured rules', 'mode.set', {'mode': 'rule'}),
                self.menu_item('全局 · 所有请求使用全局策略组', 'Global · use GLOBAL group', 'mode.set', {'mode': 'global'}),
                self.menu_item('直连 · 请求不经过代理节点', 'Direct · bypass proxy nodes', 'mode.set', {'mode': 'direct'})])
        elif action in {'mode.rule','mode.global','mode.direct'}:
            self.start_action('mode.set', {'mode':action.split('.')[1]})
        elif action == 'tun.toggle':
            if not self.data.get('tun', {}).get('enabled'):
                self.confirm(self.tr('开启虚拟网卡？将接管系统流量，需在倒计时内确认，超时自动恢复。',
                                     'Enable TUN? Confirm before the countdown ends; timeout restores networking.'),
                             'tun.set', {'enabled': True})
            else:
                self.start_action('tun.set', {'enabled': False})
        elif action in {'proxy.toggle', 'lan.toggle'}:
            self.toggle(action.split('.')[0])
        elif action.endswith('.open'):
            self.navigate({'node.open': 1, 'traffic.open': 3, 'logs.open': 5}[action])
        elif action == 'node.current_test':
            group = self.current_group()
            name = group.get('now') or self.data.get('selected')
            if name:
                self.start_action('node.test', {'name': name, 'group': group.get('name', ''), 'scope': 'current'})
            else:
                self.set_message(self.tr('请先选择一个节点。', 'Choose a node first.'), True)
        elif action == 'home.more':
            self.menu(self.tr('更多操作', 'More actions'), [
                self.menu_item('局域网代理开关', 'LAN proxy switch', 'lan.toggle'),
                self.menu_item('重启核心', 'Restart core', 'core.restart'),
                self.menu_item('检测网络出口', 'Detect public exit', 'exit.detect'),
                self.menu_item('查看日志与问题', 'View logs and issues', 'logs.open')])
        elif action == 'search':
            self._search()
        elif action in {'nodes.test_all', 'nodes.test_group'}:
            self.start_action('nodes.test', {'group': self.current_group().get('name', ''),
                                            'scope': 'all' if action.endswith('_all') else 'group'})
        elif action == 'nodes.test_focused':
            node = self.focused_node()
            if node:
                self.start_action('node.test', {'name': node['name'], 'group': self.current_group().get('name', ''), 'scope': 'current'})
        elif action == 'nodes.sort':
            self.menu(self.tr('节点排序', 'Sort nodes'), [self.menu_item(zh, en, 'nodes.sort_set', {'sort': value})
                for value, zh, en in [('subscription', '订阅顺序', 'Subscription order'), ('delay', '延迟从低到高', 'Latency'), ('name', '名称', 'Name')]])
        elif action == 'nodes.sort_set':
            node = self.focused_node()
            self.sort = p['sort']
            self.cursors[1] = next((i for i, row in enumerate(self.nodes()) if node and row['name'] == node['name']), 0)
        elif action == 'nodes.group':
            self.menu(self.tr('选择策略组', 'Choose group'), [self.menu_item(label(g['name']), label(g['name']), 'nodes.group_set', {'group': g['name']})
                                                          for g in self.data.get('groups', [])])
        elif action == 'nodes.group_set':
            self.group = p['group']
            self.cursors[1], self.offsets[1], self._refresh_needed = 0, 0, True
        elif action == 'nodes.more':
            self.menu(self.tr('节点操作', 'Node actions'), [self.menu_item('测试选中节点', 'Test selected', 'nodes.test_focused'),
                self.menu_item('测试本策略组', 'Test this group', 'nodes.test_group'), self.menu_item('节点详情', 'Node details', 'nodes.details')])
        elif action == 'nodes.details':
            self.preview(self.tr('节点详情', 'Node details'), self.focused_node() or {})
        elif action in {'profiles.add', 'profiles.import', 'profiles.update', 'profiles.update_all', 'profiles.delete',
                        'profiles.rename', 'profiles.metadata', 'profiles.details', 'profiles.edit', 'profiles.export'}:
            self.profile_command({'profiles.add': 'n', 'profiles.import': 'i', 'profiles.update': 'u', 'profiles.update_all': 'U',
                                  'profiles.delete': 'd', 'profiles.rename': 'N', 'profiles.metadata': 'm', 'profiles.details': 'v',
                                  'profiles.edit': 'e', 'profiles.export': 'E'}[action])
        elif action == 'profiles.more':
            self.menu(self.tr('订阅操作', 'Subscription actions'), [self.menu_item(zh, en, id) for id, zh, en in [
                ('profiles.import', '导入本地配置', 'Import file'), ('profiles.rename', '重命名', 'Rename'),
                ('profiles.metadata', '修改链接与更新间隔', 'Link and update interval'), ('profiles.details', '查看配置摘要', 'Summary'),
                ('profiles.edit', '编辑配置', 'Edit'), ('profiles.export', '导出配置', 'Export'), ('profiles.delete', '删除订阅', 'Delete')]])
        elif action == 'traffic.period':
            self.menu(self.tr('统计范围', 'Statistics range'), [self.menu_item(zh, en, 'traffic.period_set', {'period': value})
                                                              for value, zh, en in [('day', '日', 'Day'), ('week', '周', 'Week'), ('month', '月', 'Month')]])
        elif action == 'traffic.period_set':
            self.period, self._refresh_needed = p['period'], True
            self.cursors[3], self.offsets[3] = 0, 0
        elif action == 'traffic.rank':
            self.menu(self.tr('流量排行', 'Traffic rankings'), [self.menu_item(zh, en, 'traffic.rank_set', {'rank': value})
                                                             for value, zh, en in [('app', '应用', 'Applications'), ('domain', '域名', 'Domains'), ('node', '节点', 'Nodes')]])
        elif action == 'traffic.rank_set':
            self.rank, self._refresh_needed = p['rank'], True
            self.cursors[3], self.offsets[3] = 0, 0
        elif action == 'traffic.date':
            self.form(self.tr('选择统计日期', 'Statistics date'), 'context.date',
                      [self.field('date', 'YYYY-MM-DD（留空为今天）', 'YYYY-MM-DD (blank = today)', self.date)])
        elif action == 'traffic.export':
            self.form(self.tr('导出流量 CSV', 'Export traffic CSV'), 'stats.export',
                      [self.field('path', '保存路径（留空自动）', 'Output path (blank = automatic)')],
                      {'period': self.period, 'date': self.date or None, 'rank': self.rank})
        elif action == 'stats.clear':
            self.confirm(self.tr('清空全部流量历史？此操作无法撤销。', 'Clear all traffic history? This cannot be undone.'), action)
        elif action == 'logs.pause':
            self.pause_logs() if self.follow else self.resume_logs()
        elif action == 'logs.level':
            self.menu(self.tr('日志级别', 'Log level'), [self.menu_item(zh, en, 'logs.level_set', {'level': value})
                for value, zh, en in [('all', '全部', 'All'), ('error', '错误', 'Errors'), ('warning', '警告', 'Warnings'), ('info', '信息', 'Info'), ('debug', '调试', 'Debug')]])
        elif action == 'logs.level_set':
            self.log_level, self._refresh_needed = p['level'], True
            self.cursors[5], self.offsets[5] = 0, 0
        elif action in {'logs.export', 'diagnostic.export'}:
            self.form(self.tr('导出脱敏日志' if action == 'logs.export' else '导出脱敏诊断包', 'Export redacted logs' if action == 'logs.export' else 'Export redacted diagnostics'),
                      'diagnostic.export', [self.field('path', '保存路径（留空自动）', 'Output path (blank = automatic)')],
                      {'kind': 'logs' if action == 'logs.export' else 'bundle', 'log_level': self.log_level, 'log_search': self.searches[5]})
        elif action == 'logs.more':
            self.menu(self.tr('诊断工具', 'Diagnostic tools'), [self.menu_item(zh, en, 'logs.view', {'view': value})
                for value, zh, en in [('logs', '返回日志', 'Logs'), ('status', '状态详情', 'Status'), ('resources', '资源更新', 'Resources'), ('about', '版本与关于', 'About')]] +
                [self.menu_item('导出诊断包', 'Export bundle', 'diagnostic.export')])
        elif action == 'logs.view':
            self.diagnostic_view, self._refresh_needed = p['view'], True
            self.cursors[5], self.offsets[5] = 0, 0
        elif action == 'backup.create':
            self.menu(self.tr('选择备份内容 · 保存到本机私有目录', 'Backup contents · saved privately'), [
                self.menu_item('订阅、配置与设置', 'Profiles, config and settings', 'backup.create_now', {'include_stats': False}),
                self.menu_item('同时包含流量历史', 'Include traffic history', 'backup.create_now', {'include_stats': True})])
        elif action == 'backup.create_now':
            self.start_action('backup.create', p)
        elif action == 'backup.restore':
            self.form(self.tr('恢复备份', 'Restore backup'), 'restore.path',
                      [self.field('path', '本机备份文件路径', 'Local backup path', required=True)])
        elif action == 'restore.toggle':
            key = p['key']
            self.restore_options[key] = not self.restore_options.get(key)
            self.restore_menu(['include_profiles', 'include_settings', 'include_stats'].index(key))
        elif action == 'restore.confirm':
            if not any(self.restore_options.get(key) for key in ('include_profiles', 'include_settings', 'include_stats')):
                self.restore_menu()
                self.set_message(self.tr('请至少选择一项内容。', 'Select at least one item.'), True)
            else:
                self.confirm(self.tr('校验备份并覆盖选中的内容？', 'Validate backup and replace selected contents?'), 'backup.restore', self.restore_options)
        elif action == 'settings.reset':
            self.confirm(self.tr('恢复界面、测速、统计与开机启动的默认设置？订阅和历史保留。',
                                 'Reset basic settings? Profiles and history remain.'), action)
        elif action == 'settings.advanced':
            self.advanced = not self.advanced
            self.cursors[4] = min(self.cursors[4], len(self.entries()) - 1) if self.page == 4 else self.cursors[4]
        elif action == 'settings.custom':
            super().edit_setting(p['key'])
        else:
            self.start_action(action, p)

    def help_lines(self):
        return [self.tr('先看顶部状态，再用 Tab 选操作按钮，Enter 执行。', 'Read status, Tab to an action, then Enter.'),
                self.tr('1–6 切页；↑↓ 选择内容；Tab 切换内容/操作/导航；Esc 返回。', '1–6 pages; arrows select; Tab changes region; Esc back.'),
                self.tr('蓝色是当前焦点，绿色「使用中」是实际启用的节点或订阅。', 'Blue marks focus; green In use marks the active node/profile.'),
                self.tr('规则按配置处理；全局使用全局策略组；直连不经过代理节点。', 'Rule follows config; Global uses GLOBAL; Direct bypasses nodes.'),
                self.tr('系统代理仅支持 GNOME 桌面应用；TUN 接管系统流量，开启后需倒计时确认。', 'System proxy supports GNOME apps; TUN captures system traffic and requires confirmation.'),
                self.tr('延迟仅表示测试地址响应时间，不代表带宽或网站解锁能力。', 'Latency measures the test endpoint, not bandwidth or site availability.'),
                self.tr('q 退出界面，核心继续运行；正在执行的变更会先安全结束。', 'q closes the UI and keeps core running; pending changes finish safely.'),
                self.tr('输入框可直接粘贴；Tab 换字段；Ctrl+U 清空；Enter 保存；Esc 取消。', 'Paste in inputs; Tab next field; Ctrl+U clear; Enter save; Esc cancel.')]

    def footer(self):
        return self.tr('↑↓ 选择  Tab 切区  Enter 执行  1–6 切页  Esc 返回  ? 帮助  q 退出',
                       'Arrows select  Tab region  Enter act  1–6 pages  Esc back  ? help  q quit')

    def handle_key(self, key):
        if key == -1 or key is None: return
        codes = {curses.KEY_UP: 'UP', curses.KEY_DOWN: 'DOWN', curses.KEY_LEFT: 'LEFT', curses.KEY_RIGHT: 'RIGHT',
                 curses.KEY_NPAGE: 'PGDN', curses.KEY_PPAGE: 'PGUP', curses.KEY_HOME: 'HOME', curses.KEY_END: 'END',
                 curses.KEY_BTAB: 'BTAB', curses.KEY_BACKSPACE: 'BACKSPACE', curses.KEY_DC: 'DELETE', curses.KEY_ENTER: 'ENTER',
                 curses.KEY_RESIZE: 'RESIZE', curses.KEY_F5: 'REFRESH'}
        if isinstance(key, int): key = codes.get(key, chr(key) if 0 <= key <= 255 else '')
        key = {'\n': 'ENTER', '\r': 'ENTER', '\x1b': 'ESC', '\t': 'TAB', '\x7f': 'BACKSPACE', '\b': 'BACKSPACE',
               '\x15': 'CLEAR', '\x03': 'INTERRUPT'}.get(key, key)
        if key == 'RESIZE':
            self.needs_repaint = True
            return
        if key == 'INTERRUPT':
            self.request_exit(); return
        if self.pending:
            if key == 'q': self.request_exit()
            elif key in {'ENTER', 'ESC'}:
                self.start_action('tun.confirm' if key == 'ENTER' else 'tun.rollback')
            return
        if self.dialog:
            self._input_key(key); return
        if key == 'q': self.request_exit()
        elif key in '123456' and len(key) == 1:
            self.navigate(NAV_ORDER[int(key)-1])
        elif key in {'TAB', 'BTAB'}:
            self.focus = (self.focus + (-1 if key == 'BTAB' else 1)) % 3
        elif key in {'UP', 'k', 'DOWN', 'j', 'PGUP', 'PGDN'}:
            self.move((-1 if key in {'UP', 'k', 'PGUP'} else 1) * (8 if key in {'PGUP', 'PGDN'} else 1))
        elif key in {'LEFT', 'RIGHT'}:
            if self.focus in {1, 2}: self.move(-1 if key == 'LEFT' else 1)
            elif self.page == 1: self.cycle_group(-1 if key == 'LEFT' else 1)
        elif key in {'HOME', 'END'}:
            if self.focus == 0:
                if self.page == 5 and self.diagnostic_view == 'logs':
                    self.pause_logs() if key == 'HOME' else self.resume_logs()
                self.cursors[self.page] = 0 if key == 'HOME' else max(0, len(self.entries())-1)
        elif key == 'ENTER': self._activate()
        elif key == '?': self.help()
        elif key == 'REFRESH': self.request_refresh(force=True)
        elif key == 'ESC':
            if self.busy in {'node.test', 'nodes.test'} and self.cancel_event:
                self.cancel_event.set(); self.set_message(self.tr('正在结束测试…', 'Finishing tests…'))
            elif self.searches[self.page]:
                self.searches[self.page], self._refresh_needed = '', True
            elif self.focus: self.focus = 0
            elif self.page != 0: self.navigate(0)
        elif key == '/' and self.page in {1, 2, 3, 5}: self.dispatch('search')
        elif self.page == 0 and key == ' ': self.dispatch('core.toggle')
        elif self.page == 1 and key == 't': self.dispatch('nodes.test_focused')
        elif self.page == 2 and key.lower() == 'd': self.dispatch('profiles.delete')
        elif self.page == 3 and key in {'[', ']'}: super().handle_key(key)
        else:
            for tool in self.toolbar():
                if tool['key'].lower() == key.lower():
                    self.dispatch(tool['id']); return
            if key == 'r' and self.page in {0, 1, 5}: self.request_refresh(force=True)


def run_tui(backend):
    from mihomo_beginner_view import draw, init_theme
    from mihomo_terminal import TerminalScreen
    model, result = BeginnerModel(backend), 0
    try:
        locale.setlocale(locale.LC_ALL, '')
        def screen_main(native):
            try: curses.curs_set(0)
            except curses.error: pass
            native.keypad(True); native.timeout(100)
            screen = TerminalScreen(native)
            if hasattr(curses, 'set_escdelay'): curses.set_escdelay(30)
            signature, theme = None, None
            model.request_refresh(force=True)
            while model.running:
                model.drain()
                if not model.running: break
                cfg = model.data.get('settings') or {}
                current = tuple(cfg.get(k) for k in ('theme', 'color_mode'))
                if current != signature:
                    theme, signature = init_theme(cfg), current
                    screen.invalidate()
                if model.needs_repaint:
                    screen.invalidate()
                    model.needs_repaint = False
                if model.editor_request and not model.busy and not model.exit_requested:
                    _run_editor(native, model)
                    screen.invalidate()
                draw(screen, model, theme)
                try: key = screen.get_wch()
                except curses.error: key = -1
                model.handle_key(key)
                if not model.dialog and not model.editor_request and not model.exit_requested:
                    model.request_refresh(force=model._refresh_needed)
        curses.wrapper(screen_main)
    except (KeyboardInterrupt, EOFError): result = 130
    except Exception as exc:
        result = 1
        print(_safe_error(exc))
    finally:
        try:
            if not model.close(): result = 1
        except Exception: result = 1
    return result
