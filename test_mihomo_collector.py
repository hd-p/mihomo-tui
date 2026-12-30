import datetime as dt
import importlib.util
from pathlib import Path
import tempfile
import threading
import time
import unittest

from mihomo_common import SafeError
from mihomo_stats import TrafficStore

spec=importlib.util.spec_from_file_location('mihomo_collector',Path(__file__).with_name('mihomo-collector.py'))
module=importlib.util.module_from_spec(spec)
spec.loader.exec_module(module)


class FakeApi:
    def __init__(self): self.snapshot={'uploadTotal':0,'downloadTotal':0,'connections':None}; self.error=None
    def request(self,method,path,**kwargs):
        if self.error: raise self.error
        return self.snapshot


class Settings:
    def __init__(self,**kwargs): self.values=kwargs
    def load(self): return dict(self.values)


class Profiles:
    def __init__(self,rows): self.rows=rows; self.updated=[]; self.error=False
    def list(self): return list(self.rows)
    def update(self,identifier):
        self.updated.append(identifier)
        if self.error: raise SafeError('更新失败')
        return {'message':'配置已更新'}


class CollectorTests(unittest.TestCase):
    def setUp(self):
        self.temp=tempfile.TemporaryDirectory()
        self.store=TrafficStore(Path(self.temp.name)/'traffic.sqlite3',timezone_name='UTC')
        self.api=FakeApi()
        self.t=dt.datetime(2026,12,27,tzinfo=dt.timezone.utc).timestamp()
        self.collector=module.Collector(self.api,self.store,settings=Settings(),core_identity=lambda:'1',clock=lambda:self.t)
    def tearDown(self): self.store.close();self.temp.cleanup()
    def query(self): return self.store.query(date='2026-12-27')

    def test_closed_tui_is_irrelevant_and_collector_samples_deltas(self):
        self.collector.step()
        self.t+=1
        self.api.snapshot['downloadTotal']=100
        self.collector.step()
        self.assertEqual(100,self.query()['download'])
        self.assertEqual('collecting',self.store.metadata()['status'])

    def test_failed_authentication_has_distinct_status_and_visible_gap(self):
        self.collector.step()
        self.t+=1
        self.api.error=module.CollectorError('authentication_failed','认证失败')
        self.collector.step()
        self.assertEqual('authentication_failed',self.query()['status'])
        self.t+=20
        self.api.error=None;self.api.snapshot['uploadTotal']=1000
        self.collector.step()
        self.t+=1;self.api.snapshot['uploadTotal']=1005
        self.collector.step()
        out=self.query()
        self.assertEqual(5,out['upload'])
        self.assertEqual(1,len(out['gaps']))

    def test_collector_process_restart_records_unsampled_interval(self):
        self.collector.step();self.t+=1
        self.api.snapshot['downloadTotal']=5;self.collector.step()
        self.t+=30
        other=module.Collector(self.api,self.store,settings=Settings(),core_identity=lambda:'1',clock=lambda:self.t)
        self.api.snapshot['downloadTotal']=1000;other.step()
        self.t+=1;self.api.snapshot['downloadTotal']=1005;other.step()
        out=self.query()
        self.assertEqual(10,out['download'])
        self.assertTrue(out['gaps'])

    def test_service_stopped_state_does_not_sample_fake_zeros(self):
        self.collector.core_identity=lambda:None
        self.collector.step()
        self.assertEqual('service_stopped',self.query()['status'])
        self.assertIsNone(self.query()['total'])

    def test_auto_update_default_off_and_per_profile_schedule(self):
        profiles=Profiles([{'id':'a','source':'url','interval_seconds':0,'updated_at':self.t-100},
                           {'id':'b','source':'url','interval_seconds':10,'updated_at':self.t-100},
                           {'id':'c','source':'local','interval_seconds':10,'updated_at':self.t-100}])
        self.collector.profiles=profiles
        self.collector.step()
        self.assertEqual(['b'],profiles.updated)
        self.t+=1;self.collector.step()
        self.assertEqual(['b'],profiles.updated)
        self.t+=10;self.collector.step()
        self.assertEqual(['b','b'],profiles.updated)

    def test_update_failure_retries_after_configured_delay(self):
        profiles=Profiles([{'id':'a','source':'url','interval_seconds':1,'updated_at':self.t-10}]);profiles.error=True
        self.collector.profiles=profiles
        self.collector.settings=Settings(retry_seconds=20)
        self.collector.step();self.t+=2;self.collector.step()
        self.assertEqual(['a'],profiles.updated)
        self.t+=20;self.collector.step()
        self.assertEqual(['a','a'],profiles.updated)
        self.assertEqual('collecting',self.store.metadata()['status'])

    def test_database_errors_are_recorded_without_exception_details(self):
        self.store.ingest=lambda *args,**kwargs: (_ for _ in ()).throw(SafeError('disk /private/secret'))
        result=self.collector.step()
        self.assertEqual('database_error',result['status'])
        self.assertNotIn('secret',result['message'])

    def test_network_error_text_never_leaks_into_status(self):
        self.api.error=RuntimeError('https://user:password@example.org/?token=SECRET')
        result=self.collector.step()
        self.assertNotIn('password',result['message'])
        self.assertNotIn('SECRET',result['message'])

    def test_scheduled_update_does_not_block_traffic_sampling(self):
        entered=threading.Event(); release=threading.Event()
        class BlockingProfiles(Profiles):
            def update(self, identifier):
                entered.set(); release.wait(3); self.updated.append(identifier)
        profiles=BlockingProfiles([{'id':'a','source':'url','interval_seconds':60,'updated_at':0}])
        self.collector.profiles=profiles
        self.collector.clock=time.time
        self.collector.settings=Settings(stats_sample_seconds=0.5)
        thread=threading.Thread(target=self.collector.run)
        thread.start()
        try:
            self.assertTrue(entered.wait(1))
            deadline=time.monotonic()+1
            while time.monotonic()<deadline and 'last_sample' not in self.store.metadata():
                time.sleep(.02)
            first=self.store.metadata()['last_sample']
            deadline=time.monotonic()+2
            while time.monotonic()<deadline and self.store.metadata()['last_sample']==first:
                time.sleep(.05)
            self.assertGreater(self.store.metadata()['last_sample'],first)
        finally:
            self.collector.stop_event.set(); release.set(); thread.join(4)
        self.assertFalse(thread.is_alive())

    def test_local_api_rejects_remote_base_and_redirects(self):
        with self.assertRaises(SafeError): module.LocalCollectorApi('abc',base_url='http://example.org')
        api=module.LocalCollectorApi('abc')
        self.assertEqual('http://127.0.0.1:9090',api.base_url)
        self.assertIsNone(module.NoRedirect().redirect_request(None,None,302,'','', 'http://example.org'))


if __name__=='__main__': unittest.main()
