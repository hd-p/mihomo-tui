#!/usr/bin/python3
"""Local-only Mihomo node and mode controls; no subscription or route changes."""

import argparse
from concurrent.futures import ThreadPoolExecutor, as_completed
from contextlib import contextmanager
import fcntl
import json
import importlib.util
import os
from pathlib import Path
import re
import signal
import stat
import sys
import tempfile
import urllib.parse
import urllib.error
import urllib.request


SECRET_FILE = Path("/etc/mihomo/controller.secret")
CONFIG_FILE = Path("/etc/mihomo/config.yaml")
LOCK_FILE = Path("/run/lock/mihomo-apply-subscription.lock")
API_BASE = "http://127.0.0.1:9090"
TEST_URL = "https://www.gstatic.com/generate_204"
MODES = {"rule", "global", "direct"}
EXCLUDED_NAMES = {"DIRECT", "REJECT", "REJECT-DROP", "COMPATIBLE", "PASS"}
EXCLUDED_TYPES = {"direct", "reject", "rejectdrop", "compatible", "pass"}
METADATA_PREFIX = re.compile(
    r"^(?:剩余流量|距离下次重置|套餐到期|建议[：:]|[放防]丢失官网\d*|"
    r"(?:流量|到期|订阅|官网|客服)[：:]|"
    r"(?:traffic|expire(?:s|d)?|expiry|quota|reset|website|account|remaining)"
    r"(?:\s*[:：]|\s+(?:\d|left\b|remaining\b)))", re.I)


class SafeError(Exception):
    """Messages deliberately contain no API response body or secret."""

    def __init__(self, message, code="error"):
        super().__init__(message)
        self.code = code


class NoRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, request, response, code, message, headers, new_url):
        raise SafeError("本地控制器不应重定向请求。")


class ApiClient:
    def __init__(self, secret, base_url=API_BASE):
        if not secret or any(ord(char) <= 32 or ord(char) > 126 for char in secret):
            raise SafeError("本地控制器密钥格式无效。")
        self.secret = secret
        self.base_url = base_url.rstrip("/")
        self.opener = urllib.request.build_opener(urllib.request.ProxyHandler({}), NoRedirect())

    def request(self, method, path, payload=None, timeout=7):
        data = None if payload is None else json.dumps(payload, ensure_ascii=False).encode("utf-8")
        request = urllib.request.Request(self.base_url + path, data=data, method=method,
                                        headers={"Authorization": "Bearer " + self.secret,
                                                 "Content-Type": "application/json"})
        try:
            with self.opener.open(request, timeout=timeout) as response:
                content = response.read(4 * 1024 * 1024 + 1)
            if len(content) > 4 * 1024 * 1024:
                raise ValueError
            return json.loads(content) if content else {}
        except urllib.error.HTTPError as error:
            if error.code in (401, 403):
                raise SafeError("控制接口认证失败，请检查认证设置。", "authentication") from None
            if error.code == 404:
                raise SafeError("当前核心未提供此接口。", "unsupported") from None
            raise SafeError("控制接口拒绝请求，请检查服务与配置。", "request") from None
        except SafeError:
            raise
        except (urllib.error.URLError, OSError):
            raise SafeError("控制接口失联，请检查服务与连接地址。", "unreachable") from None
        except Exception:
            raise SafeError("控制接口响应格式无效。", "invalid_response") from None


def is_metadata_name(name):
    return (not isinstance(name, str) or bool(METADATA_PREFIX.search(name.strip()))
            or bool(re.search(r"https?://", name, re.I)))


def usable_node(proxy):
    if not isinstance(proxy, dict):
        return False
    name = proxy.get("name")
    proxy_type = str(proxy.get("type", "")).lower().replace("-", "").replace("_", "")
    return (isinstance(name, str) and bool(name) and name not in EXCLUDED_NAMES
            and proxy_type not in EXCLUDED_TYPES and not is_metadata_name(name))


def printable(value):
    # Node labels are untrusted strings; remove terminal controls and URL labels.
    value = str(value)
    if re.search(r"https?://", value, re.I):
        return "[官网链接说明项，链接已隐藏]"
    return "".join(char for char in value if char.isprintable())[:160]


class Control:
    def __init__(self, api, config_file=CONFIG_FILE, expected_owner=0):
        self.api = api
        self.config_file = Path(config_file)
        self.expected_owner = expected_owner

    def nodes(self):
        group = self.api.request("GET", "/proxies/PROXY")
        provider = self.api.request("GET", "/providers/proxies/subscription")
        if not isinstance(group, dict) or not isinstance(provider, dict):
            raise SafeError("节点列表格式无效。")
        all_nodes = group.get("all", [])
        proxies = provider.get("proxies", [])
        if not isinstance(all_nodes, list) or not isinstance(proxies, list):
            raise SafeError("节点列表格式无效。")
        available = {proxy["name"]: proxy for proxy in proxies if usable_node(proxy)}
        result = []
        seen = set()
        for name in all_nodes:
            if isinstance(name, str) and name in available and name not in seen:
                result.append({"name": name, "type": str(available[name].get("type", ""))})
                seen.add(name)
        selected = group.get("now")
        return result, selected if isinstance(selected, str) else ""

    @staticmethod
    def resolve(value, nodes):
        value = str(value)
        if value.isdecimal():
            index = int(value)
            if 1 <= index <= len(nodes):
                return nodes[index - 1]["name"]
        else:
            for node in nodes:
                if node["name"] == value:
                    return value
        raise SafeError("节点编号或名称无效，请先查看节点列表。")

    def select(self, value):
        nodes, previous = self.nodes()
        name = self.resolve(value, nodes)
        try:
            self.api.request("PUT", "/proxies/PROXY", {"name": name})
            result = self.api.request("GET", "/proxies/PROXY")
            if not isinstance(result, dict) or result.get("now") != name:
                raise SafeError("节点选择核对失败。")
            return name
        except BaseException:
            try:
                if previous:
                    self.api.request("PUT", "/proxies/PROXY", {"name": previous})
                    restored = self.api.request("GET", "/proxies/PROXY")
                    if not isinstance(restored, dict) or restored.get("now") != previous:
                        raise SafeError("恢复节点选择核对失败。")
            except Exception:
                raise SafeError("节点选择失败且未能恢复，请重新查看当前状态。") from None
            raise SafeError("节点选择失败，已恢复之前的选择。") from None

    def test(self, value=None):
        nodes, selected = self.nodes()
        if value is None:
            if selected not in {node["name"] for node in nodes}:
                raise SafeError("当前没有选择可测试的代理节点。")
            name = selected
        else:
            name = self.resolve(value, nodes)
        return name, self.test_node(name)

    def test_node(self, name):
        query = urllib.parse.urlencode({"timeout": 5000, "url": TEST_URL, "expected": 204})
        # Provider members are not necessarily present in the global proxy map.
        path = ("/providers/proxies/subscription/" + urllib.parse.quote(name, safe="")
                + "/healthcheck?" + query)
        try:
            result = self.api.request("GET", path, timeout=7)
            delay = result.get("delay") if isinstance(result, dict) else None
            if not isinstance(delay, int) or isinstance(delay, bool) or delay < 0:
                raise ValueError
            return delay
        except Exception:
            raise SafeError("延迟测试失败或超时，节点选择和网络模式保持不变。") from None

    def test_all(self, cancel_event=None):
        nodes, _selected = self.nodes()
        if not nodes:
            raise SafeError("没有可测试的代理节点，请先应用有效订阅。")

        def measure(item):
            index, node = item
            if cancel_event is not None and cancel_event.is_set():
                return None
            try:
                delay = self.test_node(node["name"])
            except SafeError:
                delay = None
            return {"index": index, "name": node["name"], "delay": delay}

        results = []
        with ThreadPoolExecutor(max_workers=4) as pool:
            futures = [pool.submit(measure, item) for item in enumerate(nodes, 1)]
            try:
                for future in as_completed(futures):
                    if cancel_event is not None and cancel_event.is_set():
                        for pending in futures:
                            pending.cancel()
                    if not future.cancelled():
                        item = future.result()
                        if item is not None:
                            results.append(item)
            finally:
                for pending in futures:
                    pending.cancel()
        return sorted(results, key=lambda item: (
            item["delay"] is None,
            item["delay"] if item["delay"] is not None else 0,
            item["index"],
        ))

    def status(self):
        config = self.api.request("GET", "/configs")
        nodes, selected = self.nodes()
        if not isinstance(config, dict):
            raise SafeError("本地状态格式无效。")
        tun = config.get("tun", {})
        return {"mode": str(config.get("mode", "未知")).lower(), "selected": selected,
                "node_count": len(nodes),
                "selected_is_metadata": is_metadata_name(selected),
                "tun_enabled": bool(tun.get("enable", False)) if isinstance(tun, dict) else False}

    def snapshot_config(self):
        try:
            fd = os.open(self.config_file, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK)
            with os.fdopen(fd, "rb") as stream:
                info = os.fstat(stream.fileno())
                if (not stat.S_ISREG(info.st_mode) or info.st_uid != self.expected_owner
                        or info.st_mode & 0o022 or info.st_size > 2 * 1024 * 1024):
                    raise ValueError
                content = stream.read(2 * 1024 * 1024 + 1)
            if len(content) > 2 * 1024 * 1024:
                raise ValueError
            text = content.decode("utf-8")
            matches = list(re.finditer(r"(?m)^mode:[^\r\n]*", text))
            if len(matches) != 1:
                raise ValueError
            old = matches[0].group()[len("mode:"):].split("#", 1)[0].strip().strip("\"'")
            if old not in MODES:
                raise ValueError
            return content, info, matches[0].span()
        except Exception:
            raise SafeError("配置必须是管理员所有的普通文件，并且只有一行顶层 mode。") from None

    def write_config(self, content, info, check_unchanged=False):
        if check_unchanged:
            current = self.config_file.lstat()
            if not stat.S_ISREG(current.st_mode) or (current.st_dev, current.st_ino) != (info.st_dev, info.st_ino):
                raise SafeError("配置已经被其他操作修改，请重新查看状态。")
        fd, filename = tempfile.mkstemp(prefix=".mihomo-mode-", dir=self.config_file.parent)
        temporary = Path(filename)
        try:
            with os.fdopen(fd, "wb") as stream:
                os.fchown(stream.fileno(), info.st_uid, info.st_gid)
                os.fchmod(stream.fileno(), stat.S_IMODE(info.st_mode))
                stream.write(content)
                stream.flush()
                os.fsync(stream.fileno())
            os.replace(temporary, self.config_file)
        finally:
            temporary.unlink(missing_ok=True)

    def set_mode(self, mode):
        if mode not in MODES:
            raise SafeError("模式只支持 rule、global 或 direct。")
        original, info, span = self.snapshot_config()
        text = original.decode("utf-8")
        replacement = (text[:span[0]] + "mode: " + mode + text[span[1]:]).encode("utf-8")
        current_config = self.api.request("GET", "/configs")
        previous_mode = str(current_config.get("mode", "")).lower() if isinstance(current_config, dict) else ""
        if previous_mode not in MODES:
            raise SafeError("当前模式无法确认，未进行切换。")
        previous_global = None
        if mode == "global":
            global_group = self.api.request("GET", "/proxies/GLOBAL")
            if (not isinstance(global_group, dict) or "PROXY" not in global_group.get("all", [])
                    or not isinstance(global_group.get("now"), str)):
                raise SafeError("GLOBAL 组不支持 PROXY，未进行切换。")
            previous_global = global_group["now"]
        global_attempted = False
        mode_attempted = False
        file_written = False
        try:
            if mode == "global":
                global_attempted = True
                self.api.request("PUT", "/proxies/GLOBAL", {"name": "PROXY"})
                result = self.api.request("GET", "/proxies/GLOBAL")
                if not isinstance(result, dict) or result.get("now") != "PROXY":
                    raise SafeError("GLOBAL 组选择核对失败。")
            mode_attempted = True
            self.api.request("PATCH", "/configs", {"mode": mode})
            result = self.api.request("GET", "/configs")
            if not isinstance(result, dict) or str(result.get("mode", "")).lower() != mode:
                raise SafeError("模式切换核对失败。")
            self.write_config(replacement, info, check_unchanged=True)
            file_written = True
            return mode
        except BaseException:
            old_signals = {}
            for number in (signal.SIGINT, signal.SIGTERM):
                try:
                    old_signals[number] = signal.signal(number, signal.SIG_IGN)
                except ValueError:
                    # Worker transactions cannot install process signal handlers.
                    # The UI waits for this rollback before exiting.
                    pass
            restored = True
            try:
                if file_written:
                    try:
                        self.write_config(original, info)
                    except Exception:
                        restored = False
                if mode_attempted:
                    try:
                        self.api.request("PATCH", "/configs", {"mode": previous_mode})
                        check = self.api.request("GET", "/configs")
                        restored = restored and isinstance(check, dict) and str(check.get("mode", "")).lower() == previous_mode
                    except Exception:
                        restored = False
                if global_attempted:
                    try:
                        self.api.request("PUT", "/proxies/GLOBAL", {"name": previous_global})
                        check = self.api.request("GET", "/proxies/GLOBAL")
                        restored = restored and isinstance(check, dict) and check.get("now") == previous_global
                    except Exception:
                        restored = False
            finally:
                for number, handler in old_signals.items():
                    signal.signal(number, handler)
            if not restored:
                raise SafeError("模式切换失败且恢复不完整，请重新查看当前状态。") from None
            raise SafeError("模式切换失败，已恢复之前的状态。") from None


@contextmanager
def mutation_lock():
    fd = None
    try:
        fd = os.open(LOCK_FILE, os.O_CREAT | os.O_RDWR | os.O_NOFOLLOW, 0o600)
        info = os.fstat(fd)
        if not stat.S_ISREG(info.st_mode) or info.st_uid != 0 or info.st_mode & 0o077:
            raise SafeError("本地操作锁不符合安全要求。")
        try:
            fcntl.flock(fd, fcntl.LOCK_EX | fcntl.LOCK_NB)
        except BlockingIOError:
            raise SafeError("订阅或其他设置正在进行，请稍后重试。") from None
        yield
    finally:
        if fd is not None:
            os.close(fd)


def read_secret():
    try:
        fd = os.open(SECRET_FILE, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK)
        with os.fdopen(fd, "rb") as stream:
            info = os.fstat(stream.fileno())
            if not stat.S_ISREG(info.st_mode) or info.st_uid != 0 or info.st_mode & 0o027 or info.st_size > 16384:
                raise ValueError
            secret = stream.read(16385).decode("utf-8").strip()
        if not secret or len(secret.encode("utf-8")) > 16384:
            raise ValueError
        return secret
    except Exception:
        raise SafeError("无法安全读取本地控制器密钥，请检查安装。") from None


def show_nodes(control):
    nodes, current = control.nodes()
    if not nodes:
        print("没有可选代理节点，请先应用有效订阅。")
    for index, node in enumerate(nodes, 1):
        print("%d. %s%s" % (index, printable(node["name"]), "  ← 当前" if node["name"] == current else ""))


def mode_explanation(mode):
    return {"rule": "规则模式：当前只有 MATCH,PROXY，进入 Mihomo 的流量都交给代理；尚未配置国内自动直连。",
            "global": "全局模式：GLOBAL 组使用 PROXY，进入 Mihomo 的流量交给所选代理节点。",
            "direct": "直连模式：进入 Mihomo 的流量直接联网，不经过代理节点。"}.get(mode, "当前模式未知。")


def load_component(name, filename):
    try:
        path = Path(__file__).with_name(filename)
        specification = importlib.util.spec_from_file_location(name, path)
        module = importlib.util.module_from_spec(specification)
        sys.modules[name] = module
        specification.loader.exec_module(module)
        return module
    except Exception:
        raise SafeError("TUI 组件安装不完整，请按安装说明恢复。") from None


def network_adapters(control):
    proxy_module = load_component("mihomo_system_proxy", "mihomo_system_proxy.py")
    tun_module = load_component("mihomo_tun", "mihomo_tun.py")
    return proxy_module.SystemProxy(), tun_module.TunManager(control.api)


def execute_network(control, command, value):
    proxy, tun = network_adapters(control)
    try:
        if command == "system-proxy":
            result = proxy.status() if value == "status" else proxy.set_enabled(value == "on")
            print("系统代理：%s" % ("开启" if result.get("enabled") else "关闭"))
            if result.get("message"):
                print(printable(result["message"]))
        else:
            if value == "status":
                result = tun.status()
            elif value in {"on", "off"}:
                result = tun.set_enabled(value == "on")
            else:
                result = getattr(tun, value)()
            print("TUN：%s" % ("开启" if result.get("enabled") else "关闭"))
            if result.get("pending"):
                print("请在 %d 秒内运行 mihomo-menu tun confirm 保留，或 tun rollback 恢复。" % (
                    result.get("remaining", 0)))
        if not result.get("available", True):
            raise SafeError(result.get("message", "此功能当前不可用。"))
    except Exception as error:
        if any(kind.__name__ == "SafeError" for kind in type(error).__mro__):
            raise SafeError(str(error)) from None
        raise SafeError("网络设置未完成，请刷新状态后重试。") from None


def execute(control, command, value=None):
    if command == "status":
        status = control.status()
        print("模式：%s\n当前节点：%s\n可选节点：%d" % (status["mode"], printable(status["selected"]), status["node_count"]))
        if status["selected_is_metadata"]:
            print("当前选择是订阅说明项，不是真实节点；请从节点列表选择。")
        print(mode_explanation(status["mode"]))
        print("TUN：%s" % ("开启" if status["tun_enabled"] else "关闭"))
    elif command == "list":
        show_nodes(control)
    elif command == "test":
        name, delay = control.test(value)
        print("%s：%d ms（此测试不改变节点或模式）" % (printable(name), delay))
    elif command == "test-all":
        print("正在测试全部节点（最多同时测试 4 个，不改变节点或模式）…", flush=True)
        results = control.test_all()
        succeeded = sum(item["delay"] is not None for item in results)
        print("结果按延迟排序；编号仍是原节点列表编号：")
        for item in results:
            delay = "%d ms" % item["delay"] if item["delay"] is not None else "失败或超时"
            print("%d. %s：%s" % (item["index"], printable(item["name"]), delay))
        print("测试完成：成功 %d，失败 %d。当前节点和模式未改变。" % (
            succeeded, len(results) - succeeded))
    elif command == "select":
        with mutation_lock():
            name = control.select(value)
        print("已选择：" + printable(name))
    elif command == "mode":
        with mutation_lock():
            mode = control.set_mode(value)
        print(mode_explanation(mode))
    elif command in {"system-proxy", "tun"}:
        execute_network(control, command, value or "status")


def menu(control):
    while True:
        print("\nMihomo 菜单\n1 查看状态\n2 列出节点\n3 选择节点\n4 测试当前节点\n5 切换模式\n6 测试全部节点\n0 退出")
        choice = input("请选择：").strip()
        if choice == "0":
            return
        try:
            if choice == "1":
                execute(control, "status")
            elif choice == "2":
                execute(control, "list")
            elif choice == "3":
                show_nodes(control)
                execute(control, "select", input("请输入编号或完整名称：").strip())
            elif choice == "4":
                execute(control, "test")
            elif choice == "5":
                print("1 规则（当前全部走代理）\n2 全局代理\n3 直连")
                mode = {"1": "rule", "2": "global", "3": "direct"}.get(input("请选择模式：").strip())
                if mode is None:
                    raise SafeError("模式选项无效。")
                execute(control, "mode", mode)
            elif choice == "6":
                execute(control, "test-all")
            else:
                print("选项无效，请重新选择。")
        except SafeError as error:
            print("错误：" + str(error), file=sys.stderr)


def prepare_tui_backend(control, proxy, tun):
    from mihomo_app_backend import AppBackend
    backend = AppBackend(control, proxy, tun)
    try:
        backend._profile_manager().bootstrap()
    except Exception as error:
        safe = any(kind.__name__ == 'SafeError' for kind in type(error).__mro__)
        backend._log('error', str(error) if safe else '当前配置档案初始化失败，请查看诊断。')
    return backend


def main():
    parser = argparse.ArgumentParser(description="Mihomo 中文 TUI；无参数打开方向键操作界面。")
    parser.add_argument("--plain", action="store_true", help="使用原来的数字菜单")
    parser.add_argument("--legacy", action="store_true", help="打开兼容的三页界面")
    parser.add_argument("--classic", action="store_true", help="打开原六页界面")
    subparsers = parser.add_subparsers(dest="command")
    subparsers.add_parser("status", help="查看状态")
    subparsers.add_parser("list", help="列出可选节点")
    test_parser = subparsers.add_parser("test", help="测试当前节点或指定编号/名称")
    test_parser.add_argument("value", nargs="?")
    subparsers.add_parser("test-all", help="测试全部节点并按延迟排序；不切换节点或模式")
    subparsers.add_parser("tui", help="打开中文终端界面")
    select_parser = subparsers.add_parser("select", help="选择节点编号（从 1 开始）或完整名称")
    select_parser.add_argument("value")
    mode_parser = subparsers.add_parser("mode", help="切换并保存 rule、global 或 direct 模式")
    mode_parser.add_argument("value", choices=sorted(MODES))
    proxy_parser = subparsers.add_parser("system-proxy", help="GNOME 桌面系统代理开关")
    proxy_parser.add_argument("value", nargs="?", default="status", choices=("status", "on", "off"))
    tun_parser = subparsers.add_parser("tun", help="TUN 开关、倒计时确认与恢复")
    tun_parser.add_argument("value", nargs="?", default="status", choices=("status", "on", "off", "confirm", "rollback"))
    arguments = parser.parse_args()
    try:
        if os.geteuid() != 0:
            raise SafeError("请通过 mihomo-menu 运行；它会先验证 sudo。")
        def cancelled(signum, frame):
            raise KeyboardInterrupt
        signal.signal(signal.SIGTERM, cancelled)
        control = Control(ApiClient(read_secret()))
        if arguments.command is None and arguments.plain:
            menu(control)
        elif arguments.command in (None, "tui"):
            proxy, tun = network_adapters(control)
            if arguments.legacy:
                tui = load_component("mihomo_tui", "mihomo-tui.py")
                return tui.run_tui(control, proxy, tun)
            backend = prepare_tui_backend(control, proxy, tun)
            if arguments.classic:
                import mihomo_six_page
                return mihomo_six_page.run_tui(backend)
            import mihomo_beginner
            return mihomo_beginner.run_tui(backend)
        else:
            execute(control, arguments.command, getattr(arguments, "value", None))
    except (KeyboardInterrupt, EOFError):
        print("已退出菜单。")
        return 130
    except SafeError as error:
        print("错误：" + str(error), file=sys.stderr)
        return 1
    except Exception:
        print("错误：本地操作未完成，请重新查看状态。", file=sys.stderr)
        return 1
    return 0


if __name__ == "__main__":
    raise SystemExit(main())
