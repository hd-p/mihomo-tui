"""Six-page integration contracts with synthetic API and private files."""
import importlib.util
from contextlib import contextmanager
import json
import os
from pathlib import Path
import tempfile
from types import SimpleNamespace
import unittest
from unittest import mock

SPEC = importlib.util.spec_from_file_location('app_under_test', Path(__file__).with_name('mihomo_app_backend.py'))
MODULE = importlib.util.module_from_spec(SPEC) if SPEC and Path(SPEC.origin).exists() else None
if MODULE:
    SPEC.loader.exec_module(MODULE)

class Api:
    base_url = 'http://127.0.0.1:9090'
    secret = 'synthetic-local-secret'
    def __init__(self):
        self.requests = []
        self.mode = 'rule'
        self.lan = False
        self.fail = None
        self.groups = {'出口': {'name':'出口','type':'Selector','all':['日本','香港'], 'now':'香港'},
                       '自动': {'name':'自动','type':'URLTest','all':['日本','香港'], 'now':'日本'},
                       'GLOBAL': {'name':'GLOBAL','type':'Selector','all':['出口','DIRECT'],'now':'出口'}}
    def request(self, method, path, payload=None, timeout=7):
        self.requests.append((method,path,payload))
        if self.fail:
            raise self.fail
        if path == '/configs':
            if method == 'PATCH':
                self.mode = payload.get('mode',self.mode)
                self.lan = payload.get('allow-lan',self.lan)
            return {'mode':self.mode,'allow-lan':self.lan,'bind-address':'*' if self.lan else '127.0.0.1','mixed-port':7890,'tun':{'enable':False}}
        if path == '/version': return {'version':'synthetic'}
        if path == '/proxies': return {'proxies':{**self.groups,'日本':{'name':'日本','type':'VLESS'},'香港':{'name':'香港','type':'Trojan'}}}
        if path == '/providers/proxies': return {'providers':{'airport':{'proxies':[{'name':'日本','type':'VLESS'},{'name':'香港','type':'Trojan'}]}}}
        if path == '/providers/rules': return {'providers':{}}
        if path == '/connections': return {'connections':[],'uploadTotal':123,'downloadTotal':456}
        if '/healthcheck?' in path: return {'delay':34}
        if path.startswith('/proxies/'):
            from urllib.parse import unquote
            name = unquote(path.removeprefix('/proxies/'))
            if method=='PUT': self.groups[name]['now']=payload['name']
            return self.groups[name]
        raise RuntimeError('unsupported synthetic endpoint')

class BackendTests(unittest.TestCase):
    def setUp(self):
        self.assertIsNotNone(MODULE,'统一后端尚未实现')
        self.tmp=tempfile.TemporaryDirectory(); self.addCleanup(self.tmp.cleanup)
        self.root=Path(self.tmp.name); self.config=self.root/'config.yaml'
        self.config.write_text('mode: rule\nallow-lan: false\nbind-address: 127.0.0.1\nexternal-controller: 127.0.0.1:9090\nsecret: synthetic-local-secret\n')
        self.config.chmod(0o640)
        self.api=Api()
        self.control=SimpleNamespace(api=self.api,config_file=self.config,expected_owner=os.getuid())
        self.network=SimpleNamespace(status=lambda:{'enabled':False,'available':True,'pending':False},set_enabled=lambda enabled:{'enabled':enabled})
        self.commands=[]
        def runner(cmd,**kwargs):
            self.commands.append(cmd)
            return SimpleNamespace(returncode=0,stdout='ActiveState=active\nUnitFileState=enabled\nMainPID=123\nMemoryCurrent=1024\nActiveEnterTimestampMonotonic=0\n',stderr='')
        self.app=MODULE.AppBackend(self.control,self.network,self.network,state_dir=self.root/'state',runner=runner,lock_file=self.root/'mutation.lock')
        self.addCleanup(self.app.close)
    def test_arbitrary_groups_and_provider_nodes(self):
        data=self.app.snapshot(context={'group':'出口'})
        self.assertEqual(data['selected'],'香港')
        self.assertEqual([x['name'] for x in data['nodes']],['日本','香港'])
        self.assertFalse(next(g for g in data['groups'] if g['name']=='自动')['manual'])
        self.assertEqual(data['api']['status'],'connected')
    def test_automatic_group_is_read_only(self):
        with self.assertRaises(Exception): self.app.perform('node.select',{'group':'自动','name':'香港'})
        self.assertFalse(any(m=='PUT' for m,p,b in self.api.requests))
    def test_selection_readback_and_group_quoted(self):
        self.app.perform('node.select',{'group':'出口','name':'日本'})
        self.assertEqual(self.api.groups['出口']['now'],'日本')
        self.assertTrue(any('%E5%87%BA' in p for m,p,b in self.api.requests if m=='PUT'))
    def test_provider_healthcheck_uses_actual_provider(self):
        self.app.perform('node.test',{'group':'出口','name':'日本'})
        self.assertTrue(any(p.startswith('/providers/proxies/airport/') for m,p,b in self.api.requests))
        self.assertEqual(self.app.snapshot(context={'group':'出口'})['nodes'][0]['delay'],34)
        self.assertEqual(self.api.groups['出口']['now'],'香港')
    def test_lan_persists_without_opening_controller(self):
        self.app.perform('lan.set',{'enabled':True})
        import yaml
        doc=yaml.safe_load(self.config.read_text())
        self.assertTrue(doc['allow-lan'])
        self.assertEqual(doc['external-controller'],'127.0.0.1:9090')
        self.assertTrue(self.api.lan)
    def test_failure_retains_local_status_and_marks_cached_api(self):
        self.app.snapshot(context={'group':'出口'})
        self.api.fail=MODULE.SafeError('认证失败')
        self.api.fail.code='authentication'
        data=self.app.snapshot()
        self.assertEqual(data['api']['status'],'authentication')
        self.assertIn('tun',data)
        self.assertTrue(data['cached'])
    def test_remote_url_never_receives_local_secret(self):
        self.app.perform('settings.set',{'key':'control_url','value':'https://example.invalid:9090'})
        self.assertNotEqual(self.app.api.secret,self.api.secret)
        self.assertEqual(self.app.api.secret,'')
    def test_diagnostic_export_redacts_unlabelled_known_secret(self):
        self.app.logs.append({'level':'error','message':'failure '+self.api.secret,'time':'now'})
        path=self.root/'report.json'
        self.app.perform('diagnostic.export',{'path':str(path)})
        self.assertNotIn(self.api.secret,path.read_text())
        self.assertEqual(path.stat().st_mode&0o777,0o600)
    def test_pending_tun_blocks_controller_change(self):
        self.app.tun=SimpleNamespace(status=lambda:{'pending':True,'enabled':True})
        with self.assertRaises(Exception):
            self.app.perform('settings.set',{'key':'control_url','value':'https://example.invalid:9090'})
        self.assertEqual(self.app.settings.load()['control_url'],self.api.base_url)
    def test_csv_empty_path_gets_private_default(self):
        result=self.app.perform('stats.export',{'path':'','period':'day','rank':'app'})
        target=Path(result['path'])
        self.assertTrue(target.is_file())
        self.assertEqual(target.stat().st_mode&0o777,0o600)
    def test_log_export_contains_logs_only(self):
        self.app.logs.append({'level':'info','message':'synthetic '+self.api.secret,'time':'now'})
        result=self.app.perform('diagnostic.export',{'path':str(self.root/'logs.json'),'kind':'logs'})
        doc=json.loads(Path(result['path']).read_text())
        self.assertIn('logs',doc)
        self.assertNotIn('core',doc)
        self.assertNotIn(self.api.secret,str(doc))
    def test_exports_cannot_overwrite_active_config_or_settings(self):
        original=self.config.read_bytes()
        for action in ('diagnostic.export','stats.export'):
            with self.assertRaises(Exception):
                self.app.perform(action,{'path':str(self.config)})
            self.assertEqual(self.config.read_bytes(),original)
            with self.assertRaises(Exception):
                self.app.perform(action,{'path':str(self.app.settings.path)})
    def test_invalid_bootstrap_still_opens_diagnostic_backend(self):
        spec=importlib.util.spec_from_file_location('entry_test',Path(__file__).with_name('mihomo-control.py'))
        entry=importlib.util.module_from_spec(spec); spec.loader.exec_module(entry)
        self.assertTrue(hasattr(entry,'prepare_tui_backend'),'启动缺配置时还不能进入诊断')
        manager=SimpleNamespace(bootstrap=mock.Mock(side_effect=MODULE.SafeError('配置校验失败。')))
        self.app.profiles=manager
        with mock.patch('mihomo_app_backend.AppBackend',return_value=self.app):
            app=entry.prepare_tui_backend(self.control,self.network,self.network)
        self.assertIs(app,self.app)
        self.assertIn('配置校验失败',self.app.last_error)
    def test_selection_rollback_uses_latest_choice_after_lock(self):
        @contextmanager
        def locked():
            self.api.groups['出口']['now']='日本'
            yield
        self.app._locked=locked
        request=self.api.request
        attempts=[]
        def fail_first(method,path,payload=None,timeout=7):
            if method=='PUT':
                attempts.append(payload['name'])
                if len(attempts)==1: raise MODULE.SafeError('synthetic selection failed')
            return request(method,path,payload,timeout)
        self.api.request=fail_first
        with self.assertRaises(Exception): self.app.perform('node.select',{'group':'出口','name':'香港'})
        self.assertEqual(self.api.groups['出口']['now'],'日本')
    def test_restore_applies_autostart_and_collector_timezone(self):
        self.app.settings.set('stats_timezone','UTC')
        original=self.app.settings.load(include_secrets=True)
        def restore(path,**kwargs):
            self.app.settings.set('stats_timezone','Asia/Shanghai')
            self.app.settings.set('core_autostart',False)
            return {'message':'restored'}
        self.app.profiles=SimpleNamespace(restore=restore,backup=lambda **kwargs:{'path':str(self.root/'before-backup')})
        self.app._service=mock.Mock(side_effect=[{'enabled':True},{'enabled':False}])
        self.app.perform('backup.restore',{'path':str(self.root/'backup'),'include_stats':False,'include_profiles':False})
        self.assertIn(['systemctl','disable','mihomo.service'],self.commands)
        self.assertIn(['systemctl','try-restart','mihomo-tui-collector.service'],self.commands)
    def test_dashboard_always_uses_today_even_after_traffic_navigation(self):
        query=mock.Mock(return_value={'total':0})
        self.app.stats=SimpleNamespace(query=query,close=lambda:None)
        self.app.snapshot(page=0,context={'period':'month','date':'2026-01-01','rank':'domain'})
        self.assertEqual(query.call_args.kwargs['period'],'day')
        self.assertIsNone(query.call_args.kwargs['date'])
    def test_failed_retest_preserves_success_time_and_delay(self):
        self.app.perform('node.test',{'group':'出口','name':'日本'})
        first=self.app.snapshot(context={'group':'出口'})['nodes'][0]
        request=self.api.request
        def fail_health(method,path,payload=None,timeout=7):
            if '/healthcheck?' in path: raise MODULE.SafeError('测试失败')
            return request(method,path,payload,timeout)
        self.api.request=fail_health
        self.app.perform('node.test',{'group':'出口','name':'日本'})
        node=self.app.snapshot(context={'group':'出口'})['nodes'][0]
        self.assertEqual(node['status'],'failed')
        self.assertEqual(node['delay'],34)
        self.assertIsNotNone(node.get('last_success_at'))
        self.assertEqual(node['last_success_at'],first['last_success_at'])
    def test_bare_node_credentials_in_logs_are_redacted(self):
        with self.config.open('a') as stream:
            stream.write('proxies:\n  - name: test\n    password: SYNTHETIC-LONG-NODE-CREDENTIAL\n')
        self.assertNotIn('SYNTHETIC-LONG-NODE-CREDENTIAL',self.app._safe('transport failure SYNTHETIC-LONG-NODE-CREDENTIAL'))
    def test_failed_core_history_zero_is_not_a_successful_zero_delay(self):
        request=self.api.request
        def history(method,path,payload=None,timeout=7):
            result=request(method,path,payload,timeout)
            if path=='/proxies':
                result['proxies']['日本'].update(alive=False,history=[{'delay':0,'time':'2026-12-26'}])
            return result
        self.api.request=history
        node=self.app.snapshot(context={'group':'出口'})['nodes'][0]
        self.assertEqual(node['status'],'failed')
        self.assertIsNone(node['delay'])

