"""Validated local settings; authentication is available only by explicit request."""

from contextlib import contextmanager
from datetime import datetime
import json
import math
import os
from pathlib import Path
import re
import urllib.parse
from zoneinfo import ZoneInfo, ZoneInfoNotFoundError

from mihomo_common import SafeError, atomic_write, ensure_private_dir, file_lock, secure_read


STATE_DIR = Path('/var/lib/mihomo-tui')
MAX_SETTINGS = 128 * 1024
ENUMS = {
    'language': {'zh', 'en'}, 'theme': {'auto', 'dark', 'light'},
    'color_mode': {'auto', '256', '8', 'none'}, 'glyph_mode': {'unicode', 'ascii'},
}
BOOL_KEYS = {'log_follow', 'show_trend', 'core_autostart'}
INTEGER_BOUNDS = {
    'test_timeout_ms': (100, 60000), 'test_concurrency': (1, 32),
    'auto_update_seconds': (0, 2592000), 'retry_seconds': (10, 86400),
    'stats_minute_days': (1, 3650), 'stats_daily_days': (1, 36500),
}
NUMBER_BOUNDS = {'refresh_seconds': (0.2, 60), 'stats_sample_seconds': (0.5, 60)}
# Reset the beginner preferences without replacing controller credentials,
# subscription policy, advanced testing options or any Mihomo configuration.
BASIC_KEYS = ('language', 'theme', 'color_mode', 'glyph_mode', 'accent',
              'refresh_seconds', 'log_follow', 'show_trend', 'test_timeout_ms',
              'core_autostart', 'stats_sample_seconds', 'stats_minute_days',
              'stats_daily_days', 'stats_timezone')


def machine_timezone():
    candidates = [os.environ.get('TZ', '').lstrip(':')]
    try:
        resolved = str(Path('/etc/localtime').resolve())
        if '/zoneinfo/' in resolved:
            candidates.append(resolved.split('/zoneinfo/', 1)[1])
    except OSError:
        pass
    try:
        candidates.append(Path('/etc/timezone').read_text().strip())
    except OSError:
        pass
    candidates.append(getattr(datetime.now().astimezone().tzinfo, 'key', ''))
    for candidate in candidates:
        if not candidate:
            continue
        try:
            ZoneInfo(candidate)
            return candidate
        except (ValueError, ZoneInfoNotFoundError):
            pass
    return 'local'


class SettingsStore:
    def __init__(self, root=STATE_DIR, expected_uid=None):
        self.root = Path(root)
        self.expected_uid = os.geteuid() if expected_uid is None else expected_uid
        self.path = self.root / 'settings.json'
        self.lock_path = self.root / 'settings.lock'

    @staticmethod
    def defaults():
        return {
            'language': 'zh', 'theme': 'dark', 'color_mode': 'auto',
            'glyph_mode': 'unicode', 'accent': '#ff504e', 'refresh_seconds': 1,
            'test_url': 'https://www.gstatic.com/generate_204', 'test_timeout_ms': 5000,
            'test_concurrency': 4, 'auto_update_seconds': 0, 'retry_seconds': 300,
            'stats_sample_seconds': 1, 'stats_minute_days': 90, 'stats_daily_days': 365,
            'stats_timezone': machine_timezone(), 'log_follow': True, 'show_trend': True,
            'core_autostart': True, 'control_url': 'http://127.0.0.1:9090', 'control_token': '',
        }

    def _ensure(self):
        try:
            ensure_private_dir(self.root, self.expected_uid)
        except OSError:
            raise SafeError('无法建立私有设置目录。') from None

    @contextmanager
    def _lock(self):
        self._ensure()
        try:
            with file_lock(self.lock_path, expected_uid=self.expected_uid):
                yield
        except OSError:
            raise SafeError('无法取得设置操作锁。') from None

    @classmethod
    def validate(cls, key, value):
        if key not in cls.defaults():
            raise SafeError('设置项不存在。')
        if key in ENUMS:
            if not isinstance(value, str) or value not in ENUMS[key]:
                raise SafeError('设置选项无效。')
        elif key in BOOL_KEYS:
            if not isinstance(value, bool):
                raise SafeError('设置值必须为开启或关闭。')
        elif key in INTEGER_BOUNDS:
            low, high = INTEGER_BOUNDS[key]
            if isinstance(value, bool) or not isinstance(value, int) or not low <= value <= high:
                raise SafeError('设置数值超出允许范围。')
            if key == 'auto_update_seconds' and 0 < value < 60:
                raise SafeError('自动更新间隔应为关闭或至少 60 秒。')
        elif key in NUMBER_BOUNDS:
            low, high = NUMBER_BOUNDS[key]
            if (isinstance(value, bool) or not isinstance(value, (int, float))
                    or not math.isfinite(value) or not low <= value <= high):
                raise SafeError('设置间隔超出允许范围。')
        elif key == 'accent':
            if not isinstance(value, str) or not re.fullmatch(r'#[0-9a-fA-F]{6}', value):
                raise SafeError('强调色必须使用六位十六进制颜色。')
            value = value.lower()
        elif key in {'test_url', 'control_url'}:
            if (not isinstance(value, str) or len(value) > 8192
                    or any(ord(c) <= 32 or ord(c) == 127 for c in value)):
                raise SafeError('地址必须是有效的单行 HTTP 或 HTTPS 地址。')
            try:
                parsed = urllib.parse.urlsplit(value)
                if (parsed.scheme not in {'http', 'https'} or not parsed.hostname
                        or parsed.username is not None or parsed.password is not None or parsed.fragment):
                    raise ValueError
                parsed.port
                if key == 'control_url' and (parsed.query or parsed.path not in {'', '/'}):
                    raise ValueError
            except (ValueError, TypeError):
                raise SafeError('地址格式无效，不接受文件或用户名密码地址。') from None
            if key == 'control_url':
                value = value.rstrip('/')
        elif key == 'control_token':
            if (not isinstance(value, str) or len(value) > 4096
                    or any(ord(c) <= 32 or ord(c) > 126 for c in value)):
                raise SafeError('认证密钥格式无效。')
        elif key == 'stats_timezone':
            if not isinstance(value, str) or len(value) > 128:
                raise SafeError('统计时区无效。')
            if value != 'local':
                try:
                    ZoneInfo(value)
                except (ValueError, ZoneInfoNotFoundError):
                    raise SafeError('统计时区无效。') from None
        return value

    @classmethod
    def validate_document(cls, document):
        if not isinstance(document, dict):
            raise SafeError('设置文件格式无效。')
        result = cls.defaults()
        for key, value in document.items():
            result[key] = cls.validate(key, value)
        return result

    @staticmethod
    def public(document):
        result = dict(document)
        result['control_token'] = '***' if result.get('control_token') else ''
        return result

    def load(self, include_secrets=False):
        self._ensure()
        try:
            self.path.lstat()
        except FileNotFoundError:
            result = self.defaults()
        except OSError:
            raise SafeError('无法读取设置文件状态。') from None
        else:
            try:
                data = secure_read(self.path, max_bytes=MAX_SETTINGS,
                                   expected_uid=self.expected_uid, private=True)
                result = self.validate_document(json.loads(data))
            except SafeError:
                raise
            except (ValueError, UnicodeError, RecursionError):
                raise SafeError('设置文件格式无效，原文件保持不变。') from None
        return result if include_secrets else self.public(result)

    def set(self, key, value):
        return self.set_many({key: value})

    def set_many(self, changes):
        """Validate all values before one atomic update under the settings lock."""
        if not isinstance(changes, dict):
            raise SafeError('设置文件格式无效。')
        normalized = {key: self.validate(key, value) for key, value in changes.items()}
        with self._lock():
            result = self.load(include_secrets=True)
            result.update(normalized)
            try:
                atomic_write(self.path, json.dumps(result, ensure_ascii=False, indent=2) + '\n',
                             mode=0o600, uid=self.expected_uid)
            except OSError:
                raise SafeError('保存设置失败，之前的设置保持不变。') from None
        return self.public(result)
