"""Private configuration archives and recoverable, locked Mihomo transactions.

Raw subscriptions never appear in a public result.  Only a node-only subscription
receives fallback groups/rules; complete configurations retain their own policy.
"""

import base64
import copy
from datetime import datetime, timezone
from functools import wraps
import hashlib
import io
import json
import os
from pathlib import Path, PurePosixPath
import pwd
import re
import sqlite3
import stat
import subprocess
import tarfile
import tempfile
import time
import urllib.parse
import urllib.request
import uuid
import yaml

from mihomo_common import (SafeError, atomic_write, ensure_private_dir, file_lock,
                           redact, sanitize, secure_read, desktop_user, subscription_path)
from mihomo_settings import SettingsStore


STATE_DIR = Path('/var/lib/mihomo-tui')
CONFIG_FILE = Path('/etc/mihomo/config.yaml')
CORE_STATE_DIR = Path('/var/lib/mihomo')
CORE = '/usr/local/bin/mihomo'
LOCK_FILE = Path('/run/lock/mihomo-apply-subscription.lock')
SUBSCRIPTION_FILE = subscription_path()
PROVIDER_FILE = CORE_STATE_DIR / 'providers/subscription.yaml'
TUN_STATE_DIR = Path('/var/lib/mihomo-menu/tun')
MAX_CONFIG = 10 * 1024 * 1024
MAX_BACKUP = 128 * 1024 * 1024
MAX_PROFILES = 64
MAX_INDEX = 2 * 1024 * 1024
PROFILE_ID = re.compile(r'^[0-9a-f]{32}$')
STATS_FILES = {'traffic.sqlite3', 'stats.sqlite3'}
MANAGED_KEYS = ('external-controller', 'secret', 'mixed-port', 'port', 'socks-port',
                'redir-port', 'tproxy-port', 'allow-lan', 'bind-address', 'tun')
RUNTIME_KEYS = ('mode', 'allow-lan', 'bind-address', 'mixed-port', 'port', 'socks-port',
                'redir-port', 'tproxy-port', 'ipv6', 'log-level')


def _now():
    return datetime.now(timezone.utc).isoformat(timespec='seconds')


def _json(document):
    return (json.dumps(document, ensure_ascii=False, indent=2, allow_nan=False) + '\n').encode()


def _public_text(value):
    return re.sub(r'https?://[^\s]+', '[链接已隐藏]', redact(value), flags=re.I)[:160]


def safe_operation(message):
    def decorate(method):
        @wraps(method)
        def call(*args, **kwargs):
            try:
                return method(*args, **kwargs)
            except SafeError:
                raise
            except Exception:
                raise SafeError(message) from None
        return call
    return decorate


def validate_url(value):
    if (not isinstance(value, str) or not value or len(value.encode('utf-8')) > 16384
            or any(ord(c) <= 32 or ord(c) == 127 for c in value)):
        raise SafeError('订阅链接必须是有效的单行 HTTPS 地址。')
    try:
        parsed = urllib.parse.urlsplit(value)
        if parsed.scheme.lower() in {'clash', 'clashmeta', 'flclash'}:
            if parsed.netloc != 'install-config' or parsed.path not in {'', '/'}:
                raise ValueError
            entries = urllib.parse.parse_qs(parsed.query, strict_parsing=True)
            if len(entries.get('url', [])) != 1:
                raise ValueError
            return validate_url(entries['url'][0])
        if (parsed.scheme.lower() != 'https' or not parsed.hostname
                or parsed.username is not None or parsed.password is not None or parsed.fragment):
            raise ValueError
        parsed.port
    except (ValueError, TypeError):
        raise SafeError('订阅链接格式无效，仅支持无用户名密码的 HTTPS 地址。') from None
    return value


class _HttpsRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, request, response, code, message, headers, new_url):
        validate_url(new_url)
        return super().redirect_request(request, response, code, message, headers, new_url)


def _subscription_info(values):
    if not isinstance(values, dict):
        return None
    result = {}
    for key in ('upload', 'download', 'total', 'expire'):
        value = values.get(key)
        if isinstance(value, int) and not isinstance(value, bool) and 0 <= value <= 2**63 - 1:
            result[key] = value
    if not result:
        return None
    if 'upload' in result and 'download' in result:
        result['used'] = result['upload'] + result['download']
        if result.get('total', 0) > 0:
            result['remaining'] = max(0, result['total'] - result['used'])
    if result.get('expire', 0) > 0:
        try:
            result['expires_at'] = datetime.fromtimestamp(result['expire'], timezone.utc).isoformat()
        except (OverflowError, OSError, ValueError):
            pass
    return result


def _parse_userinfo(header):
    if not isinstance(header, str) or len(header) > 16384:
        return None
    values = {}
    for item in header.split(';'):
        match = re.fullmatch(r'\s*(upload|download|total|expire)\s*=\s*([0-9]{1,19})\s*', item, flags=re.I)
        if match:
            values[match.group(1).lower()] = int(match.group(2))
    return _subscription_info(values)


class DownloadedSubscription(bytes):
    def __new__(cls, content, subscription_info=None):
        instance = super().__new__(cls, content)
        instance.subscription_info = _subscription_info(subscription_info)
        return instance


def download_subscription(url):
    url = validate_url(url)
    opener = urllib.request.build_opener(urllib.request.ProxyHandler({}), _HttpsRedirect())
    request = urllib.request.Request(url, headers={'User-Agent': 'mihomo'})
    deadline = time.monotonic() + 30
    try:
        with opener.open(request, timeout=15) as response:
            validate_url(response.geturl())
            info = _parse_userinfo(response.headers.get('subscription-userinfo'))
            advertised = response.headers.get('Content-Length')
            if advertised and int(advertised) > MAX_CONFIG:
                raise SafeError('订阅超过 10 MiB 大小限制。')
            chunks, count = [], 0
            while True:
                if time.monotonic() > deadline:
                    raise SafeError('订阅下载超时，原配置保持不变。')
                chunk = response.read(min(65536, MAX_CONFIG + 1 - count))
                if not chunk:
                    break
                count += len(chunk)
                if count > MAX_CONFIG:
                    raise SafeError('订阅超过 10 MiB 大小限制。')
                chunks.append(chunk)
        content = b''.join(chunks)
    except SafeError:
        raise
    except Exception:
        raise SafeError('订阅下载失败，请检查网络、链接有效期和 HTTPS 证书。') from None
    if not content.strip():
        raise SafeError('订阅内容为空，原配置保持不变。')
    return DownloadedSubscription(content, info)


class _UniqueLoader(yaml.SafeLoader):
    pass


def _unique_mapping(loader, node, deep=False):
    loader.flatten_mapping(node)
    mapping = {}
    for key_node, value_node in node.value:
        key = loader.construct_object(key_node, deep=deep)
        if key in mapping:
            raise ValueError('duplicate YAML key')
        mapping[key] = loader.construct_object(value_node, deep=deep)
    return mapping


_UniqueLoader.add_constructor(yaml.resolver.BaseResolver.DEFAULT_MAPPING_TAG, _unique_mapping)


def _document(content):
    try:
        if isinstance(content, bytes):
            text = content.decode('utf-8')
        elif isinstance(content, str):
            text = content
        else:
            raise ValueError
        if len(text.encode('utf-8')) > MAX_CONFIG or not text.strip():
            raise ValueError
        document = yaml.load(text, Loader=_UniqueLoader)
        if not isinstance(document, dict) or not document or not all(isinstance(k, str) for k in document):
            raise ValueError
        for key, kind in (('proxies', list), ('proxy-groups', list), ('rules', list),
                          ('proxy-providers', dict), ('rule-providers', dict), ('tun', dict)):
            if key in document and document[key] is not None and not isinstance(document[key], kind):
                raise ValueError
        # Reject recursive or excessively nested aliases before traversal/dumping.
        budget = [200000]
        def bounded(value, ancestors, depth=0):
            budget[0] -= 1
            if depth > 64 or budget[0] < 0:
                raise ValueError
            if isinstance(value, (dict, list)):
                identity = id(value)
                if identity in ancestors:
                    raise ValueError
                ancestors = ancestors | {identity}
                if isinstance(value, dict):
                    for child in value.values():
                        bounded(child, ancestors, depth + 1)
                else:
                    for child in value:
                        bounded(child, ancestors, depth + 1)
        bounded(document, set())
        for item in document.get('proxies') or []:
            if not isinstance(item, dict) or not isinstance(item.get('name'), str) or not item['name']:
                raise ValueError
        for item in document.get('proxy-groups') or []:
            if not isinstance(item, dict) or not isinstance(item.get('name'), str) or not item['name']:
                raise ValueError
        return text, document
    except Exception:
        raise SafeError('YAML 配置格式无效、重复、过深或超过大小限制。') from None


def _node_only(document):
    return (bool(document.get('proxies') or document.get('proxy-providers'))
            and set(document) <= {'proxies', 'proxy-providers', 'subscription-userinfo'})


def _replace_top(text, changes):
    """Replace only managed top-level sections; leave the policy text intact."""
    tree = yaml.compose(text)
    if tree.flow_style:
        # Inline top-level maps have no independent section spans to replace.
        _, document = _document(text)
        document.update(changes)
        return yaml.safe_dump(document, allow_unicode=True, sort_keys=False)
    entries = [(str(key.value), key.start_mark.index, value.end_mark.index)
               for key, value in tree.value]
    replacements = []
    remaining = dict(changes)
    for key, start, end in entries:
        if key not in changes:
            continue
        # A scalar's mark excludes its final newline and inline comment.
        if end < len(text) and text[end] != '\n' and (end == 0 or text[end - 1] != '\n'):
            newline = text.find('\n', end)
            end = len(text) if newline < 0 else newline + 1
        elif end < len(text) and text[end] == '\n':
            end += 1
        replacement = yaml.safe_dump({key: changes[key]}, allow_unicode=True, sort_keys=False)
        replacements.append((start, end, replacement))
        remaining.pop(key, None)
    for start, end, replacement in reversed(replacements):
        text = text[:start] + replacement + text[end:]
    if remaining:
        text = text.rstrip('\n') + '\n' + yaml.safe_dump(remaining, allow_unicode=True, sort_keys=False)
    return text


def _run_quiet(command, timeout=30):
    try:
        return subprocess.run(command, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL,
                              timeout=timeout, check=False).returncode == 0
    except (OSError, subprocess.TimeoutExpired):
        return False


class ProfileManager:
    def __init__(self, api, root=STATE_DIR, config_file=CONFIG_FILE, runner=None,
                 expected_uid=None, lock_file=LOCK_FILE):
        self.api = api
        self.root = Path(root)
        self.config_file = Path(config_file)
        self.runner = runner or _run_quiet
        self.expected_uid = os.geteuid() if expected_uid is None else expected_uid
        self.lock_file = Path(lock_file)
        self.index_file = self.root / 'profiles.json'
        self.journal_file = self.root / 'transaction.json'
        self.tun_state_dir = TUN_STATE_DIR
        self.provider_file = PROVIDER_FILE
        self.subscription_file = SUBSCRIPTION_FILE
        try:
            self.subscription_uid = desktop_user().pw_uid
        except SafeError:
            self.subscription_uid = self.expected_uid

    def _ensure(self):
        ensure_private_dir(self.root, self.expected_uid)
        ensure_private_dir(self.root / 'profiles', self.expected_uid)

    def _lock(self):
        self._ensure()
        return file_lock(self.lock_file, expected_uid=self.expected_uid)

    @staticmethod
    def _id(value):
        if not isinstance(value, str) or not PROFILE_ID.fullmatch(value):
            raise SafeError('配置编号无效。')
        return value

    @staticmethod
    def _name(value):
        if (not isinstance(value, str) or not value.strip() or len(value.strip()) > 120
                or any(not c.isprintable() for c in value)):
            raise SafeError('配置名称必须是 1 至 120 个可显示字符。')
        return value.strip()

    def _dir(self, profile_id):
        return self.root / 'profiles' / self._id(profile_id)

    def _archive(self, profile_id, kind='config.yaml'):
        if kind not in {'config.yaml', 'subscription.yaml', 'edit.yaml'}:
            raise SafeError('配置文件类型无效。')
        return self._dir(profile_id) / kind

    def _read_index(self):
        try:
            self.index_file.lstat()
        except FileNotFoundError:
            return {'version': 1, 'active': None, 'profiles': []}
        try:
            document = json.loads(secure_read(self.index_file, max_bytes=MAX_INDEX,
                                             expected_uid=self.expected_uid, private=True))
            return self._validate_index(document)
        except SafeError:
            raise
        except Exception:
            raise SafeError('配置档案索引无效，原文件保持不变。') from None

    def _validate_index(self, document):
        if (not isinstance(document, dict) or document.get('version') != 1
                or not isinstance(document.get('profiles'), list)
                or len(document['profiles']) > MAX_PROFILES):
            raise SafeError('配置档案索引格式无效。')
        ids = set()
        for item in document['profiles']:
            if not isinstance(item, dict):
                raise SafeError('配置档案条目无效。')
            profile_id = self._id(item.get('id'))
            if profile_id in ids:
                raise SafeError('配置档案编号重复。')
            ids.add(profile_id)
            self._name(item.get('name'))
            if item.get('source') not in {'local', 'url'}:
                raise SafeError('配置来源类型无效。')
            if item.get('url'):
                validate_url(item['url'])
            interval = item.get('interval_seconds', 0)
            if isinstance(interval, bool) or not isinstance(interval, int) or not 0 <= interval <= 2592000:
                raise SafeError('配置更新间隔无效。')
            if 0 < interval < 60:
                raise SafeError('配置更新间隔应为关闭或至少 60 秒。')
            if item.get('wrapper_provider') not in {None, False, True}:
                raise SafeError('配置资源记录无效。')
            if item.get('selections') is not None:
                self._validate_selections(item['selections'])
        if document.get('active') is not None and document['active'] not in ids:
            raise SafeError('活动配置编号不存在。')
        return copy.deepcopy(document)

    def _write_private(self, path, data):
        path = Path(path)
        self._check_target(path, private=True, expected_uid=self.expected_uid)
        atomic_write(path, data, mode=0o600, uid=self.expected_uid)

    def _save_index(self, index):
        self._write_private(self.index_file, _json(self._validate_index(index)))

    def _find(self, index, profile_id):
        self._id(profile_id)
        for item in index['profiles']:
            if item['id'] == profile_id:
                return item
        raise SafeError('配置不存在。')

    def _check_target(self, path, *, private=False, expected_uid=None):
        parent = Path(path).parent.lstat()
        if not stat.S_ISDIR(parent.st_mode):
            raise SafeError('目标目录必须是真实的普通目录。')
        try:
            info = Path(path).lstat()
        except FileNotFoundError:
            return None
        forbidden = 0o077 if private else 0o022
        if (not stat.S_ISREG(info.st_mode) or info.st_mode & forbidden
                or expected_uid is not None and info.st_uid != expected_uid):
            raise SafeError('目标文件类型、所有者或权限不符合要求。')
        return info

    def _snapshot(self, path, *, private=False, owner=None, limit=MAX_CONFIG):
        try:
            info = Path(path).lstat()
        except FileNotFoundError:
            return None
        content = secure_read(path, max_bytes=limit, expected_uid=owner, private=private)
        return {'data': content, 'mode': stat.S_IMODE(info.st_mode), 'uid': info.st_uid, 'gid': info.st_gid}

    def _restore_file(self, path, snapshot):
        if snapshot is None:
            self._check_target(path, expected_uid=self.expected_uid)
            Path(path).unlink(missing_ok=True)
        else:
            self._check_target(path, expected_uid=snapshot['uid'])
            atomic_write(path, snapshot['data'], mode=snapshot['mode'],
                         uid=snapshot['uid'], gid=snapshot['gid'])

    def _raw(self, profile_id, kind='config.yaml'):
        directory = self._dir(profile_id)
        info = directory.lstat()
        if not stat.S_ISDIR(info.st_mode) or info.st_uid != self.expected_uid or info.st_mode & 0o077:
            raise SafeError('配置档案目录必须是私有普通目录。')
        return secure_read(self._archive(profile_id, kind), max_bytes=MAX_CONFIG,
                           expected_uid=self.expected_uid, private=True)

    def _current(self):
        snapshot = self._snapshot(self.config_file, owner=self.expected_uid)
        if snapshot is None:
            raise SafeError('当前核心配置不存在。')
        _, document = _document(snapshot['data'])
        return snapshot, document

    def _archive_current(self):
        """Use a safe local baseline only to validate an unapplied archive."""
        # File safety failures must propagate; only absent/invalid YAML can fall back.
        snapshot = self._snapshot(self.config_file, owner=self.expected_uid)
        if snapshot is not None:
            try:
                _, document = _document(snapshot['data'])
                return document
            except SafeError:
                pass
        return {'external-controller': '127.0.0.1:9090', 'mixed-port': 7890,
                'allow-lan': False, 'bind-address': '127.0.0.1',
                'tun': {'enable': False}, 'secret': getattr(self.api, 'secret', None)}

    def _render(self, content, current=None):
        text, document = _document(content)
        if current is None:
            _, current = self._current()
        changes = {
            'external-controller': current.get('external-controller', '127.0.0.1:9090'),
            'mixed-port': current.get('mixed-port', 7890),
            'allow-lan': current.get('allow-lan', False),
            'bind-address': current.get('bind-address', '127.0.0.1'),
        }
        for key in ('port', 'socks-port', 'redir-port', 'tproxy-port'):
            # Explicitly disable candidate listening ports not used by the host.
            if key in current or key in document:
                changes[key] = current.get(key, 0)
        secret = getattr(self.api, 'secret', None) or current.get('secret')
        if secret is not None:
            changes['secret'] = secret
        tun = copy.deepcopy(document.get('tun') or {})
        tun['enable'] = False
        changes['tun'] = tun
        defaults = []
        if _node_only(document):
            names = [item['name'] for item in document.get('proxies') or []]
            group = {'name': 'PROXY', 'type': 'select', 'proxies': names + ['DIRECT']}
            if document.get('proxy-providers'):
                group['use'] = list(document['proxy-providers'])
            changes['proxy-groups'] = [group]
            changes['rules'] = ['MATCH,PROXY']
            defaults = ['proxy-groups', 'rules']
        rendered = _replace_top(text, changes)
        _document(rendered)
        return rendered.encode('utf-8'), defaults, list(k for k in MANAGED_KEYS if k in changes)

    def _validate(self, content, provider_content=None):
        _document(content)
        candidate = self.root / ('.candidate-' + uuid.uuid4().hex + '.yaml')
        provider = None
        try:
            if provider_content is not None:
                _document(provider_content)
                provider = self.root / ('.provider-' + uuid.uuid4().hex + '.yaml')
                self._write_private(provider, provider_content)
                _, document = _document(content)
                document['proxy-providers']['subscription']['path'] = str(provider)
                validation_content = yaml.safe_dump(document, allow_unicode=True, sort_keys=False)
            else:
                validation_content = content
            self._write_private(candidate, validation_content)
            result = self.runner([CORE, '-t', '-d', str(CORE_STATE_DIR), '-f', str(candidate)], timeout=30)
            okay = result if isinstance(result, bool) else getattr(result, 'returncode', None) == 0
            if not okay:
                raise SafeError('核心配置校验失败，之前的配置保持不变。')
        except SafeError:
            raise
        except Exception:
            raise SafeError('无法完成核心配置校验，之前的配置保持不变。') from None
        finally:
            candidate.unlink(missing_ok=True)
            if provider is not None:
                provider.unlink(missing_ok=True)

    def _runtime(self):
        try:
            configs = self.api.request('GET', '/configs', timeout=7)
            proxies = self.api.request('GET', '/proxies', timeout=7)
            if not isinstance(configs, dict) or not isinstance(proxies, dict) or not isinstance(proxies.get('proxies'), dict):
                raise ValueError
            selections = {}
            for name, item in proxies['proxies'].items():
                if (isinstance(name, str) and isinstance(item, dict)
                        and str(item.get('type', '')).lower() in {'select', 'selector'}
                        and isinstance(item.get('now'), str)):
                    selections[name] = item['now']
            return {'configs': {k: copy.deepcopy(configs[k]) for k in RUNTIME_KEYS if k in configs},
                    'selections': selections, 'tun': copy.deepcopy(configs.get('tun', {}))}
        except Exception:
            raise SafeError('无法确认核心运行状态，未替换配置。') from None

    def _tun_files_off(self):
        for filename in ('pending.json', 'confirmed.json'):
            try:
                (Path(self.tun_state_dir) / filename).lstat()
            except FileNotFoundError:
                continue
            raise SafeError('TUN 存在开启或恢复记录，请先关闭 TUN 再替换配置。')
        _, current = self._current()
        if bool((current.get('tun') or {}).get('enable')):
            raise SafeError('TUN 已开启，请先关闭 TUN 再替换配置。')

    def _tun_off(self, runtime=None):
        self._tun_files_off()
        if runtime is None:
            runtime = self._runtime()
        if not isinstance(runtime.get('tun'), dict) or bool(runtime['tun'].get('enable')):
            raise SafeError('TUN 已开启或状态无法确认，请先关闭 TUN 再替换配置。')

    def _verify(self, content):
        _, expected = _document(content)
        response = self.api.request('GET', '/configs', timeout=7)
        if not isinstance(response, dict):
            raise SafeError('核心配置回读无效。')
        if str(response.get('mode', '')).lower() != str(expected.get('mode', 'rule')).lower():
            raise SafeError('核心模式回读与候选配置不一致。')
        for key in ('mixed-port', 'port', 'socks-port', 'redir-port', 'tproxy-port', 'allow-lan', 'bind-address'):
            if key in expected and response.get(key) != expected[key]:
                raise SafeError('核心监听设置回读与候选配置不一致。')
        tun = response.get('tun')
        if not isinstance(tun, dict) or bool(tun.get('enable')):
            raise SafeError('核心 TUN 状态回读不符合关闭要求。')
        groups = expected.get('proxy-groups') or []
        if groups:
            proxies = self.api.request('GET', '/proxies', timeout=7)
            actual = proxies.get('proxies') if isinstance(proxies, dict) else None
            if not isinstance(actual, dict) or any(group['name'] not in actual for group in groups):
                raise SafeError('核心策略组回读不完整。')
        if expected.get('rules') is not None:
            rules = self.api.request('GET', '/rules', timeout=7)
            actual = rules.get('rules') if isinstance(rules, dict) else None
            if not isinstance(actual, list) or len(actual) != len(expected['rules']):
                raise SafeError('核心规则数量回读与候选配置不一致。')

    def _load(self, content):
        self.api.request('PUT', '/configs?force=true', {'payload': content.decode('utf-8')}, timeout=30)
        self._verify(content)

    @staticmethod
    def _validate_selections(selections):
        if (not isinstance(selections, dict) or len(selections) > 512
                or any(not isinstance(k, str) or not isinstance(v, str)
                       or len(k) > 4096 or len(v) > 4096 for k, v in selections.items())):
            raise SafeError('节点选择记录无效。')
        return selections

    def _selections(self, selections):
        self._validate_selections(selections)
        if not selections:
            return
        proxies = self.api.request('GET', '/proxies', timeout=7)
        actual = proxies.get('proxies') if isinstance(proxies, dict) else None
        if not isinstance(actual, dict):
            raise SafeError('无法确认策略组选择。')
        applied = {}
        for name, selected in selections.items():
            item = actual.get(name)
            if (isinstance(item, dict) and str(item.get('type', '')).lower() in {'select', 'selector'}
                    and selected in item.get('all', [])):
                self.api.request('PUT', '/proxies/' + urllib.parse.quote(name, safe=''),
                                 {'name': selected}, timeout=7)
                applied[name] = selected
        if applied:
            result = self.api.request('GET', '/proxies', timeout=7)
            actual = result.get('proxies') if isinstance(result, dict) else None
            if not isinstance(actual, dict) or any(actual.get(name, {}).get('now') != value for name, value in applied.items()):
                raise SafeError('恢复节点选择回读失败。')

    def _restore_runtime(self, content, runtime):
        self._load(content)
        patch = runtime.get('configs', {})
        if patch:
            self.api.request('PATCH', '/configs', patch, timeout=7)
            response = self.api.request('GET', '/configs', timeout=7)
            if not isinstance(response, dict) or any(response.get(key) != value for key, value in patch.items()):
                raise SafeError('恢复核心运行设置回读失败。')
        self._selections(runtime.get('selections', {}))

    @staticmethod
    def _encode_snapshot(snapshot):
        if snapshot is None:
            return None
        return {**snapshot, 'data': base64.b64encode(snapshot['data']).decode('ascii')}

    @staticmethod
    def _decode_snapshot(snapshot, limit=MAX_BACKUP):
        if snapshot is None:
            return None
        if (not isinstance(snapshot, dict) or not isinstance(snapshot.get('data'), str)
                or not all(isinstance(snapshot.get(key), int) for key in ('mode', 'uid', 'gid'))
                or snapshot['uid'] < 0 or snapshot['gid'] < 0
                or snapshot['mode'] & 0o022 or not 0 <= snapshot['mode'] <= 0o777):
            raise SafeError('配置恢复记录无效。')
        try:
            data = base64.b64decode(snapshot['data'], validate=True)
        except Exception:
            raise SafeError('配置恢复记录编码无效。') from None
        if len(data) > limit:
            raise SafeError('配置恢复记录超过大小限制。')
        return {**snapshot, 'data': data}

    def _journal_path(self, relative):
        path = PurePosixPath(relative)
        if (not isinstance(relative, str) or path.is_absolute() or '..' in path.parts
                or str(path) != relative):
            raise SafeError('配置恢复路径无效。')
        if relative in {'profiles.json', 'settings.json'} or relative in STATS_FILES:
            return self.root / relative
        if (len(path.parts) == 3 and path.parts[0] == 'profiles'
                and PROFILE_ID.fullmatch(path.parts[1])
                and path.parts[2] in {'config.yaml', 'subscription.yaml'}):
            return self.root / relative
        raise SafeError('配置恢复路径不在允许范围。')

    def _restore_journal(self, journal):
        if not isinstance(journal, dict) or journal.get('version') != 1 or not isinstance(journal.get('files'), dict):
            raise SafeError('未完成的配置事务记录无效。')
        decoded = []
        for relative, encoded in journal['files'].items():
            path = self._journal_path(relative)
            snapshot = self._decode_snapshot(encoded)
            if snapshot is not None and snapshot['uid'] != self.expected_uid:
                raise SafeError('配置恢复文件所有者不符合要求。')
            decoded.append((relative, path, snapshot))
        original = self._decode_snapshot(journal.get('config'), MAX_CONFIG)
        provider = self._decode_snapshot(journal.get('provider'), MAX_CONFIG)
        if original is not None and original['uid'] != self.expected_uid:
            raise SafeError('配置恢复所有者不符合要求。')
        runtime = journal.get('runtime')
        if journal.get('apply') and (original is None or not isinstance(runtime, dict)):
            raise SafeError('核心恢复记录不完整。')
        # File/metadata recovery must still run when the core is unreachable.
        failures = []
        if journal.get('provider_touched'):
            try:
                self._restore_file(self.provider_file, provider)
            except Exception:
                failures.append('provider')
        if journal.get('apply'):
            try:
                self._restore_file(self.config_file, original)
            except Exception:
                failures.append('config')
        for relative, path, snapshot in decoded:
            try:
                if relative.startswith('profiles/'):
                    ensure_private_dir(path.parent, self.expected_uid)
                if relative in STATS_FILES:
                    if snapshot is None:
                        self._clear_stats_file(path)
                    else:
                        self._install_stats(path, snapshot['data'])
                else:
                    self._restore_file(path, snapshot)
            except Exception:
                failures.append('state')
        if journal.get('apply'):
            try:
                self._restore_runtime(original['data'], runtime)
            except Exception:
                failures.append('runtime')
        if failures:
            raise SafeError('配置恢复未完成，恢复记录已保留。')

    def _recover_locked(self):
        try:
            self.journal_file.lstat()
        except FileNotFoundError:
            return
        try:
            journal = json.loads(secure_read(self.journal_file, max_bytes=MAX_BACKUP * 2,
                                            expected_uid=self.expected_uid, private=True))
            if journal.get('apply'):
                self._tun_files_off()
                try:
                    runtime = self._runtime()
                except SafeError:
                    runtime = None
                if runtime is not None:
                    self._tun_off(runtime)
            self._restore_journal(journal)
            self.journal_file.unlink()
        except Exception:
            raise SafeError('存在未完成的配置事务；恢复未完成，请检查核心、TUN 和私有恢复文件。') from None

    def _transaction(self, index, archives=None, candidate=None, provider_content=None,
                     settings=None, stats=None, selections=None, runtime_settings=None):
        archives = archives or {}
        stats = stats or {}
        apply = candidate is not None
        runtime = None
        config_snapshot = None
        provider_snapshot = None
        if apply:
            persistent = {}
            if runtime_settings:
                for key in ('mode', 'log-level', 'ipv6'):
                    if key in runtime_settings:
                        persistent[key] = runtime_settings[key]
                if 'mode' in persistent:
                    if not isinstance(persistent['mode'], str) or persistent['mode'].lower() not in {'rule', 'global', 'direct'}:
                        raise SafeError('备份中的核心模式无效。')
                    persistent['mode'] = persistent['mode'].lower()
                if 'log-level' in persistent and persistent['log-level'] not in {'debug', 'info', 'warning', 'error', 'silent'}:
                    raise SafeError('备份中的日志级别无效。')
                if 'ipv6' in persistent and not isinstance(persistent['ipv6'], bool):
                    raise SafeError('备份中的 IPv6 设置无效。')
            if persistent:
                candidate = _replace_top(candidate.decode('utf-8'), persistent).encode('utf-8')
            config_snapshot, _ = self._current()
            runtime = self._runtime()
            self._tun_off(runtime)
            self._validate(candidate, provider_content=provider_content)
            if provider_content is not None:
                provider_snapshot = self._snapshot(self.provider_file, private=True)
                if provider_snapshot is None:
                    raise SafeError('原始文件订阅资源不存在，未替换配置。')
        targets = {'profiles.json': _json(index)}
        targets.update(archives)
        if settings is not None:
            targets['settings.json'] = settings
        for relative in targets:
            path = self._journal_path(relative)
            if relative.startswith('profiles/'):
                ensure_private_dir(path.parent, self.expected_uid)
        snapshots = {relative: self._snapshot(self._journal_path(relative), private=True,
                                              owner=self.expected_uid, limit=MAX_BACKUP)
                     for relative in targets}
        for relative in stats:
            if relative not in STATS_FILES:
                raise SafeError('统计备份路径无效。')
            path = self.root / relative
            if path.exists():
                snapshots[relative] = {'data': self._sqlite_snapshot(path), 'uid': self.expected_uid,
                                       'gid': path.stat().st_gid, 'mode': 0o600}
            else:
                snapshots[relative] = None
        journal = {'version': 1, 'apply': apply,
                   'files': {key: self._encode_snapshot(value) for key, value in snapshots.items()},
                   'config': self._encode_snapshot(config_snapshot), 'runtime': runtime,
                   'provider_touched': provider_content is not None,
                   'provider': self._encode_snapshot(provider_snapshot)}
        self._write_private(self.journal_file, _json(journal))
        try:
            if apply:
                if provider_content is not None:
                    replacement = {**provider_snapshot, 'data': provider_content}
                    self._restore_file(self.provider_file, replacement)
                self._restore_file(self.config_file, {**config_snapshot, 'data': candidate})
                self._load(candidate)
                self._selections(selections or {})
            # Index is the final commit marker.  A surviving journal always rolls back.
            for relative, content in targets.items():
                if relative != 'profiles.json':
                    self._write_private(self._journal_path(relative), content)
            for relative, content in stats.items():
                self._install_stats(self.root / relative, content)
            self._save_index(index)
            self.journal_file.unlink()
        except BaseException as error:
            try:
                self._restore_journal(journal)
                self.journal_file.unlink()
            except BaseException:
                raise SafeError('配置操作失败且恢复未完成；原始恢复记录已保留，请检查核心状态。') from None
            if isinstance(error, (KeyboardInterrupt, SystemExit)):
                raise
            raise SafeError('配置操作失败，已恢复之前的文件、运行设置与活动配置。') from None

    def _metadata(self, name, source, url=None):
        return {'id': uuid.uuid4().hex, 'name': self._name(name), 'source': source,
                'url': url, 'created_at': _now(), 'updated_at': _now(), 'last_attempt': None,
                'last_error': None, 'interval_seconds': 0, 'selections': {}}

    def _public(self, item, index):
        content = self._raw(item['id'])
        _, document = _document(content)
        defaults = ['proxy-groups', 'rules'] if _node_only(document) else []
        groups = document.get('proxy-groups') or []
        rules = document.get('rules') or []
        providers = document.get('proxy-providers') or {}
        rule_providers = document.get('rule-providers') or {}
        node_count = len(document.get('proxies') or [])
        if item.get('wrapper_provider'):
            try:
                _, subscription = _document(self._raw(item['id'], 'subscription.yaml'))
                node_count += len(subscription.get('proxies') or [])
            except SafeError:
                pass
        if defaults:
            public_groups = [{'name': 'PROXY', 'type': 'select'}]
            public_rules = ['MATCH,PROXY']
        else:
            public_groups = [{'name': _public_text(group['name']), 'type': _public_text(group.get('type', ''))}
                             for group in groups]
            public_rules = [_public_text(rule) for rule in rules]
        url_masked = None
        if item.get('url'):
            url_masked = 'https://' + sanitize(urllib.parse.urlsplit(item['url']).hostname) + '/[链接已隐藏]'
        return {
            'id': item['id'], 'name': _public_text(item['name']), 'source': item['source'],
            'active': index['active'] == item['id'], 'created_at': item.get('created_at'),
            'updated_at': item.get('updated_at'), 'last_attempt': item.get('last_attempt'),
            'last_error': _public_text(item['last_error']) if item.get('last_error') else None,
            'interval_seconds': item.get('interval_seconds', 0), 'url_masked': url_masked,
            'node_count': node_count, 'group_count': len(public_groups), 'rule_count': len(public_rules),
            'provider_count': len(providers) + len(rule_providers), 'groups': public_groups,
            'rules': public_rules,
            'providers': [{'name': _public_text(name), 'kind': 'proxy', 'type': _public_text(value.get('type', ''))}
                          for name, value in providers.items() if isinstance(value, dict)]
                         + [{'name': _public_text(name), 'kind': 'rule', 'type': _public_text(value.get('type', ''))}
                            for name, value in rule_providers.items() if isinstance(value, dict)],
            'managed_overrides': [key for key in MANAGED_KEYS
                                  if key in {'external-controller', 'secret', 'mixed-port', 'allow-lan', 'bind-address', 'tun'}
                                  or key in document],
            'defaults_added': defaults, 'subscription_info': _subscription_info(item.get('subscription_info')),
            'selections': {_public_text(key): _public_text(value) for key, value in item.get('selections', {}).items()},
        }

    @safe_operation('初始化当前配置档案失败，当前配置保持不变。')
    def bootstrap(self):
        with self._lock():
            self._recover_locked()
            index = self._read_index()
            if index['active']:
                return self._public(self._find(index, index['active']), index)
            if index['profiles']:
                raise SafeError('已有配置档案但未指定活动配置，请选择一个配置。')
            snapshot, document = self._current()
            item = self._metadata('当前配置', 'local')
            ensure_private_dir(self._dir(item['id']), self.expected_uid)
            self._write_private(self._archive(item['id']), snapshot['data'])
            provider = (document.get('proxy-providers') or {}).get('subscription')
            if (isinstance(provider, dict) and provider.get('type') == 'file'
                    and provider.get('path') == str(self.provider_file)):
                provider_snapshot = self._snapshot(self.provider_file, private=True)
                if provider_snapshot is not None:
                    _document(provider_snapshot['data'])
                    self._write_private(self._archive(item['id'], 'subscription.yaml'), provider_snapshot['data'])
                    item['wrapper_provider'] = True
                    try:
                        self.subscription_file.lstat()
                    except FileNotFoundError:
                        pass
                    else:
                        raw_url = secure_read(self.subscription_file, max_bytes=16384,
                                              expected_uid=self.subscription_uid, private=True)
                        item['url'] = validate_url(raw_url.decode('utf-8').strip())
                        item['source'] = 'url'
            try:
                item['selections'] = self._runtime()['selections']
            except SafeError:
                pass
            index['profiles'].append(item)
            index['active'] = item['id']
            self._save_index(index)
            return self._public(item, index)

    @safe_operation('读取配置列表失败。')
    def list(self):
        self._ensure()
        if self.journal_file.exists():
            with self._lock():
                self._recover_locked()
        index = self._read_index()
        return [self._public(item, index) for item in index['profiles']]

    @safe_operation('读取配置摘要失败。')
    def summary(self, profile_id):
        self._ensure()
        index = self._read_index()
        return self._public(self._find(index, profile_id), index)

    def _add(self, name, content, source, url=None):
        index = self._read_index()
        if len(index['profiles']) >= MAX_PROFILES:
            raise SafeError('配置数量已达上限，请先删除不用的配置。')
        rendered, _, _ = self._render(content, current=self._archive_current())
        self._validate(rendered)
        item = self._metadata(name, source, url)
        item['subscription_info'] = _subscription_info(getattr(content, 'subscription_info', None))
        index['profiles'].append(item)
        self._transaction(index, archives={'profiles/' + item['id'] + '/config.yaml': content})
        return self._public(item, index)

    @safe_operation('导入本地配置失败，原配置保持不变。')
    def add_local(self, name, path):
        self._name(name)
        with self._lock():
            self._recover_locked()
            content = secure_read(path, max_bytes=MAX_CONFIG, private=False)
            return self._add(name, content, 'local')

    @safe_operation('导入订阅失败，原配置保持不变。')
    def add_url(self, name, url):
        self._name(name)
        url = validate_url(url)
        with self._lock():
            self._recover_locked()
            content = download_subscription(url)
            return self._add(name, content, 'url', url)

    def _prepared(self, item, raw=None, subscription=None, current=None):
        raw = self._raw(item['id']) if raw is None else raw
        rendered, _, _ = self._render(raw, current=current)
        if item.get('wrapper_provider'):
            _, document = _document(raw)
            provider = (document.get('proxy-providers') or {}).get('subscription')
            if (not isinstance(provider, dict) or provider.get('type') != 'file'
                    or provider.get('path') != str(self.provider_file)):
                raise SafeError('原始文件订阅包装已经变化，请重新导入完整配置。')
            subscription = self._raw(item['id'], 'subscription.yaml') if subscription is None else subscription
        return rendered, subscription

    @safe_operation('切换配置失败，原配置保持不变。')
    def switch(self, profile_id):
        with self._lock():
            self._recover_locked()
            index = self._read_index()
            item = self._find(index, profile_id)
            rendered, provider = self._prepared(item)
            runtime = self._runtime()
            if index['active']:
                self._find(index, index['active'])['selections'] = runtime['selections']
            index['active'] = item['id']
            self._transaction(index, candidate=rendered, provider_content=provider,
                              selections=item.get('selections', {}))
            return self._public(item, index)

    @safe_operation('重命名配置失败。')
    def rename(self, profile_id, name):
        name = self._name(name)
        with self._lock():
            self._recover_locked()
            index = self._read_index()
            item = self._find(index, profile_id)
            item['name'] = name
            self._save_index(index)
            return self._public(item, index)

    @safe_operation('修改订阅设置失败。')
    def update_metadata(self, profile_id, url=None, interval_seconds=None):
        if url is not None:
            url = validate_url(url)
        if interval_seconds is not None:
            SettingsStore.validate('auto_update_seconds', interval_seconds)
        with self._lock():
            self._recover_locked()
            index = self._read_index()
            item = self._find(index, profile_id)
            if url is not None:
                item['url'] = url
                item['source'] = 'url'
            if interval_seconds is not None:
                item['interval_seconds'] = interval_seconds
            self._save_index(index)
            return self._public(item, index)

    @safe_operation('保存当前配置的节点选择记录失败。')
    def record_selection(self, group, name, expected_profile_id=None):
        self._validate_selections({group: name})
        if not group or not name:
            raise SafeError('策略组和节点名称不能为空。')
        if expected_profile_id is not None:
            self._id(expected_profile_id)
        with self._lock():
            self._recover_locked()
            index = self._read_index()
            if expected_profile_id is not None and index['active'] != expected_profile_id:
                raise SafeError('活动配置已变化，未保存之前的节点选择记录。')
            if index['active'] is None:
                raise SafeError('尚未初始化活动配置档案。')
            response = self.api.request('GET', '/proxies', timeout=7)
            proxies = response.get('proxies') if isinstance(response, dict) else None
            selected = proxies.get(group) if isinstance(proxies, dict) else None
            if not isinstance(selected, dict) or selected.get('now') != name:
                raise SafeError('核心策略组的当前选择已变化，未保存过期记录。')
            item = self._find(index, index['active'])
            selections = dict(item.get('selections', {}))
            selections[group] = name
            self._validate_selections(selections)
            item['selections'] = selections
            self._save_index(index)
            return {'id': item['id'], 'message': '当前配置的节点选择已记录。'}

    @safe_operation('删除配置失败，原配置保持不变。')
    def delete(self, profile_id, replacement=None):
        with self._lock():
            self._recover_locked()
            index = self._read_index()
            item = self._find(index, profile_id)
            for kind in ('config.yaml', 'subscription.yaml', 'edit.yaml'):
                path = self._archive(item['id'], kind)
                self._check_target(path, private=True, expected_uid=self.expected_uid)
            rendered = provider = None
            selections = {}
            if index['active'] == profile_id:
                if replacement is None or replacement == profile_id:
                    raise SafeError('删除活动配置前必须选择另一个替代配置。')
                other = self._find(index, replacement)
                rendered, provider = self._prepared(other)
                selections = other.get('selections', {})
                index['active'] = replacement
            index['profiles'] = [profile for profile in index['profiles'] if profile['id'] != profile_id]
            self._transaction(index, candidate=rendered, provider_content=provider, selections=selections)
            try:
                for kind in ('config.yaml', 'subscription.yaml', 'edit.yaml'):
                    self._archive(item['id'], kind).unlink(missing_ok=True)
                self._dir(item['id']).rmdir()
                message = '配置已删除。'
            except OSError:
                message = '配置记录已删除；私有档案文件清理未完成。'
            return {'id': profile_id, 'message': message, 'replacement': replacement}

    @safe_operation('更新订阅失败，原配置保持不变。')
    def update(self, profile_id):
        with self._lock():
            self._recover_locked()
            index = self._read_index()
            item = self._find(index, profile_id)
            if not item.get('url'):
                raise SafeError('本地配置未设置订阅链接，请编辑或重新导入。')
            try:
                content = download_subscription(item['url'])
                _, document = _document(content)
                archives = {}
                if item.get('wrapper_provider') and _node_only(document):
                    raw = self._raw(profile_id)
                    provider = content
                    archives['profiles/' + profile_id + '/subscription.yaml'] = content
                else:
                    raw = content
                    provider = None
                    item.pop('wrapper_provider', None)
                    archives['profiles/' + profile_id + '/config.yaml'] = content
                rendered, provider = self._prepared(item, raw=raw, subscription=provider)
                item['updated_at'] = _now()
                item['last_attempt'] = _now()
                item['last_error'] = None
                item['subscription_info'] = _subscription_info(getattr(content, 'subscription_info', None))
                if index['active'] == profile_id:
                    item['selections'] = self._runtime()['selections']
                    self._transaction(index, archives, candidate=rendered, provider_content=provider,
                                      selections=item.get('selections', {}))
                else:
                    self._validate(rendered, provider_content=provider)
                    self._transaction(index, archives)
                return self._public(item, index)
            except Exception as error:
                # Keep the original raw data and active identity; only record a safe failure status.
                if self.journal_file.exists():
                    raise SafeError('订阅更新失败且恢复未完成；恢复记录已保留，请检查核心状态。') from None
                else:
                    original_index = self._read_index()
                    original_item = self._find(original_index, profile_id)
                    original_item['last_attempt'] = _now()
                    original_item['last_error'] = '订阅更新失败；原配置保持不变。'
                    self._save_index(original_index)
                if isinstance(error, SafeError):
                    raise error
                raise SafeError('订阅更新失败，之前的配置与运行状态保持不变。') from None

    @safe_operation('无法创建私有编辑副本。')
    def editor_path(self, profile_id):
        with self._lock():
            self._recover_locked()
            index = self._read_index()
            self._find(index, profile_id)
            path = self._archive(profile_id, 'edit.yaml')
            self._write_private(path, self._raw(profile_id))
            return path

    @safe_operation('保存编辑失败，之前的配置保持不变。')
    def edit(self, profile_id, text, apply=False):
        if not isinstance(apply, bool):
            raise SafeError('应用选项无效。')
        _, document = _document(text)
        content = text.encode('utf-8') if isinstance(text, str) else text
        with self._lock():
            self._recover_locked()
            index = self._read_index()
            item = self._find(index, profile_id)
            if index['active'] == profile_id and not apply:
                raise SafeError('活动配置编辑必须确认应用；可先保留私有编辑副本。')
            if item.get('wrapper_provider'):
                provider = (document.get('proxy-providers') or {}).get('subscription')
                if (not isinstance(provider, dict) or provider.get('path') != str(self.provider_file)
                        or provider.get('type') != 'file'):
                    item.pop('wrapper_provider', None)
            rendered, provider = self._prepared(item, raw=content,
                                                current=self._archive_current() if not apply else None)
            item['updated_at'] = _now()
            item['last_error'] = None
            archives = {'profiles/' + profile_id + '/config.yaml': content}
            if apply:
                runtime = self._runtime()
                if index['active']:
                    self._find(index, index['active'])['selections'] = runtime['selections']
                index['active'] = profile_id
                self._transaction(index, archives, candidate=rendered, provider_content=provider,
                                  selections=item.get('selections', {}))
            else:
                self._validate(rendered, provider_content=provider)
                self._transaction(index, archives)
            return self._public(item, index)

    @safe_operation('导出配置失败。')
    def export(self, profile_id, path=None):
        with self._lock():
            self._recover_locked()
            index = self._read_index()
            item = self._find(index, profile_id)
            if path is None:
                ensure_private_dir(self.root / 'exports', self.expected_uid)
                path = self.root / 'exports' / (profile_id + '.yaml')
            path = Path(path)
            self._output_path(path)
            self._check_target(path, private=False)
            atomic_write(path, self._raw(profile_id), mode=0o600, uid=self.expected_uid)
            return {'id': item['id'], 'path': str(path), 'message': '配置已导出到私有文件。'}

    def _output_path(self, path):
        resolved = Path(path).resolve(strict=False)
        critical = {self.config_file.resolve(strict=False), self.provider_file.resolve(strict=False),
                    self.lock_file.resolve(strict=False),
                    (self.config_file.parent / 'controller.secret').resolve(strict=False)}
        if resolved in critical:
            raise SafeError('导出或备份不能覆盖核心配置、认证、订阅资源或操作锁。')
        root = self.root.resolve(strict=False)
        try:
            relative = resolved.relative_to(root)
        except ValueError:
            return
        if len(relative.parts) < 2 or relative.parts[0] not in {'exports', 'backups'}:
            raise SafeError('导出或备份只能写入状态目录中的 exports 或 backups 目录。')

    def _sqlite_snapshot(self, path):
        self._check_target(path, private=True, expected_uid=self.expected_uid)
        temporary = self.root / ('.sqlite-' + uuid.uuid4().hex)
        try:
            atomic_write(temporary, b'', mode=0o600, uid=self.expected_uid)
            with sqlite3.connect('file:' + urllib.parse.quote(str(path)) + '?mode=ro', uri=True,
                                 timeout=5) as source, sqlite3.connect(temporary, timeout=5) as destination:
                self._sqlite_backup(source, destination)
            return secure_read(temporary, max_bytes=MAX_BACKUP, expected_uid=self.expected_uid, private=True)
        finally:
            temporary.unlink(missing_ok=True)

    @staticmethod
    def _sqlite_backup(source, destination):
        deadline = time.monotonic() + 30

        def progress(status, remaining, total):
            if time.monotonic() > deadline:
                raise SafeError('统计数据库备份或恢复超时。')

        source.backup(destination, pages=128, sleep=0.05, progress=progress)

    def _check_sqlite(self, content):
        if not content.startswith(b'SQLite format 3\x00'):
            raise SafeError('统计备份不是有效的 SQLite 数据库。')
        temporary = self.root / ('.sqlite-check-' + uuid.uuid4().hex)
        try:
            self._write_private(temporary, content)
            with sqlite3.connect('file:' + urllib.parse.quote(str(temporary)) + '?mode=ro',
                                 uri=True, timeout=5) as connection:
                if connection.execute('PRAGMA quick_check').fetchone() != ('ok',):
                    raise SafeError('统计备份数据库校验失败。')
        finally:
            temporary.unlink(missing_ok=True)

    def _install_stats(self, path, content):
        self._check_sqlite(content)
        self._check_target(path, private=True, expected_uid=self.expected_uid)
        temporary = self.root / ('.sqlite-restore-' + uuid.uuid4().hex)
        try:
            self._write_private(temporary, content)
            if not path.exists():
                self._write_private(path, b'')
            with sqlite3.connect('file:' + urllib.parse.quote(str(temporary)) + '?mode=ro',
                                 uri=True, timeout=5) as source, sqlite3.connect(path, timeout=5) as destination:
                self._sqlite_backup(source, destination)
            path.chmod(0o600)
        finally:
            temporary.unlink(missing_ok=True)

    def _clear_stats_file(self, path):
        # A newly created destination can still be open in the collector; clear in place.
        if path.exists():
            self._check_target(path, private=True, expected_uid=self.expected_uid)
            with sqlite3.connect(path, timeout=5) as connection:
                tables = connection.execute("SELECT name FROM sqlite_master WHERE type='table' AND name NOT LIKE 'sqlite_%'").fetchall()
                for (name,) in tables:
                    connection.execute('DROP TABLE "' + name.replace('"', '""') + '"')

    @safe_operation('创建备份失败。')
    def backup(self, path=None, include_stats=False):
        if not isinstance(include_stats, bool):
            raise SafeError('统计备份选项无效。')
        with self._lock():
            self._recover_locked()
            index = self._read_index()
            runtime = {'configs': {}, 'selections': {}}
            try:
                runtime = self._runtime()
                if index['active']:
                    self._find(index, index['active'])['selections'] = runtime['selections']
            except SafeError:
                pass
            files = {'profiles.json': _json(index),
                     'settings.json': _json(SettingsStore(self.root, self.expected_uid).load(include_secrets=True)),
                     'runtime.json': _json(runtime)}
            for item in index['profiles']:
                files['profiles/' + item['id'] + '/config.yaml'] = self._raw(item['id'])
                if item.get('wrapper_provider'):
                    files['profiles/' + item['id'] + '/subscription.yaml'] = self._raw(item['id'], 'subscription.yaml')
            if include_stats:
                for name in sorted(STATS_FILES):
                    if (self.root / name).exists():
                        files[name] = self._sqlite_snapshot(self.root / name)
            if sum(map(len, files.values())) > MAX_BACKUP:
                raise SafeError('备份超过 128 MiB 大小限制。')
            manifest = {'version': 1, 'created_at': _now(),
                        'files': {name: hashlib.sha256(content).hexdigest() for name, content in files.items()}}
            files['manifest.json'] = _json(manifest)
            if path is None:
                ensure_private_dir(self.root / 'backups', self.expected_uid)
                path = self.root / 'backups' / (datetime.now(timezone.utc).strftime('%Y%m%dT%H%M%SZ-')
                                                + uuid.uuid4().hex[:8] + '.tar.gz')
            path = Path(path)
            self._output_path(path)
            self._check_target(path, private=False)
            buffer = io.BytesIO()
            with tarfile.open(fileobj=buffer, mode='w:gz') as archive:
                for name, content in files.items():
                    entry = tarfile.TarInfo(name)
                    entry.size, entry.mode, entry.mtime = len(content), 0o600, int(time.time())
                    archive.addfile(entry, io.BytesIO(content))
            atomic_write(path, buffer.getvalue(), mode=0o600, uid=self.expected_uid)
            return {'path': str(path), 'profile_count': len(index['profiles']),
                    'include_stats': bool(set(files) & STATS_FILES), 'message': '备份已保存到私有文件。'}

    def _read_backup(self, path):
        raw = secure_read(path, max_bytes=MAX_BACKUP, private=True)
        files, total = {}, 0
        try:
            with tarfile.open(fileobj=io.BytesIO(raw), mode='r:gz') as archive:
                for member in archive:
                    name = member.name
                    if (not member.isfile() or name in files or len(files) >= MAX_PROFILES * 2 + 8
                            or member.size < 0 or member.size > MAX_BACKUP):
                        raise ValueError
                    if name not in STATS_FILES and member.size > (MAX_INDEX if name.endswith('.json') else MAX_CONFIG):
                        raise ValueError
                    if name not in {'manifest.json', 'runtime.json'}:
                        self._journal_path(name)
                    total += member.size
                    if total > MAX_BACKUP:
                        raise ValueError
                    stream = archive.extractfile(member)
                    if stream is None:
                        raise ValueError
                    with stream:
                        content = stream.read(member.size + 1)
                    if len(content) != member.size:
                        raise ValueError
                    files[name] = content
            manifest = json.loads(files.pop('manifest.json'))
            if (not isinstance(manifest, dict) or manifest.get('version') != 1
                    or not isinstance(manifest.get('files'), dict) or set(manifest['files']) != set(files)
                    or any(hashlib.sha256(content).hexdigest() != manifest['files'][name]
                           for name, content in files.items())):
                raise ValueError
            index = self._validate_index(json.loads(files['profiles.json']))
            settings = SettingsStore.validate_document(json.loads(files['settings.json']))
            runtime = json.loads(files['runtime.json'])
            if not isinstance(runtime, dict) or not isinstance(runtime.get('configs'), dict):
                raise ValueError
            self._validate_selections(runtime.get('selections', {}))
            expected = {'profiles.json', 'settings.json', 'runtime.json'}
            for item in index['profiles']:
                key = 'profiles/' + item['id'] + '/config.yaml'
                _document(files[key])
                expected.add(key)
                if item.get('wrapper_provider'):
                    provider_key = 'profiles/' + item['id'] + '/subscription.yaml'
                    _document(files[provider_key])
                    expected.add(provider_key)
            if set(files) - expected - STATS_FILES:
                raise ValueError
            for name in set(files) & STATS_FILES:
                self._check_sqlite(files[name])
            return index, settings, runtime, files
        except SafeError:
            raise
        except Exception:
            raise SafeError('备份文件无效、损坏或包含不允许的内容，原状态保持不变。') from None

    @safe_operation('恢复备份失败，原状态保持不变。')
    def restore(self, path, include_stats=None, include_settings=True, include_profiles=True):
        if (include_stats is not None and not isinstance(include_stats, bool)
                or not isinstance(include_settings, bool) or not isinstance(include_profiles, bool)):
            raise SafeError('恢复内容选项无效。')
        with self._lock():
            self._recover_locked()
            index, settings, runtime, files = self._read_backup(path)
            current_index = self._read_index()
            archives, candidate, provider, selections = {}, None, None, {}
            if include_profiles:
                for item in index['profiles']:
                    key = 'profiles/' + item['id'] + '/config.yaml'
                    raw = files[key]
                    provider_key = 'profiles/' + item['id'] + '/subscription.yaml'
                    provider_content = files.get(provider_key) if item.get('wrapper_provider') else None
                    rendered, provider_content = self._prepared(item, raw=raw, subscription=provider_content)
                    self._validate(rendered, provider_content=provider_content)
                    archives[key] = raw
                    if provider_content is not None:
                        archives[provider_key] = provider_content
                    if item['id'] == index['active']:
                        candidate, provider = rendered, provider_content
                        selections = item.get('selections', {})
                if candidate is None and current_index['active'] is not None:
                    raise SafeError('备份没有活动配置，无法覆盖正在使用的配置。')
            else:
                index = current_index
            stats = {name: files[name] for name in set(files) & STATS_FILES} if include_stats is not False else {}
            self._transaction(index, archives, candidate=candidate, provider_content=provider,
                              settings=_json(settings) if include_settings else None,
                              stats=stats, selections=selections,
                              runtime_settings=runtime.get('configs') if candidate is not None else None)
            return {'profile_count': len(index['profiles']), 'include_profiles': include_profiles,
                    'include_settings': include_settings, 'include_stats': bool(stats),
                    'message': '备份已恢复，核心状态已核对。' if candidate is not None else '所选备份内容已恢复。'}
