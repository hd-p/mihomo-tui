import importlib.util
import json
import os
from pathlib import Path
import tempfile
import unittest
import yaml
from unittest import mock


HELPER = Path(__file__).with_name("mihomo-apply-subscription.py")
SPEC = importlib.util.spec_from_file_location("subscription_helper", HELPER) if HELPER.exists() else None
MODULE = importlib.util.module_from_spec(SPEC) if SPEC else None
if MODULE:
    SPEC.loader.exec_module(MODULE)


class SubscriptionTests(unittest.TestCase):
    def setUp(self):
        self.assertIsNotNone(MODULE, "订阅工具尚未实现")

    def test_https_and_wrapped_url_keep_secret_private(self):
        url = "https://example.invalid/sub?token=a%2Bb&name=%E4%B8%AD"
        self.assertEqual(MODULE.parse_subscription_url(url), url)
        for scheme in ("clash", "clashmeta", "flclash"):
            wrapped = scheme + "://install-config?url=" + MODULE.urllib.parse.quote(url, safe="")
            self.assertEqual(MODULE.parse_subscription_url(wrapped), url)

    def test_reject_unsafe_or_ambiguous_urls_without_echoing_secret(self):
        for value in ("", "http://example.invalid/token-secret", "file:///tmp/token-secret", "https://u:p@example.invalid/token-secret", "https://example.invalid/a\nhttps://other.invalid", "clash://install-config?url=https%3A%2F%2Fa.invalid&url=https%3A%2F%2Fb.invalid"):
            with self.subTest(value=value):
                with self.assertRaises(MODULE.SafeError) as caught:
                    MODULE.parse_subscription_url(value)
                self.assertNotIn("token-secret", str(caught.exception))

    def test_file_rejects_symlink_wrong_owner_permissions_and_size(self):
        with tempfile.TemporaryDirectory() as directory:
            target = Path(directory) / "url.txt"
            target.write_text("https://example.invalid/sub\n", encoding="utf-8")
            target.chmod(0o600)
            self.assertEqual(MODULE.read_private_file(target, os.getuid(), 16384), "https://example.invalid/sub\n")
            link = Path(directory) / "link.txt"
            link.symlink_to(target)
            with self.assertRaises(MODULE.SafeError):
                MODULE.read_private_file(link, os.getuid(), 16384)
            with self.assertRaises(MODULE.SafeError):
                MODULE.read_private_file(target, os.getuid() + 1, 16384)
            target.chmod(0o644)
            with self.assertRaises(MODULE.SafeError):
                MODULE.read_private_file(target, os.getuid(), 16384)
            target.chmod(0o600)
            target.write_bytes(b"x" * 16385)
            with self.assertRaises(MODULE.SafeError):
                MODULE.read_private_file(target, os.getuid(), 16384)

    def test_yaml_dynamic_values_use_json_quoting_and_reject_is_default(self):
        secret = "secret-\"quoted\""
        config = MODULE.build_config(secret)
        self.assertNotIn("url:", config)
        self.assertIn("    type: file", config)
        self.assertIn("secret: " + json.dumps(secret, ensure_ascii=False), config)
        self.assertIn("    proxies: [REJECT]", config)
        self.assertIn("    use: [subscription]", config)
        self.assertIn("  - MATCH,PROXY", config)
        self.assertNotIn("DIRECT", config)

    def test_subscription_rebuild_preserves_tun_and_dns_without_old_credentials(self):
        previous = b'''mode: global
secret: old-controller-secret
external-controller: 0.0.0.0:9999
tun:
  enable: true
  device: mihomo-tun
  route-exclude-address: [192.168.0.0/16]
dns:
  enable: true
  listen: 127.0.0.1:1053
  nameserver: [https://dns.alidns.com/dns-query]
'''
        rebuilt = MODULE.build_config("new-local-secret", previous)
        parsed = yaml.safe_load(rebuilt)
        self.assertEqual(parsed["tun"], {
            "enable": True, "device": "mihomo-tun",
            "route-exclude-address": ["192.168.0.0/16"]})
        self.assertEqual(parsed["dns"]["listen"], "127.0.0.1:1053")
        self.assertEqual(parsed["secret"], "new-local-secret")
        self.assertEqual(parsed["external-controller"], "127.0.0.1:9090")
        self.assertNotIn("old-controller-secret", rebuilt)

    def test_invalid_old_network_sections_fail_without_exposing_config(self):
        for previous in (b'tun: [private-secret]', b'dns: private-secret',
                         b'!!python/object:private-secret {}'):
            with self.subTest(previous=previous):
                with self.assertRaises(MODULE.SafeError) as caught:
                    MODULE.build_config("test-secret", previous)
                self.assertNotIn("private-secret", str(caught.exception))

    def test_subscription_download_rejects_non_https_redirects(self):
        redirect = MODULE.HttpsOnlyRedirect()
        request = MODULE.urllib.request.Request("https://example.invalid/sub")
        with self.assertRaises(MODULE.SafeError):
            redirect.redirect_request(request, None, 302, "Found", {}, "http://other.invalid/token-secret")

    def test_provider_directory_cannot_redirect_root_writes_with_symlink(self):
        self.assertTrue(hasattr(MODULE, "open_provider_directory"), "缺少安全的 provider 目录打开操作")
        with tempfile.TemporaryDirectory() as directory:
            state = Path(directory) / "state"
            outside = Path(directory) / "outside"
            state.mkdir()
            outside.mkdir()
            (state / "providers").symlink_to(outside, target_is_directory=True)
            before = outside.stat().st_mode
            with mock.patch.object(MODULE, "STATE_DIR", state):
                with self.assertRaises(MODULE.SafeError):
                    MODULE.open_provider_directory(os.getuid(), os.getgid())
            self.assertEqual(outside.stat().st_mode, before)

    def test_restore_restores_old_bytes_or_removes_only_new_provider(self):
        with tempfile.TemporaryDirectory() as directory:
            path = Path(directory) / "provider.yaml"
            path.write_bytes(b"old private nodes")
            path.chmod(0o600)
            old = MODULE.snapshot(path, 1024)
            path.write_bytes(b"new invalid nodes")
            MODULE.restore(path, old)
            self.assertEqual(path.read_bytes(), b"old private nodes")
            MODULE.restore(path, None)
            self.assertFalse(path.exists())

    def test_provider_nodes_skip_subscription_account_metadata(self):
        payload = {"proxies": [{"name": "剩余流量：24.64 GB", "type": "Trojan"}, {"name": "套餐到期：2027-01-02", "type": "Trojan"}, {"name": "放丢失官网:https://example.invalid", "type": "Trojan"}, {"name": "香港01", "type": "Hysteria2"}]}
        self.assertEqual(MODULE.provider_nodes(payload), ["香港01"])

    def test_provider_nodes_never_select_reject_direct_or_malformed_names(self):
        payload = {"proxies": [{"name": "REJECT"}, {"name": "DIRECT"}, {"name": "usable / 中", "type": "Shadowsocks"}, {"name": "直连", "type": "Direct"}, {"name": "拒绝", "type": "Reject"}, {"name": ""}, {"name": 42}, {"name": "REJECT-DROP"}]}
        self.assertEqual(MODULE.provider_nodes(payload), ["usable / 中"])


if __name__ == "__main__":
    unittest.main()
