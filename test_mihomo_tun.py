"""Synthetic TUN transactions: temporary paths, fake systemd and fake controller."""

import importlib.util
import os
from pathlib import Path
import stat
import tempfile
import unittest
from unittest import mock
import yaml


SOURCE = Path(__file__).with_name("mihomo_tun.py")
SPEC = importlib.util.spec_from_file_location("tun_helper_test", SOURCE) if SOURCE.exists() else None
MODULE = importlib.util.module_from_spec(SPEC) if SPEC else None
if MODULE is not None:
    SPEC.loader.exec_module(MODULE)


class Clock:
    def __init__(self): self.now = 1000.0
    def __call__(self): return self.now
    def sleep(self, seconds): self.now += seconds


class Api:
    def __init__(self): self.enabled = False; self.calls = []
    def request(self, method, path, payload=None, timeout=1):
        self.calls.append((method, path, payload))
        if method != "GET" or path != "/configs":
            raise AssertionError("TUN helper must not change node selection or forwarding mode")
        return {"tun": {"enable": self.enabled}, "mode": "rule"}


class Runner:
    def __init__(self, api, paths):
        self.api = api; self.paths = paths; self.calls = []
        self.fail_validation = False; self.fail_timer = False
        self.fail_restart_once = False; self.fail_interface_once = False
        self.timer_exists = False; self.timer_collect = False
    def __call__(self, command, timeout=30):
        self.calls.append(list(command))
        if "-t" in command:
            return not self.fail_validation
        if command[0] == "systemd-run":
            if self.fail_timer or self.timer_exists:
                return False
            self.timer_exists = True; self.timer_collect = "--collect" in command
            return True
        if command[:2] == ["systemctl", "stop"] and self.timer_collect:
            self.timer_exists = False
        if command[:2] == ["systemctl", "restart"]:
            if self.fail_restart_once:
                self.fail_restart_once = False
                return False
            document = yaml.safe_load(self.paths["config"].read_text())
            self.api.enabled = bool(document.get("tun", {}).get("enable", False))
            interface = self.paths["interface_dir"] / "mihomo-tun"
            if self.api.enabled and self.fail_interface_once:
                self.fail_interface_once = False
            elif self.api.enabled:
                interface.mkdir(exist_ok=True)
            elif interface.exists():
                interface.rmdir()
        return True


class TunTests(unittest.TestCase):
    def setUp(self):
        self.assertIsNotNone(MODULE, "mihomo_tun.py 尚未实现")
        self.directory = tempfile.TemporaryDirectory()
        self.addCleanup(self.directory.cleanup)
        base = Path(self.directory.name)
        self.paths = {"config": base / "etc/config.yaml", "state_dir": base / "private/tun",
                      "dropin": base / "systemd/mihomo.service.d/30-menu-tun.conf",
                      "device": base / "dev/tun", "interface_dir": base / "interfaces",
                      "core": base / "bin/mihomo", "rollback_script": base / "bin/mihomo-tun-rollback",
                      "lock": base / "lock"}
        for key in ("config", "device", "core", "rollback_script"):
            self.paths[key].parent.mkdir(parents=True, exist_ok=True)
        self.paths["interface_dir"].mkdir()
        for key in ("device", "core", "rollback_script"):
            self.paths[key].write_text("synthetic only")
        self.original = ("# preserve this complete baseline on rollback\nmode: rule\n"
                         "mixed-port: 7890\nsecret: FAKE_SECRET_NEVER_PRINT\n"
                         "external-controller: 127.0.0.1:9090\nproxy-groups:\n"
                         "  - name: PROXY\n    type: select\n    proxies: [node-one]\n"
                         "rules: [MATCH,PROXY]\n").encode()
        self.paths["config"].write_bytes(self.original)
        self.paths["config"].chmod(0o640)
        self.info = self.paths["config"].stat()
        self.clock = Clock(); self.api = Api(); self.runner = Runner(self.api, self.paths)
        self.manager = MODULE.TunManager(self.api, runner=self.runner, clock=self.clock,
                                        sleep=self.clock.sleep, paths=self.paths,
                                        expected_uid=os.getuid(), expected_gid=os.getgid(),
                                        ready_timeout=1, rollback_seconds=90)

    def assert_baseline(self):
        self.assertEqual(self.paths["config"].read_bytes(), self.original)
        info = self.paths["config"].stat()
        self.assertEqual((info.st_uid, info.st_gid, stat.S_IMODE(info.st_mode)),
                         (self.info.st_uid, self.info.st_gid, 0o640))
        self.assertFalse(self.paths["dropin"].exists())
        self.assertFalse(self.manager.status()["enabled"])
        self.assertFalse(self.manager.status()["pending"])
        self.assertFalse((self.paths["state_dir"] / "pending.json").exists())
        self.assertNotIn("FAKE_SECRET_NEVER_PRINT", " ".join(" ".join(cmd) for cmd in self.runner.calls))

    def test_read_status_and_prepare_before_toggle_make_no_changes(self):
        before = self.manager.status()
        self.assertEqual(before, {"enabled": False, "pending": False, "remaining": 0, "available": True})
        self.assertEqual(self.manager.prepare(), before)
        self.assertEqual(self.runner.calls, [])
        self.assertFalse(self.paths["state_dir"].exists())
        self.assert_baseline()

    def test_enable_excludes_ssh_and_lan_and_arms_rollback_before_restart(self):
        result = self.manager.set_enabled(True)
        self.assertTrue(result["enabled"]); self.assertTrue(result["pending"])
        self.assertEqual(result["remaining"], 90)
        current = yaml.safe_load(self.paths["config"].read_text())
        original = yaml.safe_load(self.original)
        self.assertEqual({key: value for key, value in current.items() if key not in {"tun", "dns"}}, original)
        tun = current["tun"]
        self.assertEqual(tun["stack"], "system"); self.assertEqual(tun["device"], "mihomo-tun")
        self.assertTrue(tun["auto-route"]); self.assertTrue(tun["auto-detect-interface"])
        self.assertFalse(tun["strict-route"])
        self.assertEqual(tun.get("dns-hijack"), ["any:53", "tcp://any:53"])
        required = {"10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16", "127.0.0.0/8",
                    "169.254.0.0/16", "::1/128", "fc00::/7", "fe80::/10", "192.168.0.0/16"}
        self.assertTrue(required.issubset(set(tun["route-exclude-address"])))
        self.assertEqual(current["dns"]["listen"], "127.0.0.1:1053")
        self.assertEqual(current["dns"]["enhanced-mode"], "redir-host")
        self.assertTrue(current["dns"]["proxy-server-nameserver"])
        dropin = self.paths["dropin"].read_text()
        self.assertIn("CAP_NET_ADMIN CAP_NET_RAW", dropin)
        self.assertIn("RestrictAddressFamilies=AF_INET AF_INET6 AF_UNIX AF_NETLINK", dropin)
        self.assertNotIn("User=", dropin); self.assertNotIn("NoNewPrivileges", dropin)
        schedule = next(index for index, cmd in enumerate(self.runner.calls) if cmd[0] == "systemd-run")
        restart = next(index for index, cmd in enumerate(self.runner.calls) if cmd[:2] == ["systemctl", "restart"])
        self.assertLess(schedule, restart)
        self.assertTrue(any("--on-active=90s" in cmd for cmd in self.runner.calls))
        self.assertEqual(stat.S_IMODE(self.paths["state_dir"].stat().st_mode), 0o700)
        for filename in ("pending.json", "original-config.yaml"):
            self.assertEqual(stat.S_IMODE((self.paths["state_dir"] / filename).stat().st_mode), 0o600)

    def test_existing_dns_is_preserved_on_enable(self):
        original = yaml.safe_load(self.original)
        original["dns"] = {"enable": False, "nameserver": ["192.168.1.1"], "custom": "keep"}
        self.paths["config"].write_text(yaml.safe_dump(original))
        self.manager.set_enabled(True)
        current = yaml.safe_load(self.paths["config"].read_text())
        self.assertEqual(current["dns"], original["dns"])
        self.assertNotIn("dns-hijack", current["tun"])

    def test_confirmation_cancels_timer_then_off_preserves_later_mode_and_nodes(self):
        self.manager.set_enabled(True)
        result = self.manager.confirm()
        self.assertTrue(result["enabled"]); self.assertFalse(result["pending"])
        self.assertFalse((self.paths["state_dir"] / "pending.json").exists())
        current = yaml.safe_load(self.paths["config"].read_text())
        current["mode"] = "direct"; current["proxy-groups"][0]["proxies"] = ["new-node"]
        self.paths["config"].write_text(yaml.safe_dump(current))
        self.manager.set_enabled(False)
        current = yaml.safe_load(self.paths["config"].read_text())
        self.assertEqual(current["mode"], "direct")
        self.assertEqual(current["proxy-groups"][0]["proxies"], ["new-node"])
        self.assertNotIn("dns", current); self.assertFalse(current.get("tun", {}).get("enable", False))
        self.assertFalse(self.paths["dropin"].exists())
        self.assertFalse(self.manager.status()["pending"])

    def test_expired_pending_rolls_back_complete_original_files(self):
        self.paths["dropin"].parent.mkdir(mode=0o755, parents=True)
        original_dropin = b"[Service]\n# previous settings must survive\n"
        self.paths["dropin"].write_bytes(original_dropin); self.paths["dropin"].chmod(0o644)
        self.manager.set_enabled(True); self.clock.now += 91
        self.assertEqual(self.manager.status()["remaining"], 0)
        self.manager.rollback(pending_only=True)
        self.assertEqual(self.paths["config"].read_bytes(), self.original)
        self.assertEqual(self.paths["dropin"].read_bytes(), original_dropin)
        self.assertEqual(stat.S_IMODE(self.paths["dropin"].stat().st_mode), 0o644)
        self.assertFalse(self.manager.status()["pending"])
        self.assertFalse(self.manager.status()["enabled"])

    def test_validation_failure_leaves_no_tun_capabilities_or_pending_state(self):
        self.runner.fail_validation = True
        with self.assertRaises(MODULE.SafeError) as caught:
            self.manager.set_enabled(True)
        self.assertNotIn("FAKE_SECRET", str(caught.exception))
        self.assert_baseline()

    def test_timer_failure_never_changes_service_or_network_config(self):
        self.runner.fail_timer = True
        with self.assertRaises(MODULE.SafeError): self.manager.set_enabled(True)
        self.assertFalse(any(cmd[:2] == ["systemctl", "restart"] for cmd in self.runner.calls))
        self.assert_baseline()

    def test_restart_failure_restores_original_config_and_capabilities(self):
        self.runner.fail_restart_once = True
        with self.assertRaises(MODULE.SafeError): self.manager.set_enabled(True)
        self.assert_baseline()

    def test_missing_interface_rolls_back_without_leaving_pending_or_caps(self):
        self.runner.fail_interface_once = True
        with self.assertRaises(MODULE.SafeError): self.manager.set_enabled(True)
        self.assert_baseline()

    def test_expired_confirmation_restores_off_and_reports_failure(self):
        self.manager.set_enabled(True); self.clock.now += 91
        with self.assertRaises(MODULE.SafeError): self.manager.confirm()
        self.assert_baseline()

    def test_confirmation_record_failure_does_not_leave_unguarded_tun(self):
        self.manager.set_enabled(True)
        original_replace = MODULE.os.replace
        def fail_confirmation(source, destination):
            if Path(source).name == "pending.json" and Path(destination).name == "confirmed.json":
                raise OSError("synthetic storage failure")
            return original_replace(source, destination)
        with mock.patch.object(MODULE.os, "replace", side_effect=fail_confirmation):
            with self.assertRaises(MODULE.SafeError): self.manager.confirm()
        self.assert_baseline()

    def test_controller_outage_does_not_report_existing_tun_interface_as_off(self):
        self.manager.set_enabled(True)
        with mock.patch.object(self.api, "request", side_effect=RuntimeError("synthetic outage")):
            self.assertTrue(self.manager.status()["enabled"])

    def test_confirmed_tun_can_be_disabled_during_controller_outage_without_reenabling(self):
        self.manager.set_enabled(True); self.manager.confirm()
        before_restarts = sum(cmd[:2] == ["systemctl", "restart"] for cmd in self.runner.calls)
        with mock.patch.object(self.api, "request", side_effect=RuntimeError("synthetic outage")):
            try:
                result = self.manager.set_enabled(False)
            except MODULE.SafeError:
                self.fail("控制器掉线时应以已验证配置和网卡状态完成关闭，不应重新启用 TUN")
            self.assertFalse(result["enabled"]); self.assertFalse(result["pending"])
            self.assertFalse(self.manager.status()["enabled"])
        self.assertFalse(self.api.enabled)
        self.assertFalse((self.paths["interface_dir"] / "mihomo-tun").exists())
        self.assertFalse(self.paths["dropin"].exists())
        self.assertFalse((self.paths["state_dir"] / "confirmed.json").exists())
        self.assertEqual(sum(cmd[:2] == ["systemctl", "restart"] for cmd in self.runner.calls),
                         before_restarts + 1, "关闭成功后不能再次重启恢复 TUN-on")
        current = yaml.safe_load(self.paths["config"].read_text())
        self.assertEqual(current, yaml.safe_load(self.original))

    def test_pending_tun_rollback_during_controller_outage_restores_complete_baseline(self):
        self.manager.set_enabled(True)
        before_restarts = sum(cmd[:2] == ["systemctl", "restart"] for cmd in self.runner.calls)
        with mock.patch.object(self.api, "request", side_effect=RuntimeError("synthetic outage")):
            try:
                result = self.manager.rollback()
            except MODULE.SafeError:
                self.fail("控制器掉线时主动回滚应仍能恢复完整原配置并清除 pending 状态")
            self.assertFalse(result["enabled"]); self.assertFalse(result["pending"])
            self.assert_baseline()
        self.assertFalse(self.api.enabled)
        self.assertFalse((self.paths["interface_dir"] / "mihomo-tun").exists())
        self.assertFalse(self.runner.timer_exists)
        self.assertEqual(sum(cmd[:2] == ["systemctl", "restart"] for cmd in self.runner.calls),
                         before_restarts + 1)

    def test_timer_units_can_be_reused_after_enable_confirm_and_off(self):
        self.manager.set_enabled(True); self.manager.confirm(); self.manager.set_enabled(False)
        try:
            result = self.manager.set_enabled(True)
        except MODULE.SafeError:
            self.fail("确认并关闭后，应可以再次创建回滚定时器并启用 TUN")
        self.assertTrue(result["enabled"]); self.assertTrue(result["pending"])
        self.assertEqual(sum(cmd[0] == "systemd-run" for cmd in self.runner.calls), 2)

    def test_config_symlink_is_rejected_before_any_systemd_command(self):
        actual = self.paths["config"].with_name("actual.yaml")
        self.paths["config"].rename(actual); self.paths["config"].symlink_to(actual)
        with self.assertRaises(MODULE.SafeError): self.manager.set_enabled(True)
        self.assertEqual(actual.read_bytes(), self.original)
        self.assertEqual(self.runner.calls, [])


if __name__ == "__main__": unittest.main()
