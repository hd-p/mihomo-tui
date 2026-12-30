"""Root-managed TUN transactions with an independent timed rollback."""

from contextlib import contextmanager
import copy
import fcntl
import json
import math
import os
from pathlib import Path
import signal
import stat
import subprocess
import sys
import tempfile
import time
import yaml


DEFAULT_PATHS = {
    "config": Path("/etc/mihomo/config.yaml"),
    "state_dir": Path("/var/lib/mihomo-menu/tun"),
    "dropin": Path("/etc/systemd/system/mihomo.service.d/30-mihomo-menu-tun.conf"),
    "device": Path("/dev/net/tun"), "interface_dir": Path("/sys/class/net"),
    "core": Path("/usr/local/bin/mihomo"),
    "rollback_script": Path("/usr/local/libexec/mihomo-tun-rollback"),
    "lock": Path("/run/lock/mihomo-apply-subscription.lock"),
}
SERVICE = "mihomo.service"
TIMER = "mihomo-tun-rollback.timer"
EXCLUDED_ROUTES = ["10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16", "127.0.0.0/8",
                   "169.254.0.0/16", "::1/128", "fc00::/7", "fe80::/10"]
DEFAULT_DNS = {"enable": True, "listen": "127.0.0.1:1053", "ipv6": False,
               "enhanced-mode": "redir-host", "default-nameserver": ["223.5.5.5", "119.29.29.29"],
               "nameserver": ["https://dns.alidns.com/dns-query", "https://doh.pub/dns-query"],
               "proxy-server-nameserver": ["https://dns.alidns.com/dns-query", "https://doh.pub/dns-query"]}
DROPIN = ("[Service]\nCapabilityBoundingSet=\n"
          "CapabilityBoundingSet=CAP_NET_ADMIN CAP_NET_RAW\nAmbientCapabilities=\n"
          "AmbientCapabilities=CAP_NET_ADMIN CAP_NET_RAW\nRestrictAddressFamilies=\n"
          "RestrictAddressFamilies=AF_INET AF_INET6 AF_UNIX AF_NETLINK\n").encode()
MAX_CONFIG = 4 * 1024 * 1024


class SafeError(Exception):
    """All public errors are safe for a TUI to display."""


def run_quiet(command, timeout=30):
    try:
        result = subprocess.run(command, stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL,
                                timeout=timeout, check=False)
        return result.returncode == 0
    except (OSError, subprocess.TimeoutExpired):
        return False


@contextmanager
def ignore_cancellation():
    old = {}
    try:
        for number in (signal.SIGINT, signal.SIGTERM):
            try:
                old[number] = signal.signal(number, signal.SIG_IGN)
            except ValueError:
                pass
        yield
    finally:
        for number, handler in old.items():
            signal.signal(number, handler)


class TunManager:
    def __init__(self, api, *, runner=None, clock=time.time, sleep=time.sleep, paths=None,
                 expected_uid=0, expected_gid=0, rollback_seconds=90, ready_timeout=15):
        self.api = api; self.runner = runner or run_quiet; self.clock = clock; self.sleep = sleep
        self.paths = {key: Path(value) for key, value in DEFAULT_PATHS.items()}
        if paths:
            self.paths.update({key: Path(value) for key, value in paths.items()})
        self.expected_uid = expected_uid; self.expected_gid = expected_gid
        self.rollback_seconds = rollback_seconds; self.ready_timeout = ready_timeout

    def _root(self):
        if os.geteuid() != self.expected_uid:
            raise SafeError("TUN 设置需要通过管理员菜单执行。")

    def _run(self, command, timeout=30):
        try:
            result = self.runner(command, timeout=timeout)
            return result if isinstance(result, bool) else result.returncode == 0
        except Exception:
            return False

    @contextmanager
    def _lock(self):
        self._root()
        fd = None
        try:
            fd = os.open(self.paths["lock"], os.O_CREAT | os.O_RDWR | os.O_NOFOLLOW, 0o600)
            info = os.fstat(fd)
            if not stat.S_ISREG(info.st_mode) or info.st_uid != self.expected_uid or info.st_mode & 0o077:
                raise SafeError("操作锁不符合安全要求。")
            try:
                fcntl.flock(fd, fcntl.LOCK_EX | fcntl.LOCK_NB)
            except BlockingIOError:
                raise SafeError("其他设置正在进行，请稍后重试。") from None
            yield
        except OSError:
            raise SafeError("无法取得本地操作锁。") from None
        finally:
            if fd is not None:
                os.close(fd)

    def _read(self, path, *, optional=False, private=False):
        try:
            fd = os.open(path, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK)
        except FileNotFoundError:
            if optional:
                return None
            raise SafeError("必要的本地配置或恢复文件不存在。") from None
        except OSError:
            raise SafeError("本地文件不能是链接或不可读取的文件。") from None
        with os.fdopen(fd, "rb") as stream:
            info = os.fstat(stream.fileno())
            forbidden = 0o077 if private else 0o022
            if (not stat.S_ISREG(info.st_mode) or info.st_uid != self.expected_uid
                    or info.st_mode & forbidden or info.st_size > MAX_CONFIG):
                raise SafeError("本地配置或恢复文件权限不符合要求。")
            data = stream.read(MAX_CONFIG + 1)
        if len(data) > MAX_CONFIG:
            raise SafeError("本地配置超过大小限制。")
        return {"data": data, "uid": info.st_uid, "gid": info.st_gid,
                "mode": stat.S_IMODE(info.st_mode)}

    def _atomic(self, path, data, metadata=None):
        metadata = metadata or {"uid": self.expected_uid, "gid": self.expected_gid, "mode": 0o600}
        fd, name = tempfile.mkstemp(prefix=".mihomo-tun-", dir=path.parent)
        temporary = Path(name)
        try:
            with os.fdopen(fd, "wb") as stream:
                os.fchown(stream.fileno(), metadata["uid"], metadata["gid"])
                os.fchmod(stream.fileno(), metadata["mode"])
                stream.write(data); stream.flush(); os.fsync(stream.fileno())
            os.replace(temporary, path)
        finally:
            temporary.unlink(missing_ok=True)

    def _state_path(self, name):
        return self.paths["state_dir"] / name

    def _state(self, name="pending.json"):
        snapshot = self._read(self._state_path(name), optional=True, private=True)
        if snapshot is None:
            return None
        try:
            state = json.loads(snapshot["data"])
            if (not isinstance(state, dict) or state.get("version") != 1
                    or not isinstance(state.get("expires"), (int, float))):
                raise ValueError
            return state
        except Exception:
            raise SafeError("恢复状态格式无效，请检查本地 TUN 状态。") from None

    def _ensure_state(self):
        for directory in (self.paths["state_dir"].parent, self.paths["state_dir"]):
            directory.mkdir(mode=0o700, parents=True, exist_ok=True)
            info = directory.lstat()
            if not stat.S_ISDIR(info.st_mode) or info.st_uid != self.expected_uid or info.st_mode & 0o077:
                raise SafeError("TUN 恢复目录必须是管理员私有的真实目录。")

    def _document(self, snapshot):
        try:
            document = yaml.safe_load(snapshot["data"])
            if not isinstance(document, dict):
                raise ValueError
            for key in ("tun", "dns"):
                if key in document and document[key] is not None and not isinstance(document[key], dict):
                    raise ValueError
            return document
        except Exception:
            raise SafeError("本地 YAML 配置格式无效，未修改网络设置。") from None

    def _enabled(self):
        interface = (self.paths["interface_dir"] / "mihomo-tun").exists()
        if self.api is not None:
            try:
                response = self.api.request("GET", "/configs", timeout=1)
                return bool(response.get("tun", {}).get("enable", False)) and interface
            except Exception:
                pass
        try:
            document = self._document(self._read(self.paths["config"]))
            return bool((document.get("tun") or {}).get("enable", False)) and interface
        except SafeError:
            return False

    def status(self):
        try:
            state = self._state()
            available = (os.geteuid() == self.expected_uid and self.paths["device"].exists()
                         and self.paths["core"].is_file() and self.paths["rollback_script"].is_file())
            return {"enabled": self._enabled(), "pending": state is not None,
                    "remaining": max(0, math.ceil(state["expires"] - self.clock())) if state else 0,
                    "available": bool(available)}
        except SafeError:
            raise
        except Exception:
            raise SafeError("无法读取本地 TUN 状态。") from None

    def _dropin_write(self, snapshot):
        path = self.paths["dropin"]
        current = self._read(path, optional=True)
        if snapshot is None:
            if current is None:
                return False
            path.unlink(); return True
        if current is not None and current["data"] == snapshot["data"] and all(
                current[key] == snapshot[key] for key in ("uid", "gid", "mode")):
            return False
        path.parent.mkdir(mode=0o755, parents=True, exist_ok=True)
        info = path.parent.lstat()
        if not stat.S_ISDIR(info.st_mode) or info.st_uid != self.expected_uid or info.st_mode & 0o022:
            raise SafeError("服务配置目录不符合安全要求。")
        self._atomic(path, snapshot["data"], snapshot)
        return True

    def prepare(self):
        try:
            return self._prepare()
        except SafeError:
            raise
        except Exception:
            raise SafeError("服务权限准备失败，自动恢复保护仍待检查。") from None

    def _prepare(self):
        self._root()
        state = self._state()
        if state is None:
            return self.status()
        if self.clock() >= state["expires"]:
            raise SafeError("TUN 恢复窗口已过期，不能重新准备权限。")
        changed = self._dropin_write({"data": DROPIN, "uid": self.expected_uid,
                                     "gid": self.expected_gid, "mode": 0o755})
        if changed and not self._run(["systemctl", "daemon-reload"], timeout=10):
            raise SafeError("无法重新加载服务权限设置。")
        return self.status()

    def _validate(self, data, metadata):
        fd, name = tempfile.mkstemp(prefix=".mihomo-tun-check-", dir=self.paths["config"].parent)
        temporary = Path(name)
        try:
            with os.fdopen(fd, "wb") as stream:
                os.fchown(stream.fileno(), metadata["uid"], metadata["gid"])
                os.fchmod(stream.fileno(), metadata["mode"])
                stream.write(data)
            if not self._run([str(self.paths["core"]), "-t", "-d", "/var/lib/mihomo", "-f", str(temporary)]):
                raise SafeError("TUN 候选配置校验失败，网络设置未应用。")
        finally:
            temporary.unlink(missing_ok=True)

    def _wait_ready(self, enabled):
        deadline = self.clock() + self.ready_timeout
        while self.clock() < deadline:
            interface = (self.paths["interface_dir"] / "mihomo-tun").exists()
            try:
                if self.api is None:
                    reported = bool((self._document(self._read(self.paths["config"])).get("tun") or {}).get("enable", False))
                else:
                    try:
                        response = self.api.request("GET", "/configs", timeout=1)
                        reported = bool(response.get("tun", {}).get("enable", False))
                    except Exception:
                        document = self._document(self._read(self.paths["config"]))
                        reported = bool((document.get("tun") or {}).get("enable", False))
                if reported == enabled and interface == enabled:
                    return
            except Exception:
                pass
            self.sleep(min(0.2, max(0, deadline - self.clock())))
        raise SafeError("TUN 服务或虚拟网卡未能达到预期状态。")

    def _cancel_timer(self):
        return self._run(["systemctl", "stop", TIMER], timeout=10)

    def _clear_state(self):
        for name in ("pending.json", "confirmed.json", "original-config.yaml", "original-dropin"):
            self._state_path(name).unlink(missing_ok=True)

    def _restore_dropin(self, state):
        metadata = state["dropin"]
        snapshot = self._read(self._state_path("original-dropin"), private=True) if metadata else None
        if snapshot is not None:
            snapshot.update(metadata)
        return self._dropin_write(snapshot)

    def _rollback_pending(self, state):
        original = self._read(self._state_path("original-config.yaml"), private=True)
        self._atomic(self.paths["config"], original["data"], state["config"])
        changed = self._restore_dropin(state)
        if changed and not self._run(["systemctl", "daemon-reload"], timeout=10):
            raise SafeError("恢复服务权限失败，自动恢复任务将继续重试。")
        if not self._run(["systemctl", "restart", SERVICE]):
            raise SafeError("恢复服务启动失败，自动恢复任务将继续重试。")
        self._wait_ready(False)
        self._clear_state(); self._cancel_timer()
        return self.status()

    def _enable(self):
        current_status = self.status()
        if current_status["pending"]:
            return current_status
        if current_status["enabled"]:
            return current_status
        if not current_status["available"]:
            raise SafeError("本机 TUN 设备或恢复工具尚未准备好。")
        original = self._read(self.paths["config"])
        document = self._document(original)
        if bool((document.get("tun") or {}).get("enable", False)):
            raise SafeError("现有 TUN 配置与实际网卡不一致，请先关闭或检查服务。")
        previous_dropin = self._read(self.paths["dropin"], optional=True)
        candidate = copy.deepcopy(document)
        tun = candidate.setdefault("tun", {}) or {}; candidate["tun"] = tun
        previous_excluded = tun.get("route-exclude-address", []) or []
        if not isinstance(previous_excluded, list) or any(not isinstance(item, str) for item in previous_excluded):
            raise SafeError("原有 TUN 排除网段格式无效。")
        tun.update({"enable": True, "stack": "system", "device": "mihomo-tun", "auto-route": True,
                    "auto-detect-interface": True, "strict-route": False,
                    "route-exclude-address": list(dict.fromkeys(previous_excluded + EXCLUDED_ROUTES))})
        added_dns = candidate.get("dns") is None
        if added_dns:
            candidate["dns"] = copy.deepcopy(DEFAULT_DNS)
        if candidate["dns"].get("enable", False):
            tun["dns-hijack"] = ["any:53", "tcp://any:53"]
        self._ensure_state()
        self._atomic(self._state_path("original-config.yaml"), original["data"])
        if previous_dropin is not None:
            self._atomic(self._state_path("original-dropin"), previous_dropin["data"])
        state = {"version": 1, "expires": self.clock() + self.rollback_seconds,
                 "config": {key: original[key] for key in ("uid", "gid", "mode")},
                 "dropin": {key: previous_dropin[key] for key in ("uid", "gid", "mode")} if previous_dropin else None,
                 "added_dns": added_dns}
        self._atomic(self._state_path("pending.json"), json.dumps(state).encode())
        changed = False
        try:
            command = ["systemd-run", "--quiet", "--collect", "--unit=mihomo-tun-rollback", "--uid=root",
                       "--on-active=%ss" % self.rollback_seconds, "--timer-property=AccuracySec=1s",
                       "--property=Restart=on-failure", "--property=RestartSec=2s", str(self.paths["rollback_script"])]
            if not self._run(command, timeout=10):
                raise SafeError("无法安排自动恢复任务，未开启 TUN。")
            data = yaml.safe_dump(candidate, allow_unicode=True, sort_keys=False).encode("utf-8")
            self._validate(data, original)
            changed = True
            self.prepare()
            self._atomic(self.paths["config"], data, original)
            if not self._run(["systemctl", "restart", SERVICE]):
                raise SafeError("TUN 服务重启失败。")
            self._wait_ready(True)
            return self.status()
        except BaseException:
            with ignore_cancellation():
                if changed:
                    try:
                        self._rollback_pending(state)
                    except Exception:
                        raise SafeError("TUN 应用失败；自动恢复仍待完成，请检查服务。") from None
                else:
                    self._cancel_timer(); self._clear_state()
            raise SafeError("TUN 未启用，已恢复之前的网络配置。") from None

    def _disable(self, baseline):
        original = self._read(self.paths["config"])
        current_dropin = self._read(self.paths["dropin"], optional=True)
        document = self._document(original)
        if baseline:
            old = self._document(self._read(self._state_path("original-config.yaml"), private=True))
            if "tun" in old:
                document["tun"] = copy.deepcopy(old["tun"])
            else:
                document.pop("tun", None)
            if baseline.get("added_dns") and document.get("dns") == DEFAULT_DNS:
                document.pop("dns", None)
        else:
            tun = document.get("tun") or {}; document["tun"] = tun; tun["enable"] = False
        data = yaml.safe_dump(document, allow_unicode=True, sort_keys=False).encode("utf-8")
        self._validate(data, original)
        try:
            self._atomic(self.paths["config"], data, original)
            if baseline and self._restore_dropin(baseline):
                if not self._run(["systemctl", "daemon-reload"], timeout=10):
                    raise SafeError("无法恢复原有服务权限。")
            if not self._run(["systemctl", "restart", SERVICE]):
                raise SafeError("关闭 TUN 时服务重启失败。")
            self._wait_ready(False)
            self._clear_state(); self._cancel_timer()
            return self.status()
        except BaseException:
            with ignore_cancellation():
                self._atomic(self.paths["config"], original["data"], original)
                changed = self._dropin_write(current_dropin)
                if changed and not self._run(["systemctl", "daemon-reload"], timeout=10):
                    raise SafeError("关闭 TUN 失败且原服务权限未能恢复。") from None
                if not self._run(["systemctl", "restart", SERVICE]):
                    raise SafeError("关闭 TUN 失败且服务恢复未完成。") from None
                self._wait_ready(bool((self._document(original).get("tun") or {}).get("enable", False)))
            raise SafeError("关闭 TUN 失败，已恢复关闭前的配置。") from None

    def set_enabled(self, enabled):
        if not isinstance(enabled, bool):
            raise SafeError("TUN 开关值必须为真或假。")
        try:
            with self._lock():
                if enabled:
                    return self._enable()
                pending = self._state()
                if pending:
                    return self._rollback_pending(pending)
                confirmed = self._state("confirmed.json")
                if confirmed or self.status()["enabled"]:
                    return self._disable(confirmed)
                return self.status()
        except SafeError:
            raise
        except Exception:
            raise SafeError("TUN 设置未完成，请检查服务；没有改变节点或模式。") from None

    def confirm(self):
        try:
            with self._lock():
                state = self._state()
                if state is None:
                    return self.status()
                if self.clock() >= state["expires"] or not self.status()["enabled"]:
                    self._rollback_pending(state)
                    raise SafeError("TUN 确认窗口已过期或状态无效，已恢复关闭。")
                # Commit confirmation before touching the timer.  Failed storage
                # leaves pending intact and its rollback timer fully armed.
                try:
                    os.replace(self._state_path("pending.json"), self._state_path("confirmed.json"))
                except BaseException:
                    with ignore_cancellation():
                        try:
                            self._rollback_pending(state)
                        except Exception:
                            raise SafeError("TUN 确认保存失败，已武装的自动恢复仍将重试。") from None
                    raise SafeError("TUN 确认保存失败，已恢复关闭。") from None
                # A lingering callback only handles pending state, so a confirmed
                # transaction stays safe even if timer cleanup fails.
                self._cancel_timer()
                return self.status()
        except SafeError:
            raise
        except Exception:
            raise SafeError("TUN 确认未完成，自动恢复保护仍待检查。") from None

    def rollback(self, *, pending_only=False):
        try:
            with self._lock():
                state = self._state()
                if state:
                    return self._rollback_pending(state)
                if not pending_only:
                    confirmed = self._state("confirmed.json")
                    if confirmed:
                        return self._disable(confirmed)
                return self.status()
        except SafeError:
            raise
        except Exception:
            raise SafeError("TUN 恢复未完成，恢复文件已保留供重试。") from None


def timer_main():
    try:
        TunManager(None).rollback(pending_only=True)
        return 0
    except SafeError as error:
        print("TUN 自动恢复：" + str(error), file=sys.stderr)
        return 1
    except Exception:
        print("TUN 自动恢复未完成，将保留恢复状态。", file=sys.stderr)
        return 1
