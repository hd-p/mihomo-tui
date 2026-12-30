"""Root-managed GNOME proxy settings for the configured desktop session.

Only non-secret settings are saved.  The first enable saves the original
configuration; disable restores it, including a previous manual or auto mode.
The optional constructor dependencies let tests use a synthetic desktop.
"""

import ast
from contextlib import contextmanager
import fcntl
import json
import os
from pathlib import Path
import pwd
import stat
import subprocess
import uuid


class SafeError(RuntimeError):
    """A deliberate message that the TUI can display safely."""


class SystemProxyError(SafeError):
    """A safe, user-visible message without subprocess output or credentials."""


BASE = "org.gnome.system.proxy"
HTTP = BASE + ".http"
HTTPS = BASE + ".https"
SOCKS = BASE + ".socks"
from mihomo_common import desktop_user

_DESKTOP = desktop_user()
USER = _DESKTOP.pw_name
USER_UID = _DESKTOP.pw_uid
USER_HOME = _DESKTOP.pw_dir
STATE_FILE = "system-proxy.json"
MAX_STATE_BYTES = 65536

# Authentication names and passwords must never enter this allowlist.
KINDS = {
    BASE + "/ignore-hosts": list,
    BASE + "/use-same-proxy": bool,
    HTTP + "/host": str,
    HTTP + "/port": int,
    HTTP + "/enabled": bool,
    HTTP + "/use-authentication": bool,
    HTTPS + "/host": str,
    HTTPS + "/port": int,
    SOCKS + "/host": str,
    SOCKS + "/port": int,
    BASE + "/mode": str,
}
MANAGED = {
    BASE + "/ignore-hosts": [
        "localhost", "127.0.0.0/8", "::1", "10.0.0.0/8", "172.16.0.0/12",
        "192.168.0.0/16", "169.254.0.0/16", "fc00::/7", "fe80::/10", "*.local",
    ],
    BASE + "/use-same-proxy": False,
    HTTP + "/host": "127.0.0.1",
    HTTP + "/port": 7890,
    HTTP + "/enabled": True,
    HTTP + "/use-authentication": False,
    HTTPS + "/host": "127.0.0.1",
    HTTPS + "/port": 7890,
    SOCKS + "/host": "127.0.0.1",
    SOCKS + "/port": 7890,
    BASE + "/mode": "manual",
}


class SystemProxy:
    def __init__(self, *, runner=None, state_dir="/var/lib/mihomo-menu",
                 runtime_dir=None, user_lookup=None,
                 root_uid=0, effective_uid=None, port=7890):
        self._runner = runner or subprocess.run
        self._state_dir = Path(state_dir).absolute()
        self._runtime_dir = Path(runtime_dir or ("/run/user/" + str(USER_UID))).absolute()
        self._user_lookup = user_lookup or pwd.getpwnam
        self._root_uid = root_uid
        self._effective_uid = effective_uid or os.geteuid
        self.configure_port(port)

    def configure_port(self, port):
        if type(port) is not int or not 1 <= port <= 65535:
            raise SystemProxyError("混合代理端口必须是 1–65535 的整数。")
        self._port = port

    def _managed_values(self):
        values = dict(MANAGED)
        for schema in (HTTP, HTTPS, SOCKS):
            values[schema + "/port"] = self._port
        return values

    def _has_recovery(self):
        with self._locked_state() as directory:
            return self._read_snapshot(directory) is not None

    def status(self):
        try:
            self._check_session()
            result = self._summary(self._read_values())
            result['managed'] = self._has_recovery()
            return result
        except SystemProxyError as error:
            # A disconnected GNOME session can still have a recovery record.
            # Do not claim that stopping the core would safely restore it.
            try:
                managed = self._has_recovery()
            except SystemProxyError:
                managed = None
            return {"enabled": False, "available": False, "mode": "unknown",
                    "managed": managed, "message": str(error)}

    def set_enabled(self, enabled):
        if type(enabled) is not bool:
            raise SystemProxyError("系统代理开关参数无效。")
        self._check_session()
        with self._locked_state() as directory:
            before = self._read_values()
            snapshot = self._read_snapshot(directory)
            if not enabled and snapshot is None:
                result = self._summary(before)
                result["message"] = "没有托管的系统代理设置需要恢复。"
                return result
            new_snapshot = enabled and snapshot is None
            if new_snapshot:
                snapshot = dict(before)
                self._write_snapshot(directory, snapshot)
            desired = self._managed_values() if enabled else snapshot
            try:
                self._apply(desired, before)
                after = self._verify(desired)
                if not enabled:
                    self._remove_snapshot(directory)
                return self._summary(after)
            except SystemProxyError:
                # If removing a restored snapshot failed after unlink/fsync,
                # retain a recovery record before rolling the desktop back.
                try:
                    if self._read_snapshot(directory) is None:
                        self._write_snapshot(directory, snapshot)
                except SystemProxyError:
                    raise SystemProxyError("系统代理修改失败，恢复记录无法保存。") from None
                restored = self._rollback(before)
                if restored and new_snapshot:
                    try:
                        self._remove_snapshot(directory)
                    except SystemProxyError:
                        raise SystemProxyError("系统代理修改失败，原设置已恢复，恢复记录清理失败。") from None
                message = ("系统代理修改失败，已恢复原设置。" if restored else
                           "系统代理修改失败，自动恢复未完成；恢复记录已保留。")
                raise SystemProxyError(message) from None

    def _summary(self, values):
        return {"enabled": values == self._managed_values(), "available": True,
                "mode": values[BASE + "/mode"], "port": self._port}

    def _check_parents(self, path):
        try:
            for parent in path.parents:
                details = parent.lstat()
                trusted_owner = details.st_uid in (0, self._root_uid)
                sticky_root = details.st_uid == 0 and details.st_mode & stat.S_ISVTX
                if (not stat.S_ISDIR(details.st_mode) or not trusted_owner or
                        (details.st_mode & 0o022 and not sticky_root)):
                    raise SystemProxyError("系统代理目录不安全。")
        except OSError:
            raise SystemProxyError("系统代理目录不可用。") from None

    def _check_session(self):
        if self._effective_uid() != self._root_uid:
            raise SystemProxyError("修改系统代理需要管理员权限。")
        try:
            user = self._user_lookup(USER)
            if (user.pw_name != USER or user.pw_uid != USER_UID or user.pw_dir != USER_HOME):
                raise SystemProxyError("当前 桌面用户身份不匹配。")
            self._check_parents(self._runtime_dir)
            runtime = self._runtime_dir.lstat()
            bus = (self._runtime_dir / "bus").lstat()
            if (not stat.S_ISDIR(runtime.st_mode) or runtime.st_uid != USER_UID or
                    stat.S_IMODE(runtime.st_mode) != 0o700 or
                    not stat.S_ISSOCK(bus.st_mode) or bus.st_uid != USER_UID):
                raise SystemProxyError("当前 桌面会话不安全或尚未启动。")
        except (OSError, KeyError, AttributeError):
            raise SystemProxyError("当前 桌面会话尚未启动，系统代理不可用。") from None

    def _command(self, operation, name, value=None):
        schema, key = name.rsplit("/", 1)
        if name not in KINDS:
            raise SystemProxyError("系统代理设置项无效。")
        argv = [
            "/usr/sbin/runuser", "-u", USER, "--", "/usr/bin/env", "-i",
            "HOME=" + USER_HOME,
            "XDG_RUNTIME_DIR=" + str(self._runtime_dir),
            "DBUS_SESSION_BUS_ADDRESS=unix:path=" + str(self._runtime_dir / "bus"),
            "PATH=/usr/bin:/bin", "LC_ALL=C.UTF-8", "/usr/bin/gsettings",
            operation, schema, key,
        ]
        if value is not None:
            argv.append(self._format(value))
        try:
            result = self._runner(argv, capture_output=True, text=True, timeout=5,
                                  shell=False,
                                  env={"PATH": "/usr/sbin:/usr/bin:/sbin:/bin", "LC_ALL": "C.UTF-8"})
            if result.returncode != 0 or not isinstance(result.stdout, str):
                raise SystemProxyError("无法访问 当前 的 GNOME 系统代理设置。")
            return result.stdout
        except (OSError, subprocess.SubprocessError, UnicodeError):
            raise SystemProxyError("无法访问 当前 的 GNOME 系统代理设置。") from None

    @staticmethod
    def _valid(name, value):
        if type(value) is not KINDS[name]:
            return False
        if type(value) is str:
            return (len(value) <= 4096 and "\x00" not in value and
                    (name != BASE + "/mode" or value in {"none", "manual", "auto"}))
        if type(value) is int:
            return 0 <= value <= 65535
        if type(value) is list:
            return (len(value) <= 64 and all(type(item) is str and len(item) <= 512 and
                                           "\x00" not in item for item in value))
        return True

    def _parse(self, name, raw):
        if len(raw) > 8192:
            raise SystemProxyError("GNOME 系统代理设置格式无效。")
        raw = raw.strip()
        kind = KINDS[name]
        prefixes = {str: "@s ", list: "@as ", int: "uint32 "}
        if raw.startswith(prefixes.get(kind, "\x00")):
            raw = raw[len(prefixes[kind]):]
        try:
            value = (raw == "true") if kind is bool and raw in {"true", "false"} else ast.literal_eval(raw)
        except (ValueError, SyntaxError, RecursionError):
            raise SystemProxyError("GNOME 系统代理设置格式无效。") from None
        if not self._valid(name, value):
            raise SystemProxyError("GNOME 系统代理设置格式无效。")
        return value

    @staticmethod
    def _format(value):
        if type(value) is bool:
            return "true" if value else "false"
        if type(value) is int:
            return str(value)
        if type(value) is list:
            return "[" + ", ".join(SystemProxy._format(item) for item in value) + "]"
        return "'" + value.replace("\\", "\\\\").replace("'", "\\'").replace("\n", "\\n").replace("\r", "\\r").replace("\t", "\\t") + "'"

    def _read_values(self):
        return {name: self._parse(name, self._command("get", name)) for name in KINDS}

    def _apply(self, desired, previous=None):
        # Mode is last in KINDS, so partial endpoint changes do not activate
        # a previously disabled/automatic proxy before the configuration exists.
        for name in KINDS:
            if previous is None or previous[name] != desired[name]:
                self._command("set", name, desired[name])

    def _verify(self, desired):
        after = self._read_values()
        if after != desired:
            raise SystemProxyError("系统代理设置读回确认失败。")
        return after

    def _rollback(self, before):
        complete = True
        for name in KINDS:
            try:
                self._command("set", name, before[name])
            except SystemProxyError:
                complete = False
        try:
            self._verify(before)
        except SystemProxyError:
            complete = False
        return complete

    @contextmanager
    def _locked_state(self):
        directory = None
        lock = None
        try:
            self._check_parents(self._state_dir)
            try:
                self._state_dir.mkdir(mode=0o700)
            except FileExistsError:
                pass
            directory = os.open(self._state_dir, os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW)
            details = os.fstat(directory)
            if details.st_uid != self._root_uid or stat.S_IMODE(details.st_mode) != 0o700:
                raise SystemProxyError("系统代理恢复目录权限不安全。")
            lock = self._open_file(directory, "system-proxy.lock", os.O_RDWR | os.O_CREAT)
            fcntl.flock(lock, fcntl.LOCK_EX)
        except OSError:
            if lock is not None:
                os.close(lock)
            if directory is not None:
                os.close(directory)
            raise SystemProxyError("系统代理恢复目录不可用。") from None
        except SystemProxyError:
            if lock is not None:
                os.close(lock)
            if directory is not None:
                os.close(directory)
            raise
        try:
            yield directory
        finally:
            os.close(lock)
            os.close(directory)

    def _open_file(self, directory, filename, flags):
        descriptor = os.open(filename, flags | os.O_NOFOLLOW | os.O_NONBLOCK,
                             0o600, dir_fd=directory)
        details = os.fstat(descriptor)
        if (not stat.S_ISREG(details.st_mode) or details.st_uid != self._root_uid or
                stat.S_IMODE(details.st_mode) != 0o600 or details.st_nlink != 1 or
                details.st_size > MAX_STATE_BYTES):
            os.close(descriptor)
            raise SystemProxyError("系统代理恢复记录权限或格式不安全。")
        return descriptor

    def _read_snapshot(self, directory):
        try:
            descriptor = self._open_file(directory, STATE_FILE, os.O_RDONLY)
        except FileNotFoundError:
            return None
        except OSError:
            raise SystemProxyError("系统代理恢复记录不可用。") from None
        try:
            with os.fdopen(descriptor, "rb") as source:
                content = source.read(MAX_STATE_BYTES + 1)
            if len(content) > MAX_STATE_BYTES:
                raise SystemProxyError("系统代理恢复记录过大。")
            record = json.loads(content)
            if (type(record) is not dict or set(record) != {"version", "user", "uid", "original"} or
                    type(record["version"]) is not int or record["version"] != 1 or
                    record["user"] != USER or type(record["uid"]) is not int or record["uid"] != USER_UID):
                raise ValueError()
            original = record["original"]
            if (type(original) is not dict or set(original) != set(KINDS) or
                    not all(self._valid(name, value) for name, value in original.items())):
                raise ValueError()
            return original
        except (OSError, ValueError, UnicodeError, RecursionError):
            raise SystemProxyError("系统代理恢复记录格式无效。") from None

    def _write_snapshot(self, directory, original):
        record = {"version": 1, "user": USER, "uid": USER_UID, "original": original}
        content = json.dumps(record, ensure_ascii=False, sort_keys=True).encode("utf-8")
        temporary = ".system-proxy-" + uuid.uuid4().hex + ".tmp"
        try:
            descriptor = self._open_file(directory, temporary, os.O_WRONLY | os.O_CREAT | os.O_EXCL)
            with os.fdopen(descriptor, "wb") as target:
                target.write(content)
                target.flush()
                os.fsync(target.fileno())
            os.replace(temporary, STATE_FILE, src_dir_fd=directory, dst_dir_fd=directory)
            os.fsync(directory)
        except OSError:
            raise SystemProxyError("无法保存系统代理恢复记录。") from None
        finally:
            try:
                os.unlink(temporary, dir_fd=directory)
            except FileNotFoundError:
                pass
            except OSError:
                raise SystemProxyError("无法清理系统代理临时恢复记录。") from None

    def _remove_snapshot(self, directory):
        try:
            descriptor = self._open_file(directory, STATE_FILE, os.O_RDONLY)
            os.close(descriptor)
            os.unlink(STATE_FILE, dir_fd=directory)
            os.fsync(directory)
        except OSError:
            raise SystemProxyError("无法清理系统代理恢复记录。") from None
