"""Exercise real urllib Requests using an in-memory controller transport.

Every config and secret in this file is synthetic.  The suite never opens the
installed config, the real controller secret, or a remote endpoint.
The route handler runs unchanged, but no HTTP sockets are used: this tests
Request encoding, endpoint behavior, and transactions rather than TCP transport.
"""

import importlib.util
from concurrent.futures import ThreadPoolExecutor
import io
import json
import os
from pathlib import Path
import re
import socket
import stat
import tempfile
import threading
from types import SimpleNamespace
import unittest
from unittest import mock
import urllib.error
import urllib.parse
from email.message import Message
from http.server import BaseHTTPRequestHandler


HELPER = Path(__file__).with_name("mihomo-control.py")
SPEC = importlib.util.spec_from_file_location("test_control_helper", HELPER) if HELPER.exists() else None
MODULE = importlib.util.module_from_spec(SPEC) if SPEC else None
if MODULE is not None:
    SPEC.loader.exec_module(MODULE)

ALPHA = "alpha traffic / 中"
BETA = "beta ?x=1&y=2"
FAKE_SECRET = "local-test-only-secret"
METADATA_NAMES = [
    "剩余流量：100GB",
    "距离下次重置：10天",
    "套餐到期：2027-01-01",
    "建议：使用普通节点",
    "防丢失官网1：example.invalid",
    "防丢失官网2：example.invalid",
    "Traffic: 100GB",
    "Remaining: 100GB",
    "Expiry: 2027-01-01",
    "https://example.invalid/info",
]


class ControllerState:
    def __init__(self):
        self.mode = "rule"
        self.groups = {
            "PROXY": {"all": ["REJECT", ALPHA, "renamed-direct", "only-in-group", BETA] + METADATA_NAMES, "now": ALPHA},
            "GLOBAL": {"all": ["PROXY", "old-global"], "now": "old-global"},
        }
        self.providers = [
            {"name": ALPHA, "type": "Shadowsocks"},
            {"name": "renamed-direct", "type": "Direct"},
            {"name": "only-in-provider", "type": "Trojan"},
            {"name": BETA, "type": "VLESS"},
            {"name": "REJECT", "type": "Reject"},
        ] + [{"name": name, "type": "Shadowsocks"} for name in METADATA_NAMES]
        self.requests = []
        self.fail_patch_once = False
        self.fail_selection_once = False
        self.wrong_mode_after_patch_once = False
        self.wrong_selection_after_put_once = False
        self.pending_wrong_mode = False
        self.pending_wrong_selection = False
        self.delays = {}
        self.health_failures = set()
        self.health_condition = threading.Condition()
        self.health_active = 0
        self.health_max_active = 0
        self.health_gate = None


class FakeController(BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.1"

    def log_message(self, *_args):
        pass

    def reply(self, code, body):
        data = b"" if code == 204 else json.dumps(body, ensure_ascii=False).encode("utf-8")
        self.send_response(code)
        self.send_header("Content-Type", "application/json; charset=utf-8")
        self.send_header("Content-Length", str(len(data)))
        self.end_headers()
        self.wfile.write(data)

    def handle_request(self, method):
        state = self.server.state
        split = urllib.parse.urlsplit(self.path)
        path = split.path
        query = urllib.parse.parse_qs(split.query)
        size = int(self.headers.get("Content-Length", "0"))
        body = self.rfile.read(size) if size else b""
        payload = json.loads(body) if body else None
        state.requests.append({"method": method, "path": path, "query": query,
                               "payload": payload, "authorization": self.headers.get("Authorization")})
        if self.headers.get("Authorization") != "Bearer " + FAKE_SECRET:
            self.reply(401, {"message": "synthetic authorization failure"})
            return
        if path == "/configs":
            if method == "GET":
                mode = state.mode
                if state.pending_wrong_mode:
                    state.pending_wrong_mode = False
                    mode = "direct" if state.mode != "direct" else "rule"
                self.reply(200, {"mode": mode, "tun": {"enable": False}, "mixed-port": 7890})
                return
            if method == "PATCH":
                if state.fail_patch_once:
                    state.fail_patch_once = False
                    self.reply(503, {"message": "synthetic patch failure"})
                    return
                state.mode = payload["mode"]
                if state.wrong_mode_after_patch_once:
                    state.wrong_mode_after_patch_once = False
                    state.pending_wrong_mode = True
                self.reply(204, {})
                return
        if path == "/providers/proxies/subscription" and method == "GET":
            self.reply(200, {"name": "subscription", "proxies": state.providers})
            return
        provider_prefix = "/providers/proxies/subscription/"
        if path.startswith(provider_prefix) and path.endswith("/healthcheck") and method == "GET":
            name = urllib.parse.unquote(path[len(provider_prefix):-len("/healthcheck")])
            if not any(proxy["name"] == name for proxy in state.providers):
                self.reply(404, {"message": "synthetic missing node"})
                return
            with state.health_condition:
                state.health_active += 1
                state.health_max_active = max(state.health_max_active, state.health_active)
                state.health_condition.notify_all()
            try:
                if state.health_gate is not None:
                    state.health_gate.wait(timeout=2)
                if name in state.health_failures:
                    self.reply(503, {"message": "synthetic node health failure"})
                else:
                    self.reply(200, {"delay": state.delays.get(name, 42)})
            finally:
                with state.health_condition:
                    state.health_active -= 1
                    state.health_condition.notify_all()
            return
        if path.startswith("/proxies/"):
            group = urllib.parse.unquote(path[len("/proxies/"):])
            if group in state.groups:
                if method == "GET":
                    result = dict(state.groups[group])
                    if group == "PROXY" and state.pending_wrong_selection:
                        state.pending_wrong_selection = False
                        result["now"] = "REJECT"
                    self.reply(200, result)
                    return
                if method == "PUT":
                    if state.fail_selection_once:
                        state.fail_selection_once = False
                        self.reply(503, {"message": "synthetic selection failure"})
                        return
                    if payload["name"] not in state.groups[group]["all"]:
                        self.reply(400, {"message": "synthetic invalid selection"})
                        return
                    state.groups[group]["now"] = payload["name"]
                    if group == "PROXY" and state.wrong_selection_after_put_once:
                        state.wrong_selection_after_put_once = False
                        state.pending_wrong_selection = True
                    self.reply(204, {})
                    return
        self.reply(404, {"message": "synthetic unknown endpoint"})

    def do_GET(self):
        self.handle_request("GET")

    def do_PUT(self):
        self.handle_request("PUT")

    def do_PATCH(self):
        self.handle_request("PATCH")


class MemoryFakeOpener:
    """Replace only transport; execute FakeController's actual route handler."""

    def __init__(self, state):
        self.state = state

    def open(self, request, timeout=None):
        destination = urllib.parse.urlsplit(request.full_url)
        if destination.scheme != "http" or destination.hostname != "127.0.0.1":
            raise AssertionError("测试请求必须使用合成本机 API 地址。")
        body = request.data or b""
        handler = object.__new__(FakeController)
        handler.server = SimpleNamespace(state=self.state)
        handler.path = request.selector
        handler.rfile = io.BytesIO(body)
        handler.headers = Message()
        for name, value in request.header_items():
            handler.headers[name] = value
        if handler.headers.get("Content-Length") is None:
            handler.headers["Content-Length"] = str(len(body))
        result = {}

        def capture(code, payload):
            result["code"] = code
            result["body"] = payload

        handler.reply = capture
        handler.handle_request(request.get_method())
        code = result["code"]
        data = b"" if code == 204 else json.dumps(result["body"], ensure_ascii=False).encode("utf-8")
        if code >= 400:
            raise urllib.error.HTTPError(request.full_url, code, "synthetic HTTP failure", {}, io.BytesIO(data))
        return io.BytesIO(data)


class ControlTests(unittest.TestCase):
    def setUp(self):
        self.assertIsNotNone(MODULE, "mihomo-control.py 尚未实现")
        self.directory = tempfile.TemporaryDirectory(prefix="mihomo-control-test-")
        self.addCleanup(self.directory.cleanup)
        self.config = Path(self.directory.name) / "config.yaml"
        self.original = (
            "# synthetic config: never a production secret\n"
            "mixed-port: 7890\nmode: rule\nsecret: test-placeholder\n"
            "profile:\n  store-selected: true\n"
            "listeners:\n  - name: nested-mode\n    mode: 0\n"
            "# keep this trailing comment\n"
        ).encode("utf-8")
        self.config.write_bytes(self.original)
        self.config.chmod(0o640)
        self.original_stat = self.config.stat()
        self.state = ControllerState()
        self.network_guard = mock.patch.object(socket, "socket", side_effect=AssertionError("测试禁止真实网络访问。"))
        self.network_guard.start()
        self.addCleanup(self.network_guard.stop)
        self.api = MODULE.ApiClient(FAKE_SECRET, base_url="http://127.0.0.1:9090")
        self.api.opener = MemoryFakeOpener(self.state)
        self.control = MODULE.Control(self.api, config_file=self.config, expected_owner=os.getuid())

    def mutations(self):
        return [entry for entry in self.state.requests if entry["method"] != "GET"]

    def assert_original_config(self):
        self.assertEqual(self.config.read_bytes(), self.original)
        current = self.config.stat()
        self.assertEqual((current.st_uid, current.st_gid, stat.S_IMODE(current.st_mode)),
                         (self.original_stat.st_uid, self.original_stat.st_gid, 0o640))

    def require_test_all(self):
        self.assertTrue(callable(getattr(self.control, "test_all", None)),
                        "Control.test_all() 尚未实现")

    def add_usable_nodes(self, *names):
        for name in names:
            self.state.groups["PROXY"]["all"].append(name)
            self.state.providers.append({"name": name, "type": "Trojan"})

    def health_requests(self):
        return [entry for entry in self.state.requests if entry["path"].endswith("/healthcheck")]

    def assert_test_all_read_only(self):
        self.assertEqual(self.mutations(), [])
        self.assertEqual(self.state.groups["PROXY"]["now"], ALPHA)
        self.assertEqual(self.state.groups["GLOBAL"]["now"], "old-global")
        self.assertEqual(self.state.mode, "rule")
        self.assert_original_config()
        self.assertEqual(sum(entry["path"] == "/proxies/PROXY"
                             for entry in self.state.requests), 1,
                         "测试全部节点只能读取一次节点组快照")
        self.assertEqual(sum(entry["path"] == "/providers/proxies/subscription"
                             for entry in self.state.requests), 1,
                         "测试全部节点只能读取一次 provider 快照")

    def test_api_client_uses_bearer_auth_and_decodes_json(self):
        result = self.api.request("GET", "/configs")
        self.assertEqual(result["mode"], "rule")
        self.assertEqual(self.state.requests[-1]["authorization"], "Bearer " + FAKE_SECRET)

    def test_nodes_intersect_group_members_with_provider_metadata(self):
        nodes, selected = self.control.nodes()
        self.assertEqual(nodes, [{"name": ALPHA, "type": "Shadowsocks"}, {"name": BETA, "type": "VLESS"}])
        self.assertEqual(selected, ALPHA)
        self.assertEqual(self.mutations(), [])

    def test_select_accepts_one_based_index_and_exact_unicode_name(self):
        self.assertEqual(self.control.select("2"), BETA)
        self.assertEqual(self.state.groups["PROXY"]["now"], BETA)
        self.assertEqual(self.control.select(ALPHA), ALPHA)
        self.assertEqual(self.control.select(2), BETA)
        self.assert_original_config()

    def test_select_rejects_invalid_and_builtin_nodes_without_put(self):
        for value in [0, -1, 3, "0", "99", "missing", "DIRECT", "REJECT", "renamed-direct", "only-in-provider", "only-in-group"] + METADATA_NAMES:
            with self.subTest(value=value):
                before = len(self.mutations())
                with self.assertRaises(Exception):
                    self.control.select(value)
                self.assertEqual(len(self.mutations()), before)
        self.assertEqual(self.state.groups["PROXY"]["now"], ALPHA)

    def test_selection_verification_failure_restores_old_node(self):
        self.state.wrong_selection_after_put_once = True
        with self.assertRaises(Exception):
            self.control.select(BETA)
        self.assertEqual(self.state.groups["PROXY"]["now"], ALPHA)
        self.assert_original_config()

    def test_selection_http_failure_keeps_previous_node_and_mode(self):
        self.state.fail_selection_once = True
        with self.assertRaises(Exception):
            self.control.select(BETA)
        self.assertEqual(self.state.groups["PROXY"]["now"], ALPHA)
        self.assertEqual(self.state.mode, "rule")
        self.assert_original_config()

    def test_delay_uses_quoted_explicit_node_and_does_not_mutate_state(self):
        self.assertEqual(self.control.test("2"), (BETA, 42))
        delays = [entry for entry in self.state.requests if entry["path"].endswith("/healthcheck")]
        self.assertEqual(len(delays), 1)
        self.assertEqual(delays[0]["path"], "/providers/proxies/subscription/" + urllib.parse.quote(BETA, safe="") + "/healthcheck")
        query = delays[0]["query"]
        self.assertEqual(query.get("timeout"), ["5000"])
        self.assertEqual(query.get("expected"), ["204"])
        destination = urllib.parse.urlsplit(query["url"][0])
        self.assertEqual(destination.scheme, "https")
        self.assertIn(destination.hostname, {"www.gstatic.com", "gstatic.com"})
        self.assertEqual(destination.path, "/generate_204")
        self.assertEqual(self.state.groups["PROXY"]["now"], ALPHA)
        self.assertEqual(self.state.mode, "rule")
        self.assertEqual(self.mutations(), [])
        self.assert_original_config()

    def test_delay_defaults_to_selected_real_node(self):
        self.assertEqual(self.control.test(), (ALPHA, 42))
        self.assertEqual(self.mutations(), [])

    def test_all_sorts_delays_and_preserves_original_indices_from_one_snapshot(self):
        self.require_test_all()
        gamma = "gamma / 日本"
        delta = "delta ?q=one&two"
        self.add_usable_nodes(gamma, delta)
        self.state.delays = {ALPHA: 80, BETA: 12, gamma: 0, delta: 30}
        self.assertEqual(self.control.test_all(), [
            {"index": 3, "name": gamma, "delay": 0},
            {"index": 2, "name": BETA, "delay": 12},
            {"index": 4, "name": delta, "delay": 30},
            {"index": 1, "name": ALPHA, "delay": 80},
        ])
        requests = self.health_requests()
        self.assertEqual(len(requests), 4)
        self.assertEqual({entry["path"] for entry in requests}, {
            "/providers/proxies/subscription/" + urllib.parse.quote(name, safe="") + "/healthcheck"
            for name in (ALPHA, BETA, gamma, delta)
        })
        for entry in requests:
            self.assertEqual(entry["method"], "GET")
            self.assertEqual(entry["query"].get("timeout"), ["5000"])
            self.assertEqual(entry["query"].get("expected"), ["204"])
            self.assertEqual(entry["query"].get("url"), ["https://www.gstatic.com/generate_204"])
        self.assert_test_all_read_only()

    def test_all_continues_after_http_or_malformed_delay_failures(self):
        self.require_test_all()
        gamma = "gamma-malformed"
        delta = "delta-boolean-false"
        self.add_usable_nodes(gamma, delta)
        self.state.health_failures.add(ALPHA)
        self.state.delays = {BETA: 19, gamma: None, delta: False}
        result = self.control.test_all()
        self.assertEqual(result[0], {"index": 2, "name": BETA, "delay": 19})
        self.assertCountEqual(result[1:], [
            {"index": 1, "name": ALPHA, "delay": None},
            {"index": 3, "name": gamma, "delay": None},
            {"index": 4, "name": delta, "delay": None},
        ])
        self.assertEqual(len(self.health_requests()), 4)
        self.assert_test_all_read_only()

    def test_all_accepts_zero_delay_but_rejects_boolean_delay(self):
        self.require_test_all()
        self.state.delays = {ALPHA: 0, BETA: True}
        self.assertEqual(self.control.test_all(), [
            {"index": 1, "name": ALPHA, "delay": 0},
            {"index": 2, "name": BETA, "delay": None},
        ])
        self.assert_test_all_read_only()

    def test_all_filters_metadata_direct_and_unmatched_members(self):
        self.require_test_all()
        result = self.control.test_all()
        self.assertCountEqual(result, [
            {"index": 1, "name": ALPHA, "delay": 42},
            {"index": 2, "name": BETA, "delay": 42},
        ])
        self.assertEqual({entry["path"] for entry in self.health_requests()}, {
            "/providers/proxies/subscription/" + urllib.parse.quote(name, safe="") + "/healthcheck"
            for name in (ALPHA, BETA)
        })
        self.assert_test_all_read_only()

    def test_all_empty_node_list_raises_safe_error_without_health_requests(self):
        self.require_test_all()
        self.state.groups["PROXY"]["all"] = ["REJECT", "renamed-direct"] + METADATA_NAMES
        with self.assertRaises(MODULE.SafeError):
            self.control.test_all()
        self.assertEqual(self.health_requests(), [])
        self.assert_test_all_read_only()

    def test_all_runs_at_most_four_parallel_health_requests(self):
        self.require_test_all()
        self.add_usable_nodes(*(f"parallel-{index}" for index in range(6)))
        self.state.health_gate = threading.Event()
        with ThreadPoolExecutor(max_workers=1) as runner:
            future = runner.submit(self.control.test_all)
            try:
                with self.state.health_condition:
                    four_started = self.state.health_condition.wait_for(
                        lambda: self.state.health_active >= 4, timeout=1)
                    if four_started:
                        self.state.health_condition.wait_for(
                            lambda: self.state.health_active > 4, timeout=0.05)
            finally:
                self.state.health_gate.set()
            result = future.result(timeout=3)
        self.assertTrue(four_started, "测试全部节点应同时运行四项健康检查")
        self.assertEqual(self.state.health_max_active, 4, "健康检查并发数应限制为四")
        self.assertEqual(len(result), 8)
        self.assertEqual(len(self.health_requests()), 8)
        self.assert_test_all_read_only()

    def test_all_cancellation_stops_unstarted_node_requests(self):
        self.add_usable_nodes(*(f"cancel-{index}" for index in range(16)))
        cancel = threading.Event()
        self.state.health_gate = threading.Event()
        with ThreadPoolExecutor(max_workers=1) as runner:
            future = runner.submit(self.control.test_all, cancel_event=cancel)
            try:
                with self.state.health_condition:
                    started = self.state.health_condition.wait_for(
                        lambda: self.state.health_active == 4, timeout=1)
                cancel.set()
            finally:
                self.state.health_gate.set()
            result = future.result(timeout=3)
        self.assertTrue(started)
        self.assertEqual(len(self.health_requests()), 4)
        self.assertEqual(len(result), 4)
        self.assert_test_all_read_only()

    def test_status_reports_controller_mode_without_mutation(self):
        status = self.control.status()
        self.assertIsInstance(status, dict)
        self.assertEqual(status["mode"], "rule")
        self.assertEqual(status["selected"], ALPHA)
        self.assertEqual(status["node_count"], 2)
        self.assertFalse(status["tun_enabled"])
        self.assertEqual(self.mutations(), [])

    def test_global_routes_global_group_to_proxy_before_mode_patch(self):
        self.assertEqual(self.control.set_mode("global"), "global")
        requests = self.mutations()
        self.assertGreaterEqual(len(requests), 2)
        self.assertEqual((requests[0]["method"], requests[0]["path"], requests[0]["payload"]),
                         ("PUT", "/proxies/GLOBAL", {"name": "PROXY"}))
        self.assertEqual((requests[1]["method"], requests[1]["path"], requests[1]["payload"]),
                         ("PATCH", "/configs", {"mode": "global"}))
        self.assertEqual(self.state.groups["GLOBAL"]["now"], "PROXY")
        self.assertEqual(self.state.mode, "global")
        self.assertTrue(any(entry["method"] == "GET" and entry["path"] == "/configs"
                            for entry in self.state.requests[self.state.requests.index(requests[1]) + 1:]))

    def test_mode_atomic_replace_preserves_metadata_and_other_yaml(self):
        self.assertEqual(self.control.set_mode("direct"), "direct")
        current = self.config.stat()
        self.assertNotEqual(current.st_ino, self.original_stat.st_ino, "配置必须通过原子替换更新")
        self.assertEqual((current.st_uid, current.st_gid, stat.S_IMODE(current.st_mode)),
                         (self.original_stat.st_uid, self.original_stat.st_gid, 0o640))
        text = self.config.read_text(encoding="utf-8")
        match = re.search(r"(?m)^mode:[^\n]*", text)
        self.assertIsNotNone(match)
        self.assertIn("direct", match.group(0))
        restored = text[:match.start()] + "mode: rule" + text[match.end():]
        self.assertEqual(restored.encode("utf-8"), self.original)

    def test_invalid_mode_never_changes_file_or_controller(self):
        for value in ("", "tun", "RULE", "rule\nsecret: injected", None):
            with self.subTest(value=value):
                with self.assertRaises(Exception):
                    self.control.set_mode(value)
        self.assert_original_config()
        self.assertEqual(self.state.mode, "rule")
        self.assertEqual(self.mutations(), [])

    def test_rule_mode_restores_rule_routing_without_reselecting_global(self):
        self.state.mode = "global"
        self.config.write_bytes(self.original.replace(b"mode: rule\n", b"mode: global\n", 1))
        self.assertEqual(self.control.set_mode("rule"), "rule")
        self.assertEqual(self.state.mode, "rule")
        self.assertEqual(self.state.groups["GLOBAL"]["now"], "old-global")
        self.assertEqual(self.config.read_bytes(), self.original)
        self.assertFalse(any(entry["path"] == "/proxies/GLOBAL" for entry in self.mutations()))

    def test_worker_thread_failed_mode_restores_without_signal_error(self):
        self.state.fail_patch_once = True
        with ThreadPoolExecutor(max_workers=1) as pool:
            task = pool.submit(self.control.set_mode, 'global')
            with self.assertRaises(MODULE.SafeError) as caught:
                task.result(timeout=3)
        self.assertIn('已恢复', str(caught.exception))
        self.assertEqual(self.state.groups['GLOBAL']['now'], 'old-global')
        self.assertEqual(self.state.mode, 'rule')
        self.assert_original_config()

    def test_failed_patch_restores_config_mode_and_global_selection(self):
        self.state.fail_patch_once = True
        with self.assertRaises(Exception):
            self.control.set_mode("global")
        self.assert_original_config()
        self.assertEqual(self.state.mode, "rule")
        self.assertEqual(self.state.groups["GLOBAL"]["now"], "old-global")

    def test_failed_mode_verification_restores_config_api_and_selection(self):
        self.state.wrong_mode_after_patch_once = True
        with self.assertRaises(Exception):
            self.control.set_mode("global")
        self.assert_original_config()
        self.assertEqual(self.state.mode, "rule")
        self.assertEqual(self.state.groups["GLOBAL"]["now"], "old-global")

    def test_config_symlink_is_rejected_before_api_mutation(self):
        target = Path(self.directory.name) / "actual.yaml"
        self.config.rename(target)
        self.config.symlink_to(target)
        with self.assertRaises(Exception):
            self.control.set_mode("direct")
        self.assertEqual(target.read_bytes(), self.original)
        self.assertEqual(self.mutations(), [])

    def test_duplicate_top_level_mode_is_rejected_before_api_mutation(self):
        duplicate = self.original + b"mode: global\n"
        self.config.write_bytes(duplicate)
        with self.assertRaises(Exception):
            self.control.set_mode("direct")
        self.assertEqual(self.config.read_bytes(), duplicate)
        self.assertEqual(self.mutations(), [])

    def test_wrong_config_owner_is_rejected_before_api_mutation(self):
        wrong_owner = MODULE.Control(self.api, config_file=self.config, expected_owner=os.getuid() + 1)
        with self.assertRaises(Exception):
            wrong_owner.set_mode("direct")
        self.assert_original_config()
        self.assertEqual(self.mutations(), [])


if __name__ == "__main__":
    unittest.main()
