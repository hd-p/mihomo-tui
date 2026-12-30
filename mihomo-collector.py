#!/usr/bin/python3
"""Independent local Mihomo traffic sampling and scheduled profile updates."""
import argparse
import datetime as dt
import json
import math
import os
from pathlib import Path
import signal
import subprocess
import sys
import threading
import time
import urllib.error
import urllib.parse
import urllib.request

from mihomo_common import SafeError, secure_read
from mihomo_stats import DEFAULT_PATH, TrafficStore


class CollectorError(SafeError):
    def __init__(self,kind,message):
        super().__init__(message)
        self.kind=kind


class NoRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self,request,response,code,message,headers,new_url):
        return None


class LocalCollectorApi:
    def __init__(self,secret,base_url='http://127.0.0.1:9090'):
        if (base_url.rstrip('/')!='http://127.0.0.1:9090'
                or not isinstance(secret,str) or not secret or len(secret)>1024
                or any(ord(c)<32 for c in secret)):
            raise SafeError('采集器仅支持本机受认证的控制接口。')
        self.secret=secret
        self.base_url=base_url.rstrip('/')
        self.opener=urllib.request.build_opener(urllib.request.ProxyHandler({}),NoRedirect())

    def request(self,method,path,payload=None,timeout=5):
        if not isinstance(path,str) or not path.startswith('/') or path.startswith('//'):
            raise SafeError('采集接口路径无效。')
        data=None if payload is None else json.dumps(payload,ensure_ascii=False).encode()
        request=urllib.request.Request(self.base_url+path,data=data,method=method,
                                       headers={'Authorization':'Bearer '+self.secret,'Content-Type':'application/json'})
        try:
            with self.opener.open(request,timeout=timeout) as response:
                content=response.read(8*1024*1024+1)
            if len(content)>8*1024*1024:
                raise CollectorError('invalid_response','控制接口响应超过大小限制。')
            return json.loads(content) if content else {}
        except CollectorError:
            raise
        except urllib.error.HTTPError as error:
            if error.code in (401,403):
                raise CollectorError('authentication_failed','本机控制接口认证失败。') from None
            if 300<=error.code<400:
                raise CollectorError('invalid_response','控制接口重定向已拒绝。') from None
            raise CollectorError('unreachable','本机控制接口请求失败。') from None
        except (ValueError,UnicodeError):
            raise CollectorError('invalid_response','控制接口响应格式无效。') from None
        except Exception:
            raise CollectorError('unreachable','本机控制接口失联。') from None


def core_identity():
    try:
        result=subprocess.run(['systemctl','show','mihomo.service','-p','MainPID','-p','ExecMainStartTimestampMonotonic'],
                              capture_output=True,text=True,timeout=3,check=False)
        values=dict(line.split('=',1) for line in result.stdout.splitlines() if '=' in line)
        pid=int(values.get('MainPID','0'))
        if result.returncode or not pid: return None
        return str(pid)+':'+values.get('ExecMainStartTimestampMonotonic','')
    except Exception:
        return None


def _updated_timestamp(value):
    try:
        if isinstance(value,(int,float)) and not isinstance(value,bool): return float(value)
        if isinstance(value,str): return dt.datetime.fromisoformat(value.replace('Z','+00:00')).timestamp()
    except (ValueError,OverflowError):
        pass
    return 0.


class Collector:
    def __init__(self,api,store,settings=None,profiles=None,core_identity=core_identity,clock=time.time):
        self.api,self.store,self.settings,self.profiles=api,store,settings,profiles
        self.core_identity,self.clock=core_identity,clock
        self.stop_event=threading.Event()
        self.gap_start=None
        self.gap_reason=''
        self.first_step=True
        self.next_prune=0
        self.schedules={}
        self.last_result={'status':'waiting','message':''}
        self.maintenance_errors=[]
        self.background_maintenance=False
        self.last_sample_interval=None

    def values(self):
        if self.settings is None: return {}
        try: return self.settings.load()
        except Exception: return {}

    def _failure(self,kind,message,now):
        if self.gap_start is None:
            try: self.gap_start=self.store.metadata().get('last_sample',now)
            except Exception: self.gap_start=now
        self.gap_reason=message
        self.last_result={'status':kind,'message':message}
        try: self.store.set_status(kind,message,now)
        except Exception: pass
        return self.last_result

    def _maintenance(self,now,values):
        if now>=self.next_prune:
            self.store.prune(minute_days=int(values.get('stats_minute_days',90)),
                             daily_days=int(values.get('stats_daily_days',365)),timestamp=now)
            self.next_prune=now+3600
        if self.profiles is None: return
        default_interval=int(values.get('auto_update_seconds',0))
        retry=max(10,int(values.get('retry_seconds',300)))
        try:
            rows=self.profiles.list()
        except Exception:
            self.maintenance_errors=[{'message':'无法读取配置更新计划。','at':now}]
            return
        for row in rows:
            if self.stop_event.is_set(): break
            if row.get('source') not in {'url','remote','subscription'}: continue
            ident=row.get('id')
            interval=int(row.get('interval_seconds') or default_interval)
            if not ident or interval<=0: continue
            metadata_due=_updated_timestamp(row.get('updated_at'))+interval
            if row.get('last_error'):
                metadata_due=max(metadata_due,_updated_timestamp(row.get('last_attempt'))+retry)
            next_at=self.schedules.get(ident,metadata_due)
            if now<next_at: continue
            try:
                self.profiles.update(ident)
                self.schedules[ident]=now+interval
            except Exception:
                self.schedules[ident]=now+retry
                self.maintenance_errors.append({'id':str(ident),'message':'配置定时更新失败，按重试间隔稍后重试。','at':now})
                self.maintenance_errors=self.maintenance_errors[-30:]

    def step(self):
        now=self.clock()
        values=self.values()
        identity=self.core_identity()
        if identity is None:
            result=self._failure('service_stopped','Mihomo 服务已停止，采集等待核心启动。',now)
            # Local profile management remains independent of traffic sampling.
            if not self.background_maintenance:
                try: self._maintenance(now,values)
                except Exception: pass
            return result
        try:
            snapshot=self.api.request('GET','/connections',timeout=max(2,min(10,float(values.get('stats_sample_seconds',1))*2)))
        except CollectorError as error:
            return self._failure(error.kind,str(error),now)
        except Exception:
            return self._failure('unreachable','本机控制接口失联。',now)
        try:
            sample_interval=float(values.get('stats_sample_seconds',1))
            if self.last_sample_interval!=sample_interval:
                self.store.set_sample_interval(sample_interval)
                self.last_sample_interval=sample_interval
            if self.first_step:
                meta=self.store.metadata()
                previous=meta.get('last_sample')
                threshold=max(5,3*float(values.get('stats_sample_seconds',1)))
                if previous is not None and now-previous>threshold and self.gap_start is None:
                    self.gap_start=previous;self.gap_reason='采集器未运行或采集进程已重启。'
                self.first_step=False
            if self.gap_start is not None:
                self.store.record_gap(self.gap_start,now,self.gap_reason)
                self.gap_start=None
            self.store.ingest(snapshot,timestamp=now,core_id=identity)
        except Exception:
            return self._failure('database_error','流量记录失败，请检查数据库权限和磁盘空间。',now)
        if not self.background_maintenance:
            try:
                self._maintenance(now,values)
            except Exception:
                self.maintenance_errors.append({'message':'统计清理或后台更新未完成。','at':now})
                self.maintenance_errors=self.maintenance_errors[-30:]
        self.last_result={'status':'collecting','message':''}
        return self.last_result

    def _maintenance_loop(self):
        while not self.stop_event.is_set():
            try:
                self._maintenance(self.clock(),self.values())
            except Exception:
                self.maintenance_errors.append({'message':'统计清理或后台更新未完成。','at':self.clock()})
                self.maintenance_errors=self.maintenance_errors[-30:]
            self.stop_event.wait(1)

    def run(self):
        self.background_maintenance=True
        worker=threading.Thread(target=self._maintenance_loop,name='mihomo-profile-updates',daemon=False)
        worker.start()
        logged_status=None
        try:
            while not self.stop_event.is_set():
                start=time.monotonic()
                result=self.step()
                if result['status']!=logged_status:
                    print(json.dumps(result,ensure_ascii=False),flush=True)
                    logged_status=result['status']
                seconds=max(.25,min(60,float(self.values().get('stats_sample_seconds',1))))
                self.stop_event.wait(max(.05,seconds-(time.monotonic()-start)))
        finally:
            self.stop_event.set()
            # Complete an in-flight configuration transaction before service shutdown.
            worker.join()
            self.background_maintenance=False


def main(argv=None):
    parser=argparse.ArgumentParser(description='Mihomo 本机后台流量采集')
    parser.add_argument('--state-dir',type=Path,default=DEFAULT_PATH.parent)
    parser.add_argument('--once',action='store_true')
    args=parser.parse_args(argv)
    store=None
    try:
        from mihomo_settings import SettingsStore
        from mihomo_profiles import ProfileManager
        settings=SettingsStore(root=args.state_dir)
        values=settings.load()
        secret=secure_read('/etc/mihomo/controller.secret',max_bytes=4096,expected_uid=0).decode().strip()
        api=LocalCollectorApi(secret)
        store=TrafficStore(args.state_dir/'traffic.sqlite3',timezone_name=values.get('stats_timezone'))
        profiles=ProfileManager(api,root=args.state_dir)
        collector=Collector(api,store,settings=settings,profiles=profiles)
        for sig in (signal.SIGTERM,signal.SIGINT):
            signal.signal(sig,lambda *_:collector.stop_event.set())
        if args.once:
            result=collector.step()
            print(json.dumps(result,ensure_ascii=False))
            return 0 if result['status']=='collecting' else 1
        collector.run()
        return 0
    except SafeError as error:
        print(str(error),file=sys.stderr)
        return 1
    except Exception:
        print('后台采集器启动失败，请检查服务环境和本地配置。',file=sys.stderr)
        return 1
    finally:
        if store is not None: store.close()


if __name__=='__main__': raise SystemExit(main())
