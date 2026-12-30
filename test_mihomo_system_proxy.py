"""Synthetic GNOME proxy transactions; no real desktop or credentials are used."""

import importlib.util
import json
import os
from pathlib import Path
import socket
import stat
import subprocess
import tempfile
from types import SimpleNamespace
import unittest
from unittest import mock


HELPER = Path(__file__).with_name("mihomo_system_proxy.py")
SPEC = importlib.util.spec_from_file_location("test_proxy_helper", HELPER) if HELPER.exists() else None
MODULE = importlib.util.module_from_spec(SPEC) if SPEC else None
if MODULE is not None:
    SPEC.loader.exec_module(MODULE)

BASE = "org.gnome.system.proxy"
HTTP = BASE + ".http"
HTTPS = BASE + ".https"
SOCKS = BASE + ".socks"
INITIAL = {
    (BASE, "mode"): "auto",
    (BASE, "ignore-hosts"): ["old.example.invalid", "192.168.20.0/24"],
    (BASE, "use-same-proxy"): True,
    (BASE, "autoconfig-url"): "https://example.invalid/old.pac",
    (HTTP, "host"): "old-http.example.invalid",
    (HTTP, "port"): 3128,
    (HTTP, "enabled"): False,
    (HTTP, "use-authentication"): True,
    (HTTP, "authentication-user"): "synthetic-user",
    (HTTP, "authentication-password"): "synthetic-password",
    (HTTPS, "host"): "old-https.example.invalid",
    (HTTPS, "port"): 8443,
    (SOCKS, "host"): "old-socks.example.invalid",
    (SOCKS, "port"): 1080,
}


def variant(value):
    if type(value) is bool:
        return "true" if value else "false"
    if type(value) is int:
        return "uint32 " + str(value)
    if isinstance(value, list) and not value:
        return "@as []"
    return repr(value)


def parse_variant(value):
    import ast
    if value in ("true", "false"):
        return value == "true"
    if value.startswith("uint32 "):
        return int(value[7:])
    if value.startswith("@as "):
        value = value[4:]
    return ast.literal_eval(value)


class Desktop:
    """The subprocess boundary preserves the real get/set state transition."""

    def __init__(self, initial=None):
        self.values = dict(INITIAL if initial is None else initial)
        self.calls = []
        self.fail_set_once = None
        self.fail_on_rollback = None
        self.persistent_failure = None
        self.mismatch_once = None
        self.pending_mismatch = None
        self.unavailable = False

    def run(self, argv, **kwargs):
        self.calls.append((list(argv), dict(kwargs)))
        if self.unavailable:
            return subprocess.CompletedProcess(argv, 1, "", "synthetic-password confidential stderr")
        index = argv.index("/usr/bin/gsettings")
        operation, schema, key = argv[index + 1:index + 4]
        item = (schema, key)
        if key in {"authentication-user", "authentication-password"}:
            raise AssertionError("The adapter touched credentials")
        if operation == "get":
            result = self.values[item]
            if self.pending_mismatch == item:
                self.pending_mismatch = None
                result = 1234
            return subprocess.CompletedProcess(argv, 0, variant(result) + "\n", "")
        if operation != "set" or len(argv) != index + 5:
            raise AssertionError("Unexpected desktop command")
        if self.persistent_failure == item:
            return subprocess.CompletedProcess(argv, 1, "", "synthetic-password confidential stderr")
        if self.fail_set_once == item:
            self.fail_set_once = None
            self.persistent_failure = self.fail_on_rollback
            return subprocess.CompletedProcess(argv, 1, "", "synthetic-password confidential stderr")
        self.values[item] = parse_variant(argv[index + 4])
        if self.mismatch_once == item:
            self.mismatch_once = None
            self.pending_mismatch = item
        return subprocess.CompletedProcess(argv, 0, "", "")


class SystemProxyTests(unittest.TestCase):
    def setUp(self):
        self.assertIsNotNone(MODULE, "The system proxy adapter is not implemented")
        self.temporary = tempfile.TemporaryDirectory()
        self.addCleanup(self.temporary.cleanup)
        self.root = Path(self.temporary.name)
        self.runtime = self.root / "runtime"
        self.runtime.mkdir(mode=0o700)
        self.bus = socket.socket(socket.AF_UNIX)
        self.addCleanup(self.bus.close)
        self.bus.bind(str(self.runtime / "bus"))
        for key, value in [('USER', 'demo-user'), ('USER_HOME', '/home/demo-user')]:
            patch = mock.patch.object(MODULE, key, value)
            patch.start()
            self.addCleanup(patch.stop)
        self.uid_patch = mock.patch.object(MODULE, 'USER_UID', os.getuid())
        self.uid_patch.start()
        self.addCleanup(self.uid_patch.stop)
        self.desktop = Desktop()
        self.state_dir = self.root / "state"
        self.proxy = MODULE.SystemProxy(
            runner=self.desktop.run,
            state_dir=self.state_dir,
            runtime_dir=self.runtime,
            user_lookup=lambda _name: SimpleNamespace(pw_name="demo-user", pw_uid=os.getuid(), pw_dir="/home/demo-user"),
            root_uid=os.getuid(),
            effective_uid=lambda: os.getuid(),
        )

    @property
    def state_file(self):
        return self.state_dir / "system-proxy.json"

    def test_enable_and_disable_restore_auto_settings_without_credentials(self):
        original = dict(self.desktop.values)
        result = self.proxy.set_enabled(True)
        self.assertEqual((result["enabled"], result["available"], result["mode"]), (True, True, "manual"))
        for schema in (HTTP, HTTPS, SOCKS):
            self.assertEqual(self.desktop.values[(schema, "host")], "127.0.0.1")
            self.assertEqual(self.desktop.values[(schema, "port")], 7890)
        self.assertTrue(self.desktop.values[(HTTP, "enabled")])
        self.assertFalse(self.desktop.values[(HTTP, "use-authentication")])
        ignored = self.desktop.values[(BASE, "ignore-hosts")]
        for address in ("localhost", "127.0.0.0/8", "::1", "10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16"):
            self.assertIn(address, ignored)
        stored = self.state_file.read_text()
        self.assertNotIn("synthetic-user", stored)
        self.assertNotIn("synthetic-password", stored)
        self.assertEqual(stat.S_IMODE(self.state_dir.stat().st_mode), 0o700)
        self.assertEqual(stat.S_IMODE(self.state_file.stat().st_mode), 0o600)
        result = self.proxy.set_enabled(False)
        self.assertEqual((result["enabled"], result["available"], result["mode"]), (False, True, "auto"))
        self.assertEqual(self.desktop.values, original)
        self.assertFalse(self.state_file.exists())

    def test_repeat_enable_keeps_the_initial_snapshot(self):
        original = dict(self.desktop.values)
        self.proxy.set_enabled(True)
        snapshot = self.state_file.read_bytes()
        self.proxy.set_enabled(True)
        self.assertEqual(self.state_file.read_bytes(), snapshot)
        self.proxy.set_enabled(False)
        self.assertEqual(self.desktop.values, original)

    def test_disable_restores_a_preexisting_manual_proxy(self):
        self.desktop.values[(BASE, "mode")] = "manual"
        self.desktop.values[(HTTP, "enabled")] = True
        original = dict(self.desktop.values)
        self.proxy.set_enabled(True)
        self.proxy.set_enabled(False)
        self.assertEqual(self.desktop.values, original)

    def test_disable_without_snapshot_preserves_existing_proxy(self):
        original = dict(self.desktop.values)
        result = self.proxy.set_enabled(False)
        self.assertEqual(result["mode"], "auto")
        self.assertEqual(self.desktop.values, original)

    def test_failed_enable_rolls_back_and_removes_new_snapshot(self):
        original = dict(self.desktop.values)
        self.desktop.fail_set_once = (HTTPS, "port")
        with self.assertRaises(MODULE.SystemProxyError) as error:
            self.proxy.set_enabled(True)
        self.assertNotIn("synthetic-password", str(error.exception))
        self.assertNotIn("stderr", str(error.exception))
        self.assertEqual(self.desktop.values, original)
        self.assertFalse(self.state_file.exists())

    def test_readback_mismatch_rolls_back_the_actual_settings(self):
        original = dict(self.desktop.values)
        self.desktop.mismatch_once = (HTTPS, "port")
        with self.assertRaises(MODULE.SystemProxyError):
            self.proxy.set_enabled(True)
        self.assertEqual(self.desktop.values, original)
        self.assertFalse(self.state_file.exists())

    def test_failed_disable_restores_managed_values_and_keeps_snapshot(self):
        self.proxy.set_enabled(True)
        managed = dict(self.desktop.values)
        snapshot = self.state_file.read_bytes()
        self.desktop.fail_set_once = (HTTPS, "port")
        with self.assertRaises(MODULE.SystemProxyError):
            self.proxy.set_enabled(False)
        self.assertEqual(self.desktop.values, managed)
        self.assertEqual(self.state_file.read_bytes(), snapshot)

    def test_unavailable_desktop_is_safe_and_does_not_claim_success(self):
        self.desktop.unavailable = True
        result = self.proxy.status()
        self.assertFalse(result["available"])
        self.assertFalse(result["enabled"])
        self.assertTrue(result["message"])
        self.assertNotIn("synthetic-password", result["message"])
        with self.assertRaises(MODULE.SystemProxyError):
            self.proxy.set_enabled(True)
        self.assertFalse(self.state_file.exists())

    def test_missing_bus_and_wrong_identity_do_not_run_commands(self):
        correct_lookup = self.proxy._user_lookup
        self.proxy._user_lookup = lambda _name: SimpleNamespace(pw_name="other", pw_uid=1000, pw_dir="/home/demo-user")
        self.assertFalse(self.proxy.status()["available"])
        with self.assertRaises(MODULE.SystemProxyError):
            self.proxy.set_enabled(True)
        self.proxy._user_lookup = correct_lookup
        (self.runtime / "bus").unlink()
        self.assertFalse(self.proxy.status()["available"])
        self.assertEqual(self.desktop.calls, [])
        with self.assertRaises(MODULE.SystemProxyError):
            self.proxy.set_enabled(True)
        self.assertEqual(self.desktop.calls, [])

    def test_rollback_attempts_other_keys_when_one_cannot_be_restored(self):
        original = dict(self.desktop.values)
        self.desktop.fail_set_once = (HTTPS, "port")
        self.desktop.fail_on_rollback = (BASE, "ignore-hosts")
        with self.assertRaises(MODULE.SystemProxyError) as error:
            self.proxy.set_enabled(True)
        self.assertNotIn("synthetic-password", str(error.exception))
        for key in ((HTTP, "host"), (HTTP, "port"), (HTTP, "use-authentication"), (BASE, "mode")):
            self.assertEqual(self.desktop.values[key], original[key])
        self.assertTrue(self.state_file.exists())

    def test_temporary_cleanup_failure_raises_a_safe_error(self):
        original = dict(self.desktop.values)
        real_unlink = os.unlink

        def denied_cleanup(filename, *args, **kwargs):
            if str(filename).startswith(".system-proxy-"):
                raise OSError("synthetic-password private failure")
            return real_unlink(filename, *args, **kwargs)

        with mock.patch.object(MODULE.os, "unlink", side_effect=denied_cleanup):
            with self.assertRaises(MODULE.SystemProxyError) as error:
                self.proxy.set_enabled(True)
        self.assertNotIn("synthetic-password", str(error.exception))
        self.assertEqual(self.desktop.values, original)

    def test_commands_use_fixed_user_and_a_clean_environment(self):
        with mock.patch.dict(os.environ, {"LD_PRELOAD": "synthetic-secret", "HTTP_PROXY": "http://bad.invalid"}):
            self.proxy.set_enabled(True)
        for argv, options in self.desktop.calls:
            self.assertEqual(argv[:6], ["/usr/sbin/runuser", "-u", "demo-user", "--", "/usr/bin/env", "-i"])
            self.assertIn("HOME=/home/demo-user", argv)
            self.assertIn("XDG_RUNTIME_DIR=" + str(self.runtime), argv)
            self.assertIn("DBUS_SESSION_BUS_ADDRESS=unix:path=" + str(self.runtime / "bus"), argv)
            self.assertNotIn("LD_PRELOAD", options["env"])
            self.assertNotIn("HTTP_PROXY", options["env"])
            self.assertFalse(options.get("shell", False))

    def test_insecure_state_files_and_directories_are_rejected(self):
        self.proxy.set_enabled(True)
        snapshot = self.state_file.read_bytes()
        for change in ("permission", "symlink", "directory", "large"):
            with self.subTest(change=change):
                self.state_file.unlink()
                if change == "permission":
                    self.state_file.write_bytes(snapshot)
                    self.state_file.chmod(0o644)
                elif change == "symlink":
                    victim = self.root / "victim"
                    victim.write_text("keep me")
                    self.state_file.symlink_to(victim)
                elif change == "directory":
                    self.state_file.mkdir()
                else:
                    self.state_file.write_bytes(b"x" * 65537)
                    self.state_file.chmod(0o600)
                before = dict(self.desktop.values)
                with self.assertRaises(MODULE.SystemProxyError):
                    self.proxy.set_enabled(False)
                self.assertEqual(self.desktop.values, before)
                if change == "symlink":
                    self.assertEqual(victim.read_text(), "keep me")
                if change == "directory":
                    self.state_file.rmdir()
                else:
                    self.state_file.unlink()
                self.state_file.write_bytes(snapshot)
                self.state_file.chmod(0o600)
        self.state_dir.chmod(0o755)
        with self.assertRaises(MODULE.SystemProxyError):
            self.proxy.set_enabled(False)

    def test_wrong_state_owner_is_rejected_before_mutation(self):
        self.proxy.set_enabled(True)
        inode = self.state_file.stat().st_ino
        original_fstat = os.fstat

        def wrong_owner(fd):
            details = original_fstat(fd)
            if details.st_ino == inode:
                changed = list(details)
                changed[4] = details.st_uid + 1
                return os.stat_result(changed)
            return details

        before = dict(self.desktop.values)
        with mock.patch.object(MODULE.os, "fstat", side_effect=wrong_owner):
            with self.assertRaises(MODULE.SystemProxyError):
                self.proxy.set_enabled(False)
        self.assertEqual(self.desktop.values, before)

    def test_malformed_snapshot_is_rejected_without_desktop_changes(self):
        self.proxy.set_enabled(True)
        data = json.loads(self.state_file.read_text())
        data["original"][HTTP + "/authentication-password"] = "synthetic-password"
        self.state_file.write_text(json.dumps(data))
        self.state_file.chmod(0o600)
        before = dict(self.desktop.values)
        with self.assertRaises(MODULE.SystemProxyError):
            self.proxy.set_enabled(False)
        self.assertEqual(self.desktop.values, before)


if __name__ == "__main__":
    unittest.main()
