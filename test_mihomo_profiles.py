import copy
import json
import os
from pathlib import Path
import stat
import tarfile
import tempfile
import unittest
from unittest.mock import patch
import yaml

from mihomo_common import SafeError
from mihomo_profiles import ProfileManager
from mihomo_settings import SettingsStore


FULL = '''# preserve this subscription exactly
mixed-port: 7890
allow-lan: false
bind-address: 127.0.0.1
mode: rule
external-controller: 127.0.0.1:9090
secret: controller-secret
tun:
  enable: false
proxies:
  - name: Hong Kong
    type: ss
    server: proxy.example
    port: 443
    cipher: aes-128-gcm
    password: node-secret
proxy-groups:
  - name: Streaming
    type: select
    proxies: [Hong Kong, DIRECT]
  - name: Fallback
    type: fallback
    proxies: [Hong Kong]
    url: https://www.gstatic.com/generate_204
    interval: 300
rules:
  - DOMAIN-SUFFIX,example.org,Streaming
  - MATCH,DIRECT
rule-providers:
  ads:
    type: file
    behavior: domain
    path: /var/lib/mihomo/rules/ads.yaml
'''
NODES = '''proxies:
  - name: Tokyo
    type: ss
    server: node.example
    port: 443
    cipher: aes-128-gcm
    password: do-not-display
'''


class FakeCore:
    def __init__(self, content=FULL):
        self.secret = 'controller-secret'
        self.document = yaml.safe_load(content)
        self.selected = {'Streaming': 'Hong Kong'}
        self.fail_next_load = False
        self.reject_readback = False
        self.loads = []

    def request(self, method, path, payload=None, timeout=7):
        if method == 'PUT' and path.split('?', 1)[0] == '/configs':
            text = payload.get('payload')
            if text is None:
                text = Path(payload['path']).read_text()
            self.loads.append(text)
            self.document = yaml.safe_load(text)
            if self.fail_next_load:
                self.fail_next_load = False
                raise RuntimeError('https://private.example/?token=do-not-display')
            return {}
        if method == 'PATCH' and path == '/configs':
            self.document.update(payload)
            return {}
        if method == 'GET' and path == '/configs':
            result = {k: copy.deepcopy(v) for k, v in self.document.items()
                      if k not in {'proxies', 'proxy-groups', 'rules', 'rule-providers', 'secret'}}
            result.setdefault('mode', 'rule')
            if self.reject_readback and len(self.loads) == 1:
                result['mode'] = 'unknown'
            return result
        if method == 'GET' and path == '/proxies':
            proxies = {p['name']: dict(p) for p in self.document.get('proxies', [])}
            for group in self.document.get('proxy-groups', []):
                names = group.get('proxies', [])
                proxies[group['name']] = {'type': group['type'], 'all': names,
                                          'now': self.selected.get(group['name'], names[0] if names else '')}
            return {'proxies': proxies}
        if method == 'GET' and path == '/rules':
            return {'rules': [{'payload': rule} for rule in self.document.get('rules', [])]}
        if method == 'PUT' and path.startswith('/proxies/'):
            from urllib.parse import unquote
            self.selected[unquote(path[len('/proxies/'):])] = payload['name']
            return {}
        raise AssertionError((method, path))


class ProfilesTests(unittest.TestCase):
    def setUp(self):
        self.temporary = tempfile.TemporaryDirectory()
        self.addCleanup(self.temporary.cleanup)
        self.directory = Path(self.temporary.name)
        self.root = self.directory / 'state'
        self.config = self.directory / 'active.yaml'
        self.config.write_text(FULL)
        self.config.chmod(0o640)
        self.lock = self.directory / 'apply.lock'
        self.core = FakeCore()
        self.validation_fails = False

        def runner(command, timeout=30):
            candidate = Path(command[command.index('-f') + 1])
            document = yaml.safe_load(candidate.read_text())
            return not self.validation_fails and isinstance(document, dict)

        self.manager = ProfileManager(self.core, root=self.root, config_file=self.config,
                                      runner=runner, expected_uid=os.geteuid(), lock_file=self.lock)
        self.manager.tun_state_dir = self.directory / 'tun'

    def add(self, name='Imported', text=FULL):
        source = self.directory / (name.replace(' ', '_') + '.yaml')
        source.write_text(text)
        source.chmod(0o600)
        return self.manager.add_local(name, source)

    def test_bootstrap_archives_without_loading_or_rewriting_existing_config(self):
        before = self.config.read_bytes()
        result = self.manager.bootstrap()
        self.assertTrue(result['active'])
        self.assertEqual(self.config.read_bytes(), before)
        self.assertEqual(self.core.loads, [])
        self.assertEqual(len(self.manager.list()), 1)

    def test_invalid_current_yaml_allows_archive_import_without_rewriting_it(self):
        broken = b'mixed-port: [\n'
        self.config.write_bytes(broken)
        candidates = []

        def validate(command, timeout=30):
            candidate = Path(command[command.index('-f') + 1])
            candidates.append(yaml.safe_load(candidate.read_text()))
            return True

        self.manager.runner = validate
        profile = self.add(text=NODES)
        self.assertFalse(profile['active'])
        self.assertEqual(self.manager._raw(profile['id']), NODES.encode())
        self.assertEqual(self.config.read_bytes(), broken)
        self.assertEqual(self.core.loads, [])
        self.assertEqual(candidates[0]['external-controller'], '127.0.0.1:9090')
        self.assertEqual(candidates[0]['mixed-port'], 7890)
        self.assertIs(candidates[0]['allow-lan'], False)
        self.assertEqual(candidates[0]['bind-address'], '127.0.0.1')
        self.assertIs(candidates[0]['tun']['enable'], False)
        self.assertEqual(candidates[0]['secret'], 'controller-secret')

    def test_missing_current_allows_local_and_url_archive_import_without_creating_it(self):
        self.config.unlink()
        local = self.add(text=NODES)
        with patch('mihomo_profiles.download_subscription', return_value=NODES.encode()):
            remote = self.manager.add_url('Remote', 'https://private.example/?token=secret-token')
        self.assertFalse(local['active'])
        self.assertFalse(remote['active'])
        self.assertFalse(self.config.exists())
        self.assertEqual(self.core.loads, [])
        self.assertEqual(len(self.manager.list()), 2)

    def test_current_symlink_still_blocks_archive_import(self):
        target = self.directory / 'real-current.yaml'
        self.config.rename(target)
        self.config.symlink_to(target)
        with self.assertRaises(SafeError):
            self.add(text=NODES)
        self.assertTrue(self.config.is_symlink())
        self.assertEqual(target.read_text(), FULL)
        self.assertEqual(self.manager.list(), [])

    def test_unsafe_current_permissions_still_block_archive_import(self):
        self.config.write_text('mixed-port: [\n')
        self.config.chmod(0o666)
        with self.assertRaises(SafeError):
            self.add(text=NODES)
        self.assertEqual(self.manager.list(), [])

    def test_nonactive_edit_can_archive_when_current_yaml_is_invalid(self):
        profile = self.add()
        broken = b'mixed-port: [\n'
        self.config.write_bytes(broken)
        self.manager.edit(profile['id'], NODES)
        self.assertEqual(self.manager._raw(profile['id']), NODES.encode())
        self.assertEqual(self.config.read_bytes(), broken)
        self.assertEqual(self.core.loads, [])

    def test_nonactive_edit_can_archive_when_current_file_is_missing(self):
        profile = self.add()
        self.config.unlink()
        self.manager.edit(profile['id'], NODES)
        self.assertEqual(self.manager._raw(profile['id']), NODES.encode())
        self.assertFalse(self.config.exists())
        self.assertEqual(self.core.loads, [])

    def test_switch_still_rejects_invalid_or_missing_current_file(self):
        profile = self.add(text=NODES)
        broken = b'mixed-port: [\n'
        self.config.write_bytes(broken)
        with self.assertRaises(SafeError):
            self.manager.switch(profile['id'])
        self.assertEqual(self.config.read_bytes(), broken)
        self.config.unlink()
        with self.assertRaises(SafeError):
            self.manager.switch(profile['id'])
        self.assertFalse(self.config.exists())
        self.assertFalse(self.manager.summary(profile['id'])['active'])
        self.assertEqual(self.core.loads, [])

    def test_bootstrap_file_provider_update_keeps_wrapper_and_absolute_path(self):
        provider = self.directory / 'subscription.yaml'
        provider.write_text(NODES)
        provider.chmod(0o600)
        wrapper = FULL.replace('proxies:\n  - name: Hong Kong\n    type: ss\n    server: proxy.example\n    port: 443\n    cipher: aes-128-gcm\n    password: node-secret\n',
                               'proxy-providers:\n  subscription:\n    type: file\n    path: ' + str(provider) + '\n')
        self.config.write_text(wrapper)
        self.core.document = yaml.safe_load(wrapper)
        self.manager.provider_file = provider
        source = self.directory / 'subscription-url.txt'
        source.write_text('https://private.example/?token=provider-secret')
        source.chmod(0o600)
        self.manager.subscription_file = source
        self.manager.subscription_uid = os.geteuid()
        profile = self.manager.bootstrap()
        with patch('mihomo_profiles.download_subscription', return_value=NODES.replace('Tokyo', 'Paris').encode()):
            self.manager.update(profile['id'])
        self.assertEqual(yaml.safe_load(self.config.read_text())['proxy-providers']['subscription']['path'], str(provider))
        self.assertEqual(yaml.safe_load(self.config.read_text())['rules'], ['DOMAIN-SUFFIX,example.org,Streaming', 'MATCH,DIRECT'])
        self.assertIn('Paris', provider.read_text())
        self.assertNotIn('provider-secret', json.dumps(self.manager.summary(profile['id'])))
        self.manager.bootstrap()
        self.assertEqual(len(self.manager.list()), 1)

    def test_complete_rules_groups_and_absolute_provider_paths_are_preserved(self):
        profile = self.add()
        self.manager.switch(profile['id'])
        loaded = self.config.read_text()
        original = yaml.safe_load(FULL)
        candidate = yaml.safe_load(loaded)
        for key in ('rules', 'proxy-groups', 'rule-providers', 'proxies'):
            self.assertEqual(candidate[key], original[key])
        self.assertIn('# preserve this subscription exactly', loaded)
        self.assertEqual(self.manager.summary(profile['id'])['defaults_added'], [])

    def test_node_only_subscription_gets_explicit_default_group_and_rule(self):
        profile = self.add(text=NODES)
        self.manager.switch(profile['id'])
        document = yaml.safe_load(self.config.read_text())
        self.assertEqual(document['rules'], ['MATCH,PROXY'])
        self.assertEqual(document['proxy-groups'][0]['proxies'], ['Tokyo', 'DIRECT'])
        self.assertEqual(set(self.manager.summary(profile['id'])['defaults_added']), {'proxy-groups', 'rules'})

    def test_missing_rules_in_complete_configuration_are_not_replaced(self):
        partial = FULL.replace('rules:\n  - DOMAIN-SUFFIX,example.org,Streaming\n  - MATCH,DIRECT\n', '')
        profile = self.add(text=partial)
        self.manager.switch(profile['id'])
        self.assertNotIn('rules', yaml.safe_load(self.config.read_text()))

    def test_invalid_core_candidate_keeps_file_runtime_and_active_metadata(self):
        original = self.manager.bootstrap()['id']
        imported = self.add(text=NODES)
        self.validation_fails = True
        with self.assertRaises(SafeError):
            self.manager.switch(imported['id'])
        self.assertEqual(self.config.read_text(), FULL)
        self.assertEqual(self.core.document['rules'], ['DOMAIN-SUFFIX,example.org,Streaming', 'MATCH,DIRECT'])
        self.assertTrue(next(p for p in self.manager.list() if p['id'] == original)['active'])

    def test_loading_failure_rolls_back_file_runtime_metadata_and_selection(self):
        original = self.manager.bootstrap()['id']
        imported = self.add(text=NODES)
        self.core.fail_next_load = True
        with self.assertRaises(SafeError) as caught:
            self.manager.switch(imported['id'])
        self.assertNotIn('do-not-display', str(caught.exception))
        self.assertEqual(self.config.read_text(), FULL)
        self.assertEqual(self.core.document['rules'], ['DOMAIN-SUFFIX,example.org,Streaming', 'MATCH,DIRECT'])
        self.assertEqual(self.core.selected['Streaming'], 'Hong Kong')
        self.assertTrue(next(p for p in self.manager.list() if p['id'] == original)['active'])

    def test_readback_failure_rolls_back(self):
        self.manager.bootstrap()
        imported = self.add(text=NODES)
        self.core.reject_readback = True
        with self.assertRaises(SafeError):
            self.manager.switch(imported['id'])
        self.assertEqual(self.config.read_text(), FULL)

    def test_tun_in_file_runtime_or_pending_record_blocks_switch(self):
        self.manager.bootstrap()
        imported = self.add(text=NODES)
        for source in ('file', 'runtime', 'pending'):
            with self.subTest(source=source):
                self.config.write_text(FULL.replace('enable: false', 'enable: true') if source == 'file' else FULL)
                self.core.document['tun']['enable'] = source == 'runtime'
                if source == 'pending':
                    self.manager.tun_state_dir.mkdir(mode=0o700)
                    pending = self.manager.tun_state_dir / 'pending.json'
                    pending.write_text('{}')
                    pending.chmod(0o600)
                with self.assertRaises(SafeError):
                    self.manager.switch(imported['id'])
        self.assertEqual(self.core.loads, [])

    def test_active_deletion_requires_and_switches_to_replacement(self):
        original = self.manager.bootstrap()['id']
        replacement = self.add(text=NODES)['id']
        with self.assertRaises(SafeError):
            self.manager.delete(original)
        self.manager.delete(original, replacement=replacement)
        profiles = self.manager.list()
        self.assertEqual(len(profiles), 1)
        self.assertEqual(profiles[0]['id'], replacement)
        self.assertTrue(profiles[0]['active'])

    def test_rename_and_metadata_do_not_disclose_subscription_secrets(self):
        with patch('mihomo_profiles.download_subscription', return_value=NODES.encode()):
            profile = self.manager.add_url('Remote', 'https://private.example/path/private?token=secret-token')
        self.manager.rename(profile['id'], 'Daily')
        self.manager.update_metadata(profile['id'], interval_seconds=600)
        public = self.manager.summary(profile['id'])
        self.assertEqual(public['name'], 'Daily')
        self.assertEqual(public['interval_seconds'], 600)
        encoded = json.dumps(public, ensure_ascii=False)
        self.assertNotIn('secret-token', encoded)
        self.assertNotIn('do-not-display', encoded)
        self.assertNotIn('/path/private', encoded)

    def test_recorded_selection_is_restored_after_switching_back(self):
        first = self.manager.bootstrap()
        self.core.selected['Streaming'] = 'DIRECT'
        self.manager.record_selection('Streaming', 'DIRECT')
        second = self.add(text=NODES)
        self.manager.switch(second['id'])
        self.core.selected['Streaming'] = 'Hong Kong'
        self.manager.switch(first['id'])
        self.assertEqual(self.core.selected['Streaming'], 'DIRECT')

    def test_selection_record_does_not_move_to_a_new_active_profile(self):
        first = self.manager.bootstrap()
        self.manager.record_selection('Streaming', 'Hong Kong', expected_profile_id=first['id'])
        second = self.add(name='Second')
        self.manager.switch(second['id'])
        self.core.selected['Streaming'] = 'DIRECT'
        before = self.manager.index_file.read_bytes()
        try:
            self.manager.record_selection('Streaming', 'DIRECT', expected_profile_id=first['id'])
        except SafeError:
            pass
        else:
            self.fail('selection recording must reject a changed active profile')
        self.assertEqual(self.manager.index_file.read_bytes(), before)
        self.assertEqual(self.manager.summary(second['id'])['selections'], {})

    def test_selection_record_rejects_a_later_choice_from_another_client(self):
        self.manager.bootstrap()
        before = self.manager.index_file.read_bytes()
        self.core.selected['Streaming'] = 'DIRECT'
        with self.assertRaises(SafeError):
            self.manager.record_selection('Streaming', 'Hong Kong')
        self.assertEqual(self.manager.index_file.read_bytes(), before)

    def test_download_subscription_preserves_only_parsed_quota_numbers(self):
        from mihomo_profiles import download_subscription

        class Response:
            headers = {'subscription-userinfo': 'upload=10; download=20; total=100; expire=1800000000; token=private-header'}

            def __init__(self):
                import io
                self.stream = io.BytesIO(NODES.encode())

            def geturl(self):
                return 'https://private.example/?token=secret-token'

            def read(self, count):
                return self.stream.read(count)

            def __enter__(self):
                return self

            def __exit__(self, *args):
                return False

        class Opener:
            def open(self, request, timeout):
                return Response()

        with patch('mihomo_profiles.urllib.request.build_opener', return_value=Opener()):
            downloaded = download_subscription('https://private.example/?token=secret-token')
        with patch('mihomo_profiles.download_subscription', return_value=downloaded):
            profile = self.manager.add_url('Remote', 'https://private.example/?token=secret-token')
        info = profile['subscription_info']
        self.assertEqual(info['upload'], 10)
        self.assertEqual(info['download'], 20)
        self.assertEqual(info['used'], 30)
        self.assertEqual(info['remaining'], 70)
        self.assertEqual(info['expire'], 1800000000)
        self.assertNotIn('private-header', json.dumps(profile))

    def test_restore_only_settings_does_not_change_core_or_profile(self):
        original = self.manager.bootstrap()
        settings = SettingsStore(root=self.root)
        settings.set('language', 'en')
        backup = Path(self.manager.backup()['path'])
        other = self.add(text=NODES)
        self.manager.switch(other['id'])
        before = self.config.read_bytes()
        settings.set('language', 'zh')
        self.manager.restore(backup, include_profiles=False, include_stats=False)
        self.assertEqual(self.config.read_bytes(), before)
        self.assertEqual(settings.load()['language'], 'en')
        self.assertTrue(next(p for p in self.manager.list() if p['id'] == other['id'])['active'])

    def test_stats_backup_and_restore_use_live_database_connections(self):
        import sqlite3
        self.manager.bootstrap()
        db = self.root / 'traffic.sqlite3'
        connection = sqlite3.connect(db)
        self.addCleanup(connection.close)
        db.chmod(0o600)
        connection.execute('PRAGMA journal_mode=WAL')
        connection.execute('CREATE TABLE counters (bytes INTEGER)')
        connection.execute('INSERT INTO counters VALUES (12)')
        connection.commit()
        backup = Path(self.manager.backup(include_stats=True)['path'])
        connection.execute('UPDATE counters SET bytes=99')
        connection.commit()
        self.manager.restore(backup, include_profiles=False, include_settings=False, include_stats=True)
        self.assertEqual(connection.execute('SELECT bytes FROM counters').fetchone(), (12,))

    def test_metadata_commit_failure_restores_runtime_and_files(self):
        self.manager.bootstrap()
        profile = self.add(text=NODES)
        before = self.config.read_bytes()
        original = self.manager._save_index
        fail = [True]

        def save(index):
            if fail[0]:
                fail[0] = False
                raise OSError('private-path-token')
            original(index)

        with patch.object(self.manager, '_save_index', side_effect=save):
            with self.assertRaises(SafeError):
                self.manager.switch(profile['id'])
        self.assertEqual(self.config.read_bytes(), before)
        self.assertEqual(self.core.document['rules'], ['DOMAIN-SUFFIX,example.org,Streaming', 'MATCH,DIRECT'])
        self.assertFalse(self.manager.journal_file.exists())

    def test_interrupted_process_journal_recovers_original_state_on_next_mutation(self):
        self.manager.bootstrap()
        profile = self.add(text=NODES)
        before = self.config.read_bytes()
        self.core.fail_next_load = True
        with patch.object(self.manager, '_restore_journal', side_effect=RuntimeError('power-off')):
            with self.assertRaises(SafeError):
                self.manager.switch(profile['id'])
        self.assertTrue(self.manager.journal_file.exists())
        self.manager.rename(profile['id'], 'Recovered')
        self.assertEqual(self.config.read_bytes(), before)
        self.assertEqual(self.core.document['rules'], ['DOMAIN-SUFFIX,example.org,Streaming', 'MATCH,DIRECT'])
        self.assertFalse(self.manager.journal_file.exists())

    def test_offline_core_recovery_restores_files_but_keeps_recovery_record(self):
        self.manager.bootstrap()
        profile = self.add(text=NODES)
        before = self.config.read_bytes()
        self.core.fail_next_load = True
        with patch.object(self.manager, '_restore_journal', side_effect=RuntimeError('power-off')):
            with self.assertRaises(SafeError):
                self.manager.switch(profile['id'])
        with patch.object(self.core, 'request', side_effect=RuntimeError('offline')):
            with self.assertRaises(SafeError):
                self.manager.list()
        self.assertEqual(self.config.read_bytes(), before)
        self.assertTrue(self.manager.journal_file.exists())

    def test_restore_mode_persists_while_current_listeners_remain_managed(self):
        self.manager.bootstrap()
        self.core.document['mode'] = 'global'
        self.core.document['mixed-port'] = 8888
        backup = Path(self.manager.backup()['path'])
        self.core.document['mode'] = 'direct'
        self.core.document['mixed-port'] = 7890
        self.manager.restore(backup)
        document = yaml.safe_load(self.config.read_text())
        self.assertEqual(document['mode'], 'global')
        self.assertEqual(document['mixed-port'], 7890)
        self.assertEqual(self.core.document['mode'], 'global')
        self.assertEqual(self.core.document['mixed-port'], 7890)

    def test_update_download_failure_keeps_saved_content(self):
        with patch('mihomo_profiles.download_subscription', return_value=NODES.encode()):
            profile = self.manager.add_url('Remote', 'https://private.example/?token=secret-token')
        exported = self.directory / 'before.yaml'
        self.manager.export(profile['id'], exported)
        with patch('mihomo_profiles.download_subscription', side_effect=RuntimeError('secret-token')):
            with self.assertRaises(SafeError) as caught:
                self.manager.update(profile['id'])
        self.assertNotIn('secret-token', str(caught.exception))
        self.manager.export(profile['id'], self.directory / 'after.yaml')
        self.assertEqual(exported.read_bytes(), (self.directory / 'after.yaml').read_bytes())

    def test_active_update_under_tun_reports_required_close_and_keeps_config(self):
        with patch('mihomo_profiles.download_subscription', return_value=NODES.encode()):
            profile = self.manager.add_url('Remote', 'https://private.example/?token=secret-token')
        self.manager.switch(profile['id'])
        before = self.config.read_bytes()
        self.core.document['tun']['enable'] = True
        with patch('mihomo_profiles.download_subscription', return_value=FULL.encode()):
            with self.assertRaises(SafeError) as caught:
                self.manager.update(profile['id'])
        self.assertIn('TUN', str(caught.exception))
        self.assertEqual(self.config.read_bytes(), before)

    def test_another_client_holding_shared_lock_blocks_import(self):
        import fcntl
        descriptor = os.open(self.lock, os.O_CREAT | os.O_RDWR, 0o600)
        self.addCleanup(os.close, descriptor)
        fcntl.flock(descriptor, fcntl.LOCK_EX | fcntl.LOCK_NB)
        with self.assertRaises(SafeError):
            self.add(text=NODES)
        self.assertEqual(self.manager.list(), [])
        self.assertEqual(self.core.loads, [])

    def test_failed_active_update_restores_archived_content(self):
        with patch('mihomo_profiles.download_subscription', return_value=NODES.encode()):
            profile = self.manager.add_url('Remote', 'https://private.example/?token=secret-token')
        self.manager.switch(profile['id'])
        before = self.config.read_bytes()
        self.core.fail_next_load = True
        with patch('mihomo_profiles.download_subscription', return_value=FULL.encode()):
            with self.assertRaises(SafeError):
                self.manager.update(profile['id'])
        self.assertEqual(self.config.read_bytes(), before)
        self.manager.export(profile['id'], self.directory / 'export.yaml')
        self.assertEqual((self.directory / 'export.yaml').read_text(), NODES)

    def test_editor_draft_is_private_and_invalid_edit_keeps_archive(self):
        profile = self.add()
        editor = self.manager.editor_path(profile['id'])
        self.assertEqual(editor.read_text(), FULL)
        self.assertEqual(stat.S_IMODE(editor.stat().st_mode), 0o600)
        with self.assertRaises(SafeError):
            self.manager.edit(profile['id'], 'proxies: [\n')
        self.manager.export(profile['id'], self.directory / 'export.yaml')
        self.assertEqual((self.directory / 'export.yaml').read_text(), FULL)

    def test_active_edit_requires_apply_and_failure_preserves_everything(self):
        profile = self.manager.bootstrap()
        with self.assertRaises(SafeError):
            self.manager.edit(profile['id'], NODES)
        self.core.fail_next_load = True
        with self.assertRaises(SafeError):
            self.manager.edit(profile['id'], NODES, apply=True)
        self.assertEqual(self.config.read_text(), FULL)
        self.manager.export(profile['id'], self.directory / 'export.yaml')
        self.assertEqual((self.directory / 'export.yaml').read_text(), FULL)

    def test_files_and_exports_are_private_and_symlinks_are_rejected(self):
        profile = self.add()
        self.assertEqual(stat.S_IMODE(self.root.stat().st_mode), 0o700)
        self.manager.export(profile['id'], self.directory / 'export.yaml')
        self.assertEqual(stat.S_IMODE((self.directory / 'export.yaml').stat().st_mode), 0o600)
        link = self.directory / 'linked.yaml'
        link.symlink_to(self.config)
        with self.assertRaises(SafeError):
            self.manager.add_local('Link', link)
        with self.assertRaises(SafeError):
            self.manager.export(profile['id'], link)
        self.assertEqual(self.config.read_text(), FULL)

    def test_export_and_backup_cannot_overwrite_managed_files(self):
        profile = self.manager.bootstrap()
        index_before = self.manager.index_file.read_bytes()
        for path in (self.config, self.manager.index_file,
                     self.manager._archive(profile['id']), self.root / 'settings.json',
                     self.root / 'traffic.sqlite3', self.lock):
            with self.subTest(path=path):
                with self.assertRaises(SafeError):
                    self.manager.export(profile['id'], path)
                with self.assertRaises(SafeError):
                    self.manager.backup(path)
        self.assertEqual(self.config.read_text(), FULL)
        self.assertEqual(self.manager.index_file.read_bytes(), index_before)

    def test_runtime_rollback_failure_still_restores_all_private_files(self):
        self.manager.bootstrap()
        with patch('mihomo_profiles.download_subscription', return_value=NODES.encode()):
            profile = self.manager.add_url('Remote', 'https://private.example/?token=secret-token')
        self.manager.switch(profile['id'])
        raw_before = self.manager._raw(profile['id'])
        config_before = self.config.read_bytes()
        original_save = self.manager._save_index
        failing = [True]

        def save(index):
            if failing[0]:
                failing[0] = False
                raise OSError('disk-failure')
            original_save(index)

        with patch('mihomo_profiles.download_subscription', return_value=FULL.encode()), \
                patch.object(self.manager, '_save_index', side_effect=save), \
                patch.object(self.manager, '_restore_runtime', side_effect=RuntimeError('api-unreachable')):
            with self.assertRaises(SafeError) as caught:
                self.manager.update(profile['id'])
        self.assertIn('恢复未完成', str(caught.exception))
        self.assertEqual(self.config.read_bytes(), config_before)
        self.assertEqual(self.manager._raw(profile['id']), raw_before)
        self.assertTrue(self.manager.journal_file.exists())

    def test_flow_style_configuration_preserves_policy_values(self):
        original = yaml.safe_load(FULL)
        flowed = yaml.safe_dump(original, default_flow_style=True, width=100000)
        profile = self.add(text=flowed)
        self.manager.switch(profile['id'])
        actual = yaml.safe_load(self.config.read_text())
        self.assertEqual(actual['rules'], original['rules'])
        self.assertEqual(actual['proxy-groups'], original['proxy-groups'])

    def test_backup_restores_profiles_settings_and_selection(self):
        original = self.manager.bootstrap()
        other = self.add(text=NODES)
        SettingsStore(root=self.root).set('language', 'en')
        SettingsStore(root=self.root).set('control_token', 'backup-private-token')
        backup = self.manager.backup()
        path = Path(backup['path'])
        self.assertEqual(stat.S_IMODE(path.stat().st_mode), 0o600)
        self.manager.switch(other['id'])
        self.manager.rename(original['id'], 'Changed')
        SettingsStore(root=self.root).set('language', 'zh')
        self.manager.restore(path)
        profiles = self.manager.list()
        self.assertTrue(next(p for p in profiles if p['id'] == original['id'])['active'])
        self.assertEqual(SettingsStore(root=self.root).load()['language'], 'en')
        self.assertEqual(SettingsStore(root=self.root).load(include_secrets=True)['control_token'], 'backup-private-token')
        self.assertEqual(self.core.selected['Streaming'], 'Hong Kong')

    def test_invalid_backup_and_restore_load_failure_leave_original_state(self):
        original = self.manager.bootstrap()
        backup = Path(self.manager.backup()['path'])
        imported = self.add(text=NODES)
        self.manager.switch(imported['id'])
        before = self.config.read_bytes()
        settings = SettingsStore(root=self.root)
        settings.set('language', 'en')
        self.core.fail_next_load = True
        with self.assertRaises(SafeError):
            self.manager.restore(backup)
        self.assertEqual(self.config.read_bytes(), before)
        self.assertEqual(settings.load()['language'], 'en')
        self.assertTrue(next(p for p in self.manager.list() if p['id'] == imported['id'])['active'])
        corrupt = self.directory / 'corrupt.tar.gz'
        corrupt.write_bytes(b'not-an-archive-secret-token')
        corrupt.chmod(0o600)
        with self.assertRaises(SafeError) as caught:
            self.manager.restore(corrupt)
        self.assertNotIn('secret-token', str(caught.exception))
        self.assertEqual(self.config.read_bytes(), before)

    def test_backup_never_extracts_path_traversal(self):
        attack = self.directory / 'attack.tar.gz'
        import io
        with tarfile.open(attack, 'w:gz') as archive:
            info = tarfile.TarInfo('../outside.yaml')
            info.size = 5
            archive.addfile(info, io.BytesIO(b'owned'))
        attack.chmod(0o600)
        with self.assertRaises(SafeError):
            self.manager.restore(attack)
        self.assertFalse((self.directory / 'outside.yaml').exists())


if __name__ == '__main__':
    unittest.main()
