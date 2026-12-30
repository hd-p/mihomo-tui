import csv
import datetime as dt
import os
from pathlib import Path
import tempfile
import time
import unittest

from mihomo_stats import TrafficStore
from mihomo_common import SafeError


def snapshot(up, down, connections=()):
    return {'uploadTotal': up, 'downloadTotal': down, 'connections': list(connections)}


def conn(id='one', up=0, down=0, chains=('香港01', 'PROXY'), **metadata):
    return {'id': id, 'upload': up, 'download': down, 'chains': list(chains), 'metadata': metadata}


class TrafficStoreTests(unittest.TestCase):
    def setUp(self):
        self.temp = tempfile.TemporaryDirectory()
        self.root = Path(self.temp.name)
        self.path = self.root / 'traffic.sqlite3'
        self.store = TrafficStore(self.path, timezone_name='Asia/Shanghai')
        self.t = dt.datetime(2026,12,27,0,0,tzinfo=dt.timezone(dt.timedelta(hours=8))).timestamp()

    def tearDown(self):
        self.store.close()
        self.temp.cleanup()

    def query(self, **kwargs):
        return self.store.query(date='2026-12-27', **kwargs)

    def test_first_sample_is_baseline_and_not_fabricated_history(self):
        self.store.ingest(snapshot(100000,200000), self.t, 'pid:1')
        out=self.query()
        self.assertIsNone(out['total'])
        self.assertEqual([],out['timeline'])
        self.assertTrue(out['empty_reason'])
        self.assertTrue(out['started_at'])

    def test_core_total_and_unknown_short_connections_remain_distinct(self):
        self.store.ingest(snapshot(100,200,[conn(up=20,down=30,process='curl',host='example.org')]),self.t,'pid:1')
        self.store.ingest(snapshot(140,300,[conn(up=30,down=80,process='curl',host='example.org')]),self.t+1,'pid:1')
        out=self.query()
        self.assertEqual((40,100,140),(out['upload'],out['download'],out['total']))
        self.assertEqual({'proxy':60,'direct':0,'unclassified':80},out['paths'])
        self.assertAlmostEqual(100*60/140,out['coverage'])
        self.assertEqual({'name':'curl','upload':10,'download':50,'total':60},out['rankings'][0])

    def test_new_connection_and_direct_attribution(self):
        self.store.ingest(snapshot(0,0),self.t,'one')
        self.store.ingest(snapshot(10,30,[conn(up=10,down=30,chains=('DIRECT',),processPath='/usr/bin/wget')]),self.t+1,'one')
        out=self.query(rank='domain')
        self.assertEqual(40,out['paths']['direct'])
        self.assertEqual('IP／未知域名',out['rankings'][0]['name'])
        self.assertEqual('wget',self.query()['rankings'][0]['name'])

    def test_restart_and_counter_reset_never_double_count(self):
        self.store.ingest(snapshot(100,100),self.t,'one')
        self.store.ingest(snapshot(110,120),self.t+1,'one')
        self.store.ingest(snapshot(80,80),self.t+2,'two')
        self.store.ingest(snapshot(85,86),self.t+3,'two')
        self.store.ingest(snapshot(0,0),self.t+4,'two')
        self.store.ingest(snapshot(3,4),self.t+5,'two')
        self.assertEqual(48,self.query()['total'])

    def test_persisted_baseline_survives_store_reopen(self):
        self.store.ingest(snapshot(10,10,[conn(up=2,down=2)]),self.t,'one')
        self.store.close()
        self.store=TrafficStore(self.path,timezone_name='Asia/Shanghai')
        self.store.ingest(snapshot(20,20,[conn(up=4,down=4)]),self.t+1,'one')
        self.assertEqual(20,self.query()['total'])
        self.assertEqual(4,self.query()['paths']['proxy'])

    def test_gap_is_visible_and_resume_starts_new_baseline(self):
        self.store.ingest(snapshot(0,0),self.t,'one')
        self.store.ingest(snapshot(10,10),self.t+1,'one')
        self.store.record_gap(self.t+1,self.t+100,'控制接口失联')
        self.store.ingest(snapshot(1000,1000),self.t+100,'one')
        self.store.ingest(snapshot(1005,1005),self.t+101,'one')
        out=self.query()
        self.assertEqual(30,out['total'])
        self.assertEqual(1,len(out['gaps']))
        self.assertEqual('控制接口失联',out['gaps'][0]['reason'])

    def test_unknown_metadata_and_no_chain_are_explicit(self):
        self.store.ingest(snapshot(0,0),self.t,'one')
        self.store.ingest(snapshot(1,9,[conn(up=1,down=9,chains=())]),self.t+1,'one')
        self.assertEqual('未知应用',self.query()['rankings'][0]['name'])
        self.assertEqual('未分类',self.query(rank='node')['rankings'][0]['name'])
        self.assertEqual(10,self.query()['paths']['unclassified'])

    def test_rejected_connections_are_not_successful_traffic(self):
        self.store.ingest(snapshot(0,0),self.t,'one')
        self.store.ingest(snapshot(10,20,[conn(up=10,down=20,chains=('REJECT',))]),self.t+1,'one')
        self.assertEqual([],self.query()['rankings'])
        self.assertEqual(0,self.query()['coverage'])

    def test_racy_attribution_is_bounded_by_core_direction_totals(self):
        self.store.ingest(snapshot(0,0),self.t,'one')
        self.store.ingest(snapshot(10,10,[conn(up=100,down=200)]),self.t+1,'one')
        out=self.query()
        self.assertEqual(20,sum(out['paths'].values()))
        self.assertEqual(20,out['rankings'][0]['total'])
        self.assertEqual(100,out['coverage'])
        self.assertTrue(out['attribution_warning'])

    def test_timezone_day_week_and_month_boundaries(self):
        self.store.ingest(snapshot(0,0),self.t-2,'one')
        self.store.ingest(snapshot(10,10),self.t-1,'one')
        self.store.ingest(snapshot(20,20),self.t+1,'one')
        self.assertEqual(20,self.query()['total'])
        self.assertEqual(40,self.query(period='week')['total'])
        self.assertEqual(40,self.query(period='month')['total'])
        self.assertEqual('Asia/Shanghai',self.query()['timezone'])
        self.assertEqual('00:00',self.query()['timeline'][0]['label'])

    def test_csv_and_private_database(self):
        self.store.ingest(snapshot(0,0),self.t,'one')
        self.store.ingest(snapshot(2,3,[conn(up=2,down=3,process='=BAD()')]),self.t+1,'one')
        target=self.root/'export.csv'
        self.store.export_csv(target,'day','2026-12-27','app')
        rows=list(csv.reader(target.read_text().splitlines()))
        self.assertTrue(any(len(row)>4 and row[4]=="'=BAD()" for row in rows))
        self.assertEqual(0o600,self.path.stat().st_mode&0o777)
        self.assertEqual(0o600,target.stat().st_mode&0o777)

    def test_clear_resets_baseline_and_history(self):
        self.store.ingest(snapshot(0,0),self.t,'one')
        self.store.ingest(snapshot(2,3),self.t+1,'one')
        self.store.clear()
        self.assertIsNone(self.query()['total'])
        self.store.ingest(snapshot(200,300),self.t+2,'one')
        self.assertIsNone(self.query()['total'])

    def test_prune_keeps_daily_history_after_minute_retention(self):
        self.store.ingest(snapshot(0,0),self.t,'one')
        self.store.ingest(snapshot(2,3),self.t+1,'one')
        self.store.prune(minute_days=1,daily_days=365,timestamp=self.t+2*86400)
        out=self.query()
        self.assertEqual(5,out['total'])
        self.assertEqual([],out['timeline'])
        self.assertTrue(out['timeline_reason'])
        self.store.prune(minute_days=1,daily_days=1,timestamp=self.t+2*86400)
        self.assertIsNone(self.query()['total'])

    def test_malformed_snapshot_and_symlink_database_fail_safely(self):
        with self.assertRaises(SafeError): self.store.ingest(snapshot(True,1),self.t,'one')
        link=self.root/'link.sqlite3'
        link.symlink_to(self.path)
        with self.assertRaises(SafeError): TrafficStore(link)

    def test_null_connections_are_valid_empty_core_state(self):
        self.store.ingest({"uploadTotal": 0, "downloadTotal": 0, "connections": None}, self.t, "one")
        self.store.ingest({"uploadTotal": 1, "downloadTotal": 2, "connections": None}, self.t+1, "one")
        self.assertEqual(3, self.query()["total"])

    def test_collector_stale_state_is_not_presented_as_live(self):
        old=time.time()-100
        self.store.ingest(snapshot(0,0),old,'one')
        self.assertEqual('stale',self.store.query()['status'])

    def test_timezone_change_keeps_historical_daily_aggregation_label(self):
        self.store.ingest(snapshot(0,0),self.t,'one')
        self.store.ingest(snapshot(10,20),self.t+1,'one')
        self.store.close()
        self.store=TrafficStore(self.path,timezone_name='UTC')
        out=self.store.query(date='2026-12-27')
        self.assertEqual('Asia/Shanghai',out['history_timezone'])
        self.assertTrue(out['timezone_note'])

    def test_unknown_period_or_rank_is_rejected(self):
        with self.assertRaises(SafeError): self.query(period='year')
        with self.assertRaises(SafeError): self.query(rank='password')


if __name__=='__main__': unittest.main()
