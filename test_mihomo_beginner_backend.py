"""Beginner actions preserve proxy ownership, service safety and config transactions."""
import copy
import json
import os
from pathlib import Path
import tempfile
from types import SimpleNamespace
import unittest
from unittest import mock

import yaml
from mihomo_app_backend import AppBackend
from mihomo_common import SafeError
from mihomo_settings import SettingsStore
from test_mihomo_app_backend import Api


class PortApi(Api):
    def __init__(self):
        super().__init__()
        self.port = 7890
        self.reject_port = False

    def request(self, method, path, payload=None, timeout=7):
        result = super().request(method, path, payload, timeout)
        if path == '/configs':
            if method == 'PATCH' and 'mixed-port' in payload and not self.reject_port:
                self.port = payload['mixed-port']
            result['mixed-port'] = self.port
        return result


class BeginnerBackendTests(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory(); self.addCleanup(tmp.cleanup)
        self.root = Path(tmp.name)
        self.config = self.root/'config.yaml'
        self.config.write_text('mode: rule\nmixed-port: 7890\nexternal-controller: 127.0.0.1:9090\nsecret: synthetic-local-secret\n')
        self.config.chmod(0o640)
        self.api = PortApi()
        self.control = SimpleNamespace(api=self.api, config_file=self.config, expected_owner=os.getuid())
        self.proxy_state = {'enabled':False, 'available':True, 'managed':False}
        self.tun_state = {'enabled':False, 'available':True, 'pending':False}
        self.events = []
        def proxy_disable(enabled):
            self.events.append('proxy.disable')
            self.proxy_state.update(enabled=enabled, managed=enabled)
            return dict(self.proxy_state)
        def tun_disable(enabled):
            self.events.append('tun.disable')
            self.tun_state.update(enabled=enabled, pending=False)
            return dict(self.tun_state)
        def tun_rollback():
            self.events.append('tun.rollback')
            self.tun_state.update(enabled=False, pending=False)
            return dict(self.tun_state)
        self.proxy = SimpleNamespace(status=lambda:dict(self.proxy_state), set_enabled=proxy_disable,
                                     configure_port=mock.Mock())
        self.tun = SimpleNamespace(status=lambda:dict(self.tun_state), set_enabled=tun_disable,
                                  rollback=tun_rollback)
        self.active, self.enabled = True, True
        self.commands = []
        def runner(cmd, **kwargs):
            self.commands.append(cmd)
            if cmd[1] == 'stop': self.active=False; self.events.append('core.stop')
            if cmd[1] == 'enable': self.enabled=True
            if cmd[1] == 'disable': self.enabled=False
            return SimpleNamespace(returncode=0, stdout='', stderr='')
        self.app = AppBackend(self.control, self.proxy, self.tun, state_dir=self.root/'state',
                              runner=runner, lock_file=self.root/'apply.lock')
        self.app._service = lambda:{'active':self.active, 'enabled':self.enabled, 'scope':'local'}
        self.addCleanup(self.app.close)

    def test_port_change_persists_and_does_not_open_controller(self):
        self.app.perform('settings.port', {'port':8890})
        self.assertEqual(self.api.port,8890)
        doc=yaml.safe_load(self.config.read_text())
        self.assertEqual(doc['mixed-port'],8890)
        self.assertEqual(doc['external-controller'],'127.0.0.1:9090')
        self.assertEqual(self.config.stat().st_mode&0o777,0o640)
        self.assertEqual(self.app.snapshot()['settings']['mixed_port'],8890)
        self.proxy.configure_port.assert_called_with(8890)

    def test_invalid_ports_never_patch_or_write(self):
        original=self.config.read_bytes()
        for port in (0,65536,True,'8890',8.5,None):
            with self.subTest(port=port), self.assertRaises(SafeError):
                self.app.perform('settings.port',{'port':port})
        self.assertEqual(self.config.read_bytes(),original)
        self.assertFalse(any(method=='PATCH' for method,path,p in self.api.requests))

    def test_enabled_or_owned_proxy_and_pending_tun_block_port_changes(self):
        original=self.config.read_bytes()
        for key,state in [('enabled',self.proxy_state),('managed',self.proxy_state),
                          ('enabled',self.tun_state),('pending',self.tun_state)]:
            state[key]=True
            with self.subTest(key=key), self.assertRaises(SafeError):
                self.app.perform('settings.port',{'port':8890})
            state[key]=False
        self.assertEqual(self.config.read_bytes(),original)

    def test_port_readback_failure_rolls_back(self):
        self.api.reject_port=True
        original=self.config.read_bytes()
        with self.assertRaises(SafeError): self.app.perform('settings.port',{'port':8890})
        self.assertEqual(self.api.port,7890)
        self.assertEqual(self.config.read_bytes(),original)

    def test_stop_restores_owned_network_before_stopping_core(self):
        self.proxy_state.update(enabled=True,managed=True)
        self.tun_state.update(enabled=True,pending=True)
        self.app.perform('core.stop')
        self.assertEqual(self.events,['tun.rollback','proxy.disable','core.stop'])
        self.assertFalse(self.active)

    def test_stop_refuses_unowned_local_proxy_that_cannot_be_restored(self):
        self.proxy_state.update(enabled=True,managed=False)
        before=dict(self.proxy_state)
        self.proxy.set_enabled=mock.Mock(return_value=dict(self.proxy_state))
        with self.assertRaises(SafeError):self.app.perform('core.stop')
        self.assertTrue(self.active)
        self.assertEqual(self.proxy_state,before)
        self.assertNotIn('core.stop',self.events)

    def test_stop_preserves_foreign_proxy_settings(self):
        self.proxy_state.update(enabled=False,managed=False,mode='manual')
        self.app.perform('core.stop')
        self.assertEqual(self.events,['core.stop'])

    def test_network_restore_failure_does_not_stop_core(self):
        self.proxy_state.update(enabled=True,managed=True)
        self.proxy.set_enabled=mock.Mock(side_effect=SafeError('桌面恢复失败。'))
        with self.assertRaises(SafeError): self.app.perform('core.stop')
        self.assertTrue(self.active)
        self.assertNotIn('core.stop',self.events)

    def test_unavailable_desktop_with_recovery_record_prevents_stop(self):
        self.proxy_state.update(enabled=False,managed=True,available=False)
        self.proxy.set_enabled=mock.Mock(side_effect=SafeError('桌面不可用。'))
        with self.assertRaises(SafeError): self.app.perform('core.stop')
        self.assertTrue(self.active)

    def test_reset_is_bounded_and_applies_autostart_and_timezone(self):
        self.app.settings.set('theme','light')
        self.app.settings.set('test_timeout_ms',1000)
        self.app.settings.set('control_token','synthetic-explicit-token')
        self.app.settings.set('test_concurrency',9)
        self.app.settings.set('stats_timezone','Asia/Shanghai')
        self.app.settings.set('core_autostart',False)
        self.enabled=False
        with mock.patch('mihomo_settings.machine_timezone',return_value='UTC'):
            self.app.perform('settings.reset')
        document=self.app.settings.load(include_secrets=True)
        self.assertEqual(document['theme'],'dark')
        self.assertEqual(document['test_timeout_ms'],5000)
        self.assertEqual(document['control_token'],'synthetic-explicit-token')
        self.assertEqual(document['test_concurrency'],9)
        self.assertEqual(document['stats_timezone'],'UTC')
        self.assertTrue(self.enabled)
        self.assertIn(['systemctl','try-restart','mihomo-tui-collector.service'],self.commands)
        self.assertEqual(self.api.port,7890)

    def test_reset_rolls_back_on_collector_failure(self):
        self.app.settings.set('stats_timezone','Asia/Shanghai')
        before=self.app.settings.load(include_secrets=True)
        original=self.app.runner
        count=0
        def failed(cmd,**kwargs):
            nonlocal count
            if cmd[1]=='try-restart':
                count+=1
                if count==1:return SimpleNamespace(returncode=1,stdout='',stderr='')
            return original(cmd,**kwargs)
        self.app.runner=failed
        with mock.patch('mihomo_settings.machine_timezone',return_value='UTC'):
            with self.assertRaises(SafeError):self.app.perform('settings.reset')
        self.assertEqual(self.app.settings.load(include_secrets=True),before)

    def test_traffic_snapshot_has_three_truthful_rankings(self):
        def query(period='day',date=None,rank='app'):
            return {'total':500,'rankings':[{'name':rank,'total':500}], 'rank':rank}
        self.app.stats=SimpleNamespace(query=query,close=lambda:None)
        result=self.app.snapshot(page=3,context={'rank':'domain'})['stats']
        self.assertEqual(result['rankings'][0]['name'],'domain')
        self.assertEqual(set(result['rankings_by']),{'app','domain','node'})
        self.assertEqual(result['rankings_by']['node'][0]['name'],'node')

    def test_enabling_proxy_uses_the_current_core_port(self):
        self.api.port=8890
        self.app.perform('proxy.set',{'enabled':True})
        self.proxy.configure_port.assert_called_with(8890)
        self.assertTrue(self.proxy_state['enabled'])

    def test_stopping_aborts_if_proxy_changes_before_the_service_lock(self):
        from contextlib import contextmanager
        @contextmanager
        def changed():
            self.proxy_state.update(enabled=True,managed=True)
            yield
        self.app._locked=changed
        with self.assertRaises(SafeError):self.app.perform('core.stop')
        self.assertTrue(self.active)
        self.assertNotIn('core.stop',self.events)

    def test_stopping_aborts_if_unowned_local_proxy_appears_before_stop_lock(self):
        from contextlib import contextmanager
        @contextmanager
        def changed():
            self.proxy_state.update(enabled=True,managed=False)
            yield
        self.app._locked=changed
        with self.assertRaises(SafeError):self.app.perform('core.stop')
        self.assertTrue(self.active)
        self.assertNotIn('core.stop',self.events)

    def test_stopped_core_snapshot_does_not_guess_a_port(self):
        self.api.fail=SafeError('控制接口失联。')
        self.active=False
        self.assertIsNone(self.app.snapshot()['settings']['mixed_port'])

    def test_log_counts_retain_other_levels_when_filtered(self):
        self.app.logs=[{'time':'now','level':'info','message':'one'},
                       {'time':'now','level':'error','message':'two'}]
        self.app._journal_logs=lambda:[]
        result=self.app.snapshot(page=5,context={'log_level':'error'})['diagnostics']
        self.assertEqual(len(result['logs']),1)
        self.assertEqual(result['log_counts']['info'],1)
        self.assertEqual(result['log_counts']['all'],2)

    def test_exit_detection_uses_current_port(self):
        self.api.port=8890
        stream=mock.MagicMock()
        stream.__enter__.return_value.read.return_value=b'{"ip":"203.0.113.2"}'
        opener=mock.Mock(); opener.open.return_value=stream
        with mock.patch('mihomo_app_backend.urllib.request.ProxyHandler') as proxy_handler, \
             mock.patch('mihomo_app_backend.urllib.request.build_opener',return_value=opener):
            self.app.perform('exit.detect')
        proxy_handler.assert_called_with({'https':'http://127.0.0.1:8890','http':'http://127.0.0.1:8890'})


class DynamicProxyTests(unittest.TestCase):
    def setUp(self):
        import socket
        import mihomo_system_proxy as proxy_module
        from test_mihomo_system_proxy import Desktop
        self.module = proxy_module
        tmp = tempfile.TemporaryDirectory(); self.addCleanup(tmp.cleanup)
        self.root = Path(tmp.name)
        runtime = self.root/'runtime'; runtime.mkdir(mode=0o700)
        bus = socket.socket(socket.AF_UNIX); self.addCleanup(bus.close)
        bus.bind(str(runtime/'bus'))
        patch = mock.patch.object(proxy_module, 'USER_UID', os.getuid())
        patch.start(); self.addCleanup(patch.stop)
        self.desktop = Desktop()
        self.proxy = proxy_module.SystemProxy(runner=self.desktop.run, state_dir=self.root/'state',
            runtime_dir=runtime, root_uid=os.getuid(), effective_uid=lambda:os.getuid(),
            user_lookup=lambda name:SimpleNamespace(pw_name=proxy_module.USER,pw_uid=os.getuid(),pw_dir=proxy_module.USER_HOME))

    def test_new_port_is_used_for_every_protocol_and_original_is_restored(self):
        original=copy.deepcopy(self.desktop.values)
        self.proxy.configure_port(8890)
        self.proxy.set_enabled(True)
        for protocol in ('http','https','socks'):
            self.assertEqual(self.desktop.values[('org.gnome.system.proxy.'+protocol,'port')],8890)
        self.assertTrue(self.proxy.status()['managed'])
        self.assertTrue(self.proxy.status()['enabled'])
        self.proxy.set_enabled(False)
        self.assertFalse(self.proxy.status()['managed'])
        self.assertEqual(self.desktop.values,original)

    def test_without_recovery_disable_preserves_but_reports_local_proxy_enabled(self):
        for name,value in self.module.MANAGED.items():
            schema,key=name.rsplit('/',1)
            self.desktop.values[(schema,key)]=copy.deepcopy(value)
        before=copy.deepcopy(self.desktop.values)
        self.assertFalse(self.proxy.status()['managed'])
        self.assertTrue(self.proxy.status()['enabled'])
        self.assertTrue(self.proxy.set_enabled(False)['enabled'])
        self.assertEqual(self.desktop.values,before)
        self.assertFalse(any(call[0][call[0].index('/usr/bin/gsettings')+1]=='set'
                             for call in self.desktop.calls))

    def test_disconnected_desktop_still_exposes_a_recovery_record(self):
        self.proxy.set_enabled(True)
        self.desktop.unavailable=True
        result=self.proxy.status()
        self.assertFalse(result['available'])
        self.assertTrue(result['managed'])

    def test_corrupt_recovery_is_unknown_not_unowned(self):
        self.proxy.set_enabled(True)
        (self.root/'state'/'system-proxy.json').write_text('{"version":"invalid"}')
        result=self.proxy.status()
        self.assertFalse(result['available'])
        self.assertIsNone(result['managed'])

    def test_invalid_dynamic_ports_never_change_desktop(self):
        original=copy.deepcopy(self.desktop.values)
        for value in (True,0,65536,'8890'):
            with self.subTest(value=value), self.assertRaises(self.module.SafeError):
                self.proxy.configure_port(value)
        self.assertEqual(self.desktop.values,original)


if __name__=='__main__':unittest.main()
