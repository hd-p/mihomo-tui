import json
import os
from pathlib import Path
import stat
import tempfile
import unittest

from mihomo_common import SafeError
from mihomo_settings import SettingsStore


class SettingsTests(unittest.TestCase):
    def setUp(self):
        self.temporary = tempfile.TemporaryDirectory()
        self.addCleanup(self.temporary.cleanup)
        self.root = Path(self.temporary.name) / 'state'
        self.store = SettingsStore(root=self.root, expected_uid=os.geteuid())

    def test_secret_persists_privately_and_public_load_masks_it(self):
        self.store.set('control_token', 'super-secret-controller')
        self.assertEqual(self.store.load()['control_token'], '***')
        reopened = SettingsStore(root=self.root, expected_uid=os.geteuid())
        self.assertEqual(reopened.load(include_secrets=True)['control_token'], 'super-secret-controller')
        self.assertEqual(stat.S_IMODE(self.root.stat().st_mode), 0o700)
        self.assertEqual(stat.S_IMODE((self.root / 'settings.json').stat().st_mode), 0o600)

    def test_invalid_values_do_not_replace_previous_settings(self):
        self.store.set('test_concurrency', 6)
        for key, value in [('test_concurrency', 0), ('test_concurrency', True),
                           ('test_timeout_ms', 0), ('refresh_seconds', 0),
                           ('language', 'xx'), ('theme', 'neon'), ('accent', 'red'),
                           ('test_url', 'file:///secret'), ('control_url', 'http://user:pass@localhost'),
                           ('stats_timezone', 'nonexistent/timezone'), ('log_follow', 'true'),
                           ('stats_minute_days', 0), ('unknown_key', 'x')]:
            with self.subTest(key=key, value=value), self.assertRaises(SafeError):
                self.store.set(key, value)
        self.assertEqual(self.store.load()['test_concurrency'], 6)

    def test_set_returns_public_values_and_preserves_other_choices(self):
        self.store.set('language', 'en')
        self.store.set('theme', 'light')
        public = self.store.set('control_token', 'another-secret')
        self.assertEqual(public['language'], 'en')
        self.assertEqual(public['theme'], 'light')
        self.assertNotIn('another-secret', json.dumps(public))

    def test_defaults_are_independent_and_include_manual_updates(self):
        first = self.store.defaults()
        first['language'] = 'en'
        self.assertEqual(self.store.load()['language'], 'zh')
        self.assertEqual(self.store.load()['auto_update_seconds'], 0)
        self.assertEqual(self.store.load()['test_concurrency'], 4)
        self.assertEqual(self.store.load()['control_token'], '')

    def test_symlink_and_public_state_files_are_rejected(self):
        self.store.set('language', 'en')
        path = self.root / 'settings.json'
        path.chmod(0o644)
        with self.assertRaises(SafeError):
            self.store.load()
        path.unlink()
        outside = Path(self.temporary.name) / 'outside'
        outside.write_text('{}')
        path.symlink_to(outside)
        with self.assertRaises(SafeError):
            self.store.set('language', 'zh')
        self.assertEqual(outside.read_text(), '{}')

    def test_corrupt_file_is_reported_without_contents(self):
        self.store.set('language', 'en')
        path = self.root / 'settings.json'
        path.write_text('password: cannot-appear-in-error')
        with self.assertRaises(SafeError) as caught:
            self.store.load()
        self.assertNotIn('cannot-appear-in-error', str(caught.exception))


if __name__ == '__main__':
    unittest.main()
