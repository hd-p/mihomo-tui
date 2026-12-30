"""Private local storage and display-safe errors shared by Mihomo TUI modules."""
from contextlib import contextmanager
import fcntl
import os
import pwd
from pathlib import Path
import re
import stat
import tempfile


class SafeError(Exception):
    """Only deliberately public messages belong in this exception."""


def desktop_user():
    """Resolve the caller or configured desktop account without fixed names."""
    name = os.environ.get('MIHOMO_DESKTOP_USER') or os.environ.get('SUDO_USER')
    try:
        if name and (name.startswith('-') or any(c.isspace() or c in '/\x00' for c in name)):
            raise SafeError('桌面用户无效。')
        return pwd.getpwnam(name) if name else pwd.getpwuid(os.getuid())
    except KeyError:
        raise SafeError('无法确定桌面用户。') from None


def subscription_path():
    path = os.environ.get('MIHOMO_SUBSCRIPTION_FILE')
    if path and Path(path).is_absolute():
        return Path(path)
    return Path(desktop_user().pw_dir) / 'mihomo' / 'subscription-url.txt'


_ESCAPE = re.compile(r"\x1b(?:\[[0-?]*[ -/]*[@-~]|\][^\x07\x1b]*(?:\x07|\x1b\\)|.)")


def sanitize(value):
    text = _ESCAPE.sub("", str(value))
    return "".join(c for c in text if c.isprintable())[:4096]


def redact(value):
    text = sanitize(value)
    text = re.sub(r'-----BEGIN[^-]*PRIVATE KEY-----.*?-----END[^-]*PRIVATE KEY-----',
                  '[私钥已隐藏]', text, flags=re.I)
    text = re.sub(r"(?i)(authorization\s*:\s*(?:bearer\s+)?)[^\s,;]+", r"\1[已隐藏]", text)
    key = r'(?:secret|password|passwd|token|api[_-]?key|uuid|private[_-]?key|pre[_-]?shared[_-]?key|client[_-]?(?:id|key))'
    text = re.sub(r'''(?i)(["']?''' + key + r'''["']?\s*[:=]\s*)(?:"(?:\\.|[^"\\])*"|'(?:\\.|[^'\\])*'|[^\s,;&]+)''',
                  r'\1[已隐藏]', text)
    text = re.sub(r"(?i)(https?://)[^/\s@]+@", r"\1[已隐藏]@", text)
    text = re.sub(r"(?i)([?&](?:token|key|secret|password|auth|access_token)=)[^&\s]+", r"\1[已隐藏]", text)
    return text


def ensure_private_dir(path, expected_uid=None):
    path = Path(path)
    owner = os.geteuid() if expected_uid is None else expected_uid
    path.mkdir(parents=True, exist_ok=True, mode=0o700)
    info = path.lstat()
    if not stat.S_ISDIR(info.st_mode) or info.st_uid != owner or info.st_mode & 0o077:
        raise SafeError("本地状态目录必须是私有的普通目录。")
    return path


def secure_read(path, max_bytes=2*1024*1024, expected_uid=None, private=False):
    fd = None
    try:
        fd = os.open(Path(path), os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK)
        info = os.fstat(fd)
        if (not stat.S_ISREG(info.st_mode) or expected_uid is not None and info.st_uid != expected_uid
                or info.st_mode & (0o077 if private else 0o022) or info.st_size > max_bytes):
            raise SafeError("本地文件类型、所有者或权限不符合要求。")
        with os.fdopen(fd, "rb") as stream:
            fd = None
            data = stream.read(max_bytes+1)
        if len(data) > max_bytes:
            raise SafeError("本地文件超过大小限制。")
        return data
    except SafeError:
        raise
    except OSError:
        raise SafeError("无法安全读取本地文件。") from None
    finally:
        if fd is not None:
            os.close(fd)


def atomic_write(path, data, mode=0o600, uid=None, gid=None):
    path = Path(path)
    if isinstance(data, str):
        data = data.encode("utf-8")
    fd, name = tempfile.mkstemp(prefix=".mihomo-tui-", dir=path.parent)
    temporary = Path(name)
    try:
        with os.fdopen(fd, "wb") as stream:
            os.fchmod(stream.fileno(), mode)
            if uid is not None or gid is not None:
                os.fchown(stream.fileno(), -1 if uid is None else uid, -1 if gid is None else gid)
            stream.write(data)
            stream.flush()
            os.fsync(stream.fileno())
        os.replace(temporary, path)
        directory = os.open(path.parent, os.O_RDONLY | os.O_DIRECTORY)
        try:
            os.fsync(directory)
        finally:
            os.close(directory)
    finally:
        temporary.unlink(missing_ok=True)


@contextmanager
def file_lock(path, expected_uid=None, blocking=False):
    owner = os.geteuid() if expected_uid is None else expected_uid
    fd = os.open(path, os.O_CREAT | os.O_RDWR | os.O_NOFOLLOW, 0o600)
    try:
        info = os.fstat(fd)
        if not stat.S_ISREG(info.st_mode) or info.st_uid != owner or info.st_mode & 0o077:
            raise SafeError("本地操作锁不符合要求。")
        try:
            fcntl.flock(fd, fcntl.LOCK_EX | (0 if blocking else fcntl.LOCK_NB))
        except BlockingIOError:
            raise SafeError("其他设置正在进行，请稍后重试。") from None
        yield
    finally:
        os.close(fd)
