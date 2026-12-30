#!/usr/bin/python3
"""Apply a local subscription without printing its URL or credentials."""

import fcntl
import json
import os
from pathlib import Path
import pwd
import re
import signal
import stat
import subprocess
import sys
import tempfile
import time
import urllib.parse
import urllib.request


from mihomo_common import desktop_user, subscription_path

SUBSCRIPTION_FILE = subscription_path()
CONFIG_FILE = Path("/etc/mihomo/config.yaml")
SECRET_FILE = Path("/etc/mihomo/controller.secret")
STATE_DIR = Path("/var/lib/mihomo")
PROVIDER_FILE = STATE_DIR / "providers/subscription.yaml"
CORE = "/usr/local/bin/mihomo"
SERVICE = "mihomo.service"
MAX_URL_BYTES = 16 * 1024
MAX_SUBSCRIPTION_BYTES = 10 * 1024 * 1024
API_BASE = "http://127.0.0.1:9090"
LOCK_FILE = Path("/run/lock/mihomo-apply-subscription.lock")


class SafeError(Exception):
    """An error whose text is safe to show to the user."""


def read_private_file(path, owner, limit, forbidden_mode=0o077):
    try:
        descriptor = os.open(path, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK)
        with os.fdopen(descriptor, "rb") as stream:
            info = os.fstat(stream.fileno())
            if not stat.S_ISREG(info.st_mode) or info.st_uid != owner:
                raise SafeError("私有文件必须是指定用户所有的普通文件，不能使用链接。")
            if info.st_mode & forbidden_mode or info.st_size > limit:
                raise SafeError("私有文件权限或大小不符合要求。")
            data = stream.read(limit + 1)
        if len(data) > limit:
            raise SafeError("私有文件超过大小限制。")
        return data.decode("utf-8")
    except SafeError:
        raise
    except (OSError, UnicodeError):
        raise SafeError("无法安全读取私有文件；请检查文件、权限和编码。") from None


def validate_https(value):
    if not value or any(ord(char) <= 32 or ord(char) == 127 for char in value):
        raise SafeError("订阅链接必须是单行 HTTPS 地址。")
    try:
        parsed = urllib.parse.urlsplit(value)
        if (parsed.scheme.lower() != "https" or not parsed.hostname
                or parsed.username is not None or parsed.password is not None
                or parsed.fragment):
            raise ValueError
        parsed.port
    except ValueError:
        raise SafeError("仅支持有效的 HTTPS 订阅地址，不接受明文、文件或用户名密码地址。") from None
    return value


def parse_subscription_url(value):
    value = value.strip()
    if any(ord(char) < 32 or ord(char) == 127 for char in value):
        raise SafeError("订阅链接必须只占一行。")
    try:
        parsed = urllib.parse.urlsplit(value)
        if parsed.scheme.lower() in {"clash", "clashmeta", "flclash"}:
            if parsed.netloc != "install-config" or parsed.path not in {"", "/"}:
                raise ValueError
            entries = urllib.parse.parse_qs(parsed.query, strict_parsing=True)
            candidates = entries.get("url", [])
            if len(candidates) != 1:
                raise ValueError
            value = candidates[0]
    except ValueError:
        raise SafeError("订阅安装链接格式无效或包含多个地址。") from None
    return validate_https(value)


class HttpsOnlyRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, request, response, code, message, headers, new_url):
        validate_https(new_url)
        return super().redirect_request(request, response, code, message, headers, new_url)


def download_subscription(url):
    opener = urllib.request.build_opener(urllib.request.ProxyHandler({}), HttpsOnlyRedirect())
    request = urllib.request.Request(url, headers={"User-Agent": "mihomo"})
    try:
        with opener.open(request, timeout=15) as response:
            validate_https(response.geturl())
            content = response.read(MAX_SUBSCRIPTION_BYTES + 1)
    except SafeError:
        raise
    except Exception:
        raise SafeError("订阅下载失败；请检查链接有效期、网络和 HTTPS 证书。") from None
    if len(content) > MAX_SUBSCRIPTION_BYTES or not content.strip():
        raise SafeError("订阅为空或超过 10 MiB，现有配置保持不变。")
    return content


def build_config(secret, previous=None):
    config = """mixed-port: 7890
allow-lan: false
bind-address: 127.0.0.1
mode: rule
log-level: warning
external-controller: 127.0.0.1:9090
secret: %s
profile:
  store-selected: true
proxy-providers:
  subscription:
    type: file
    path: providers/subscription.yaml
    health-check:
      enable: false
proxy-groups:
  - name: PROXY
    type: select
    proxies: [REJECT]
    use: [subscription]
rules:
  - MATCH,PROXY
""" % json.dumps(secret, ensure_ascii=False)
    if previous:
        try:
            import yaml
            old = yaml.safe_load(previous)
            if not isinstance(old, dict):
                raise ValueError
            preserved = {}
            for key in ("tun", "dns"):
                if key in old:
                    if not isinstance(old[key], dict):
                        raise ValueError
                    preserved[key] = old[key]
            if preserved:
                config += yaml.safe_dump(preserved, allow_unicode=True, sort_keys=False)
        except Exception:
            raise SafeError("之前的 TUN 或 DNS 配置格式无效，未更新订阅。") from None
    return config


def snapshot(path, limit):
    try:
        descriptor = os.open(path, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK)
    except FileNotFoundError:
        return None
    with os.fdopen(descriptor, "rb") as stream:
        info = os.fstat(stream.fileno())
        if not stat.S_ISREG(info.st_mode) or info.st_size > limit:
            raise SafeError("现有配置文件不符合安全要求，未进行替换。")
        data = stream.read(limit + 1)
        if len(data) > limit:
            raise SafeError("现有配置文件过大，未进行替换。")
        return data, stat.S_IMODE(info.st_mode), info.st_uid, info.st_gid


def write_temporary(directory, data, mode, uid, gid):
    descriptor, filename = tempfile.mkstemp(prefix=".mihomo-subscription-", dir=directory)
    path = Path(filename)
    try:
        with os.fdopen(descriptor, "wb") as stream:
            os.fchmod(stream.fileno(), mode)
            os.fchown(stream.fileno(), uid, gid)
            stream.write(data)
            stream.flush()
            os.fsync(stream.fileno())
        return path
    except Exception:
        path.unlink(missing_ok=True)
        raise


def open_provider_directory(uid, gid):
    """Anchor writes to real directories even if the service user renames them."""
    state_fd = None
    provider_fd = None
    try:
        state_fd = os.open(STATE_DIR, os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW)
        try:
            os.mkdir("providers", mode=0o700, dir_fd=state_fd)
        except FileExistsError:
            pass
        provider_fd = os.open("providers", os.O_RDONLY | os.O_DIRECTORY | os.O_NOFOLLOW,
                              dir_fd=state_fd)
        os.fchown(provider_fd, uid, gid)
        os.fchmod(provider_fd, 0o700)
        return provider_fd
    except OSError:
        if provider_fd is not None:
            os.close(provider_fd)
        raise SafeError("服务状态目录必须是真实目录，不能使用符号链接。") from None
    finally:
        if state_fd is not None:
            os.close(state_fd)


def restore(path, old):
    if old is None:
        path.unlink(missing_ok=True)
        return
    data, mode, uid, gid = old
    temporary = write_temporary(path.parent, data, mode, uid, gid)
    try:
        os.replace(temporary, path)
    finally:
        temporary.unlink(missing_ok=True)


def run_quiet(command, timeout=30):
    try:
        result = subprocess.run(command, stdout=subprocess.PIPE, stderr=subprocess.STDOUT,
                                timeout=timeout, check=False)
        return result.returncode == 0
    except (OSError, subprocess.TimeoutExpired):
        return False


def controller(secret, path, method="GET", payload=None, timeout=1):
    data = None if payload is None else json.dumps(payload).encode("utf-8")
    request = urllib.request.Request(API_BASE + path, data=data, method=method,
                                    headers={"Authorization": "Bearer " + secret,
                                             "Content-Type": "application/json"})
    opener = urllib.request.build_opener(urllib.request.ProxyHandler({}))
    with opener.open(request, timeout=timeout) as response:
        content = response.read(MAX_SUBSCRIPTION_BYTES + 1)
    if len(content) > MAX_SUBSCRIPTION_BYTES:
        raise SafeError("本地控制器响应超过大小限制。")
    return json.loads(content) if content else {}


def is_metadata_name(name):
    return bool(re.search(r"^(?:剩余流量|距离下次重置|套餐到期|建议[：:]|[放防]丢失官网\d*|(?:流量|到期|订阅|官网|客服)[：:]|(?:traffic|expire(?:s|d)?|expiry|quota|reset|website|account|remaining)(?:\s*[:：]|\s+(?:\d|left\b|remaining\b)))", name.strip(), re.I)) or bool(re.search(r"https?://", name, re.I))


def provider_nodes(payload):
    if not isinstance(payload, dict) or not isinstance(payload.get("proxies"), list):
        return []
    excluded = {"REJECT", "REJECT-DROP", "DIRECT", "COMPATIBLE", "PASS"}
    names = []
    for proxy in payload["proxies"]:
        name = proxy.get("name") if isinstance(proxy, dict) else None
        proxy_type = proxy.get("type", "") if isinstance(proxy, dict) else ""
        normalized_type = str(proxy_type).lower().replace("-", "").replace("_", "")
        if (isinstance(name, str) and name and name not in excluded
                and normalized_type not in {"direct", "reject", "rejectdrop", "compatible", "pass"}
                and not is_metadata_name(name)):
            names.append(name)
    return names


def wait_and_select(secret):
    deadline = time.monotonic() + 20
    provider_path = "/providers/proxies/" + urllib.parse.quote("subscription", safe="")
    group_path = "/proxies/" + urllib.parse.quote("PROXY", safe="")
    def remaining_timeout():
        remaining = deadline - time.monotonic()
        if remaining <= 0:
            raise SafeError("本地节点检查已超时。")
        return min(1, remaining)
    while time.monotonic() < deadline:
        try:
            names = provider_nodes(controller(secret, provider_path,
                                              timeout=remaining_timeout()))
            if names:
                controller(secret, group_path, method="PUT", payload={"name": names[0]},
                           timeout=remaining_timeout())
                selected = controller(secret, group_path, timeout=remaining_timeout())
                if isinstance(selected, dict) and selected.get("now") == names[0]:
                    return len(names)
        except Exception:
            pass
        time.sleep(min(0.25, max(0, deadline - time.monotonic())))
    raise SafeError("订阅未产生可用节点或本地选择失败，正在恢复之前的状态。")


def old_selection(secret):
    try:
        response = controller(secret, "/proxies/PROXY")
        name = response.get("now") if isinstance(response, dict) else None
        return name if isinstance(name, str) and name else None
    except Exception:
        return None


def restore_selection(secret, name):
    if name is None:
        return
    deadline = time.monotonic() + 5
    while time.monotonic() < deadline:
        try:
            controller(secret, "/proxies/PROXY", method="PUT", payload={"name": name})
            response = controller(secret, "/proxies/PROXY")
            if isinstance(response, dict) and response.get("now") == name:
                return
        except Exception:
            pass
        time.sleep(0.2)
    raise SafeError("之前的节点选择未能恢复。")


def apply_subscription():
    if os.geteuid() != 0:
        raise SafeError("此工具需要由安装好的命令通过 sudo 运行。")
    os.umask(0o077)
    url = parse_subscription_url(read_private_file(SUBSCRIPTION_FILE, desktop_user().pw_uid, MAX_URL_BYTES))
    secret = read_private_file(SECRET_FILE, 0, MAX_URL_BYTES, forbidden_mode=0o027).strip()
    if not secret or any(ord(char) < 32 or ord(char) == 127 for char in secret):
        raise SafeError("本地控制器密钥格式无效，未修改配置。")
    service_user = pwd.getpwnam("mihomo")
    content = download_subscription(url)
    provider_fd = open_provider_directory(service_user.pw_uid, service_user.pw_gid)
    anchored_provider = Path("/proc/self/fd/%d/subscription.yaml" % provider_fd)
    temporary_provider = None
    temporary_config = None
    changed = False
    try:
        previous_config = snapshot(CONFIG_FILE, MAX_SUBSCRIPTION_BYTES)
        previous_provider = snapshot(anchored_provider, MAX_SUBSCRIPTION_BYTES)
        previous_selection = old_selection(secret)
        temporary_provider = write_temporary(anchored_provider.parent, content, 0o600,
                                             service_user.pw_uid, service_user.pw_gid)
        temporary_config = write_temporary(CONFIG_FILE.parent, build_config(
            secret, previous_config[0] if previous_config else None).encode("utf-8"),
                                           0o640, 0, service_user.pw_gid)
        if not run_quiet([CORE, "-t", "-d", str(STATE_DIR), "-f", str(temporary_config)]):
            raise SafeError("配置校验失败，之前的配置保持不变。")
        changed = True
        os.replace(temporary_provider, anchored_provider)
        os.replace(temporary_config, CONFIG_FILE)
        if not run_quiet(["systemctl", "restart", SERVICE]):
            raise SafeError("服务重启失败，正在恢复之前的状态。")
        count = wait_and_select(secret)
        print("订阅已应用，共 %d 个节点，已选择第一个节点。" % count)
        print("尚未验证外网连接；此工具没有修改 Docker 代理设置。")
    except BaseException:
        if changed:
            old_sigint = signal.signal(signal.SIGINT, signal.SIG_IGN)
            old_sigterm = signal.signal(signal.SIGTERM, signal.SIG_IGN)
            try:
                restore(anchored_provider, previous_provider)
                restore(CONFIG_FILE, previous_config)
                if not run_quiet(["systemctl", "restart", SERVICE]):
                    raise RuntimeError
                restore_selection(secret, previous_selection)
            except Exception:
                raise SafeError("应用失败且恢复未完成，请让管理员检查 mihomo 服务；未修改 Docker。") from None
            finally:
                signal.signal(signal.SIGINT, old_sigint)
                signal.signal(signal.SIGTERM, old_sigterm)
        raise
    finally:
        if temporary_provider is not None:
            temporary_provider.unlink(missing_ok=True)
        if temporary_config is not None:
            temporary_config.unlink(missing_ok=True)
        os.close(provider_fd)


def main():
    lock_fd = None
    try:
        if os.geteuid() != 0:
            raise SafeError("此工具需要由安装好的命令通过 sudo 运行。")
        lock_fd = os.open(LOCK_FILE, os.O_CREAT | os.O_RDWR | os.O_NOFOLLOW, 0o600)
        lock_info = os.fstat(lock_fd)
        if (not stat.S_ISREG(lock_info.st_mode) or lock_info.st_uid != 0
                or stat.S_IMODE(lock_info.st_mode) & 0o077):
            raise SafeError("应用锁文件不符合安全要求。")
        try:
            fcntl.flock(lock_fd, fcntl.LOCK_EX | fcntl.LOCK_NB)
        except BlockingIOError:
            raise SafeError("另一个订阅设置正在进行，请稍后重试。") from None
        def cancelled(signum, frame):
            raise KeyboardInterrupt
        signal.signal(signal.SIGTERM, cancelled)
        apply_subscription()
    except SafeError as error:
        print("错误：" + str(error), file=sys.stderr)
        return 1
    except KeyboardInterrupt:
        print("操作已取消，已尝试恢复之前的配置；Docker 设置未修改。", file=sys.stderr)
        return 130
    except Exception:
        print("错误：订阅未能应用；请检查服务和文件权限，现有 Docker 设置未修改。",
              file=sys.stderr)
        return 1
    finally:
        if lock_fd is not None:
            os.close(lock_fd)
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
