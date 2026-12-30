"""Private, persistent traffic accounting; historical totals are never reconstructed."""
from contextlib import contextmanager
import csv
import datetime as dt
import io
import json
import math
import os
from pathlib import Path
import sqlite3
import stat
import threading
import time
from zoneinfo import ZoneInfo, ZoneInfoNotFoundError

from mihomo_common import SafeError, atomic_write, ensure_private_dir, redact, sanitize

DEFAULT_PATH = Path('/var/lib/mihomo-tui/traffic.sqlite3')
MAX_COUNTER = 2**63 - 1


def local_timezone(name=None):
    if name and name != 'local':
        try:
            return ZoneInfo(str(name)), str(name)
        except (ZoneInfoNotFoundError, ValueError):
            raise SafeError('统计时区无效。') from None
    candidates=[]
    try:
        candidates.append(Path('/etc/timezone').read_text().strip())
    except OSError:
        pass
    try:
        resolved=str(Path('/etc/localtime').resolve())
        if '/zoneinfo/' in resolved:
            candidates.append(resolved.split('/zoneinfo/',1)[1])
    except OSError:
        pass
    for candidate in candidates:
        try:
            return ZoneInfo(candidate),candidate
        except (ZoneInfoNotFoundError,ValueError):
            pass
    zone=dt.datetime.now().astimezone().tzinfo
    return zone,str(zone)


def _counter(value):
    if not isinstance(value,int) or isinstance(value,bool) or not 0 <= value <= MAX_COUNTER:
        raise SafeError('核心流量计数格式无效。')
    return value


def _label(value, fallback):
    if not isinstance(value,str) or not value.strip():
        return fallback
    if '://' in value:
        return '[链接名称已隐藏]'
    return redact(value).strip()[:200] or fallback


def _csv_name(value):
    value=str(value)
    return "'"+value if value[:1] in '=+-@\t\r' else value


class TrafficStore:
    def __init__(self,path=DEFAULT_PATH,timezone_name=None):
        self.path=Path(path)
        self.zone,self.timezone=local_timezone(timezone_name)
        self._lock=threading.RLock()
        self._closed=False
        try:
            ensure_private_dir(self.path.parent)
            try:
                fd=os.open(self.path,os.O_RDWR|os.O_CREAT|os.O_EXCL|os.O_NOFOLLOW,0o600)
                os.close(fd)
            except FileExistsError:
                info=self.path.lstat()
                if (not stat.S_ISREG(info.st_mode) or info.st_uid!=os.geteuid()
                        or info.st_mode&0o077):
                    raise SafeError('统计数据库必须是私有普通文件。')
            self.db=sqlite3.connect(str(self.path),timeout=5,check_same_thread=False)
            self.db.row_factory=sqlite3.Row
            self.db.execute('PRAGMA busy_timeout=5000')
            self.db.execute('PRAGMA journal_mode=WAL')
            self.db.execute('PRAGMA synchronous=FULL')
            with self.db:
                self.db.executescript('''
                CREATE TABLE IF NOT EXISTS meta(key TEXT PRIMARY KEY,value TEXT NOT NULL);
                CREATE TABLE IF NOT EXISTS minute_totals(bucket INTEGER PRIMARY KEY, upload INTEGER NOT NULL,download INTEGER NOT NULL);
                CREATE TABLE IF NOT EXISTS daily_totals(day TEXT PRIMARY KEY,upload INTEGER NOT NULL,download INTEGER NOT NULL);
                CREATE TABLE IF NOT EXISTS minute_rank(bucket INTEGER,dimension TEXT,name TEXT,path TEXT,upload INTEGER NOT NULL,download INTEGER NOT NULL,PRIMARY KEY(bucket,dimension,name,path));
                CREATE TABLE IF NOT EXISTS daily_rank(day TEXT,dimension TEXT,name TEXT,path TEXT,upload INTEGER NOT NULL,download INTEGER NOT NULL,PRIMARY KEY(day,dimension,name,path));
                CREATE TABLE IF NOT EXISTS gaps(start REAL,end REAL,reason TEXT,PRIMARY KEY(start,end,reason));
                CREATE INDEX IF NOT EXISTS gaps_end ON gaps(end);
                ''')
        except SafeError:
            raise
        except (OSError,sqlite3.Error):
            raise SafeError('无法打开本地统计数据库；请检查权限和磁盘空间。') from None

    @contextmanager
    def _transaction(self):
        with self._lock:
            if self._closed:
                raise SafeError('统计数据库已关闭。')
            try:
                self.db.execute('BEGIN IMMEDIATE')
                yield
                self.db.commit()
            except SafeError:
                self.db.rollback()
                raise
            except (sqlite3.Error,OSError):
                self.db.rollback()
                raise SafeError('统计数据库读写失败；请检查磁盘空间。') from None
            except BaseException:
                self.db.rollback()
                raise

    def _get(self,key,default=None):
        row=self.db.execute('SELECT value FROM meta WHERE key=?',(key,)).fetchone()
        return json.loads(row[0]) if row else default

    def _set(self,key,value):
        self.db.execute('INSERT INTO meta VALUES(?,?) ON CONFLICT(key) DO UPDATE SET value=excluded.value',
                        (key,json.dumps(value,ensure_ascii=False,separators=(',',':'))))

    def metadata(self):
        with self._lock:
            try:
                return {row['key']:json.loads(row['value']) for row in self.db.execute('SELECT * FROM meta')
                        if row['key'] not in {'baseline'}}
            except sqlite3.Error:
                raise SafeError('统计数据库读取失败。') from None

    def set_sample_interval(self,seconds):
        if not isinstance(seconds,(int,float)) or isinstance(seconds,bool) or not .25<=seconds<=60:
            raise SafeError('统计采样间隔无效。')
        with self._transaction():
            self._set('sample_seconds',seconds)

    def set_status(self,status,message='',timestamp=None):
        with self._transaction():
            self._set('status',str(status)[:40])
            self._set('message',redact(message))
            self._set('status_at',time.time() if timestamp is None else float(timestamp))

    @staticmethod
    def _connections(items):
        if not isinstance(items,list) or len(items)>50000:
            raise SafeError('核心连接统计格式无效。')
        result={}
        for item in items:
            if not isinstance(item,dict):
                continue
            identifier=item.get('id')
            if not isinstance(identifier,str) or not identifier or len(identifier)>200:
                continue
            try:
                up,down=_counter(item.get('upload',0)),_counter(item.get('download',0))
            except SafeError:
                continue
            metadata=item.get('metadata',{})
            if not isinstance(metadata,dict): metadata={}
            process=metadata.get('process') or metadata.get('processPath')
            if isinstance(process,str): process=process.rsplit('/',1)[-1]
            app=_label(process,'未知应用')
            domain=_label(metadata.get('host'),'IP／未知域名')
            chains=item.get('chains',[])
            if not isinstance(chains,list): chains=[]
            # Mihomo chains lists the final outbound first, followed by its groups.
            outbound=next((c for c in chains if isinstance(c,str) and c),'')
            blocked=outbound.upper() in {'REJECT','REJECT-DROP','REJECTDROP'}
            path=('direct' if outbound.upper() in {'DIRECT','COMPATIBLE','PASS'}
                  else 'proxy' if outbound and not blocked else 'unclassified')
            node=('直连' if path=='direct' else _label(outbound,'未分类'))
            result[identifier]={'upload':up,'download':down,'start':str(item.get('start',''))[:80],
                                'app':app,'domain':domain,'node':node,'path':path,'blocked':blocked}
        return result

    def ingest(self,snapshot,timestamp=None,core_id=None):
        if not isinstance(snapshot,dict): raise SafeError('核心流量统计格式无效。')
        up,down=_counter(snapshot.get('uploadTotal')),_counter(snapshot.get('downloadTotal'))
        ts=time.time() if timestamp is None else float(timestamp)
        if not math.isfinite(ts) or ts<0: raise SafeError('统计采样时间无效。')
        current=self._connections(snapshot.get('connections') or [])
        identity=None if core_id is None else str(core_id)[:200]
        baseline={'upload':up,'download':down,'timestamp':ts,'core_id':identity,'connections':current}
        with self._transaction():
            old=self._get('baseline')
            if self._get('started_at') is None:
                self._set('started_at',ts)
                self._set('aggregation_timezone',self.timezone)
            reset=(not old or self._get('reset_pending',False)
                   or old.get('core_id')!=identity or up<old['upload'] or down<old['download'])
            if old and ts<old['timestamp']:
                raise SafeError('采样时间早于上次记录，请检查机器时钟。')
            self._set('baseline',baseline)
            self._set('last_sample',ts)
            self._set('status','collecting')
            self._set('message','')
            self._set('reset_pending',False)
            if reset:
                return {'baseline':True,'upload':0,'download':0}
            du,dd=up-old['upload'],down-old['download']
            bucket=int(ts//60)*60
            day=dt.datetime.fromtimestamp(ts,self.zone).date().isoformat()
            self.db.execute('INSERT INTO minute_totals VALUES(?,?,?) ON CONFLICT(bucket) DO UPDATE SET upload=upload+excluded.upload,download=download+excluded.download',(bucket,du,dd))
            self.db.execute('INSERT INTO daily_totals VALUES(?,?,?) ON CONFLICT(day) DO UPDATE SET upload=upload+excluded.upload,download=download+excluded.download',(day,du,dd))
            observed=[]
            for ident,item in current.items():
                if item['blocked']: continue
                previous=old.get('connections',{}).get(ident)
                if previous and previous.get('start')==item['start']:
                    # A per-connection reset contributes no invented prior traffic.
                    cu=max(0,item['upload']-previous['upload'])
                    cd=max(0,item['download']-previous['download'])
                else:
                    cu,cd=item['upload'],item['download']
                if cu or cd: observed.append((item,cu,cd))
            raw_u=sum(row[1] for row in observed)
            raw_d=sum(row[2] for row in observed)
            if raw_u>du or raw_d>dd:
                self._set('attribution_warning','连接与总计读取不同步，归因已按方向限制在核心总量内。')
            remaining_u,remaining_d=du,dd
            for index,(item,cu,cd) in enumerate(observed):
                # Floor plus final remainder preserves directional totals when limiting.
                au=(cu if raw_u<=du else (remaining_u if index==len(observed)-1 else cu*du//raw_u))
                ad=(cd if raw_d<=dd else (remaining_d if index==len(observed)-1 else cd*dd//raw_d))
                au,ad=min(au,remaining_u),min(ad,remaining_d)
                remaining_u-=au; remaining_d-=ad
                for dimension in ('app','domain','node'):
                    name=item[dimension]
                    self.db.execute('INSERT INTO minute_rank VALUES(?,?,?,?,?,?) ON CONFLICT(bucket,dimension,name,path) DO UPDATE SET upload=upload+excluded.upload,download=download+excluded.download',(bucket,dimension,name,item['path'],au,ad))
                    self.db.execute('INSERT INTO daily_rank VALUES(?,?,?,?,?,?) ON CONFLICT(day,dimension,name,path) DO UPDATE SET upload=upload+excluded.upload,download=download+excluded.download',(day,dimension,name,item['path'],au,ad))
            return {'baseline':False,'upload':du,'download':dd}

    def record_gap(self,start,end,reason):
        start,end=float(start),float(end)
        if not math.isfinite(start) or not math.isfinite(end) or end<start:
            raise SafeError('采集中断时间无效。')
        with self._transaction():
            self.db.execute('INSERT OR IGNORE INTO gaps VALUES(?,?,?)',(start,end,redact(reason)[:240]))
            self._set('reset_pending',True)

    def _range(self,period,date):
        if period not in {'day','week','month'}: raise SafeError('统计周期必须是日、周或月。')
        try:
            if date is None: chosen=dt.datetime.now(self.zone).date()
            elif isinstance(date,dt.datetime): chosen=date.date()
            elif isinstance(date,dt.date): chosen=date
            else: chosen=dt.date.fromisoformat(str(date))
        except ValueError:
            raise SafeError('统计日期必须为 YYYY-MM-DD。') from None
        if period=='day': first=chosen; end=first+dt.timedelta(days=1)
        elif period=='week': first=chosen-dt.timedelta(days=chosen.weekday()); end=first+dt.timedelta(days=7)
        else:
            first=chosen.replace(day=1)
            end=(first.replace(year=first.year+1,month=1) if first.month==12 else first.replace(month=first.month+1))
        return chosen,first,end

    def query(self,period='day',date=None,rank='app'):
        if rank not in {'app','domain','node'}: raise SafeError('统计排行类型无效。')
        chosen,first,end=self._range(period,date)
        first_s=dt.datetime.combine(first,dt.time(),self.zone).timestamp()
        end_s=dt.datetime.combine(end,dt.time(),self.zone).timestamp()
        with self._lock:
            try:
                totals=self.db.execute('SELECT SUM(upload) upload,SUM(download) download,COUNT(*) count FROM daily_totals WHERE day>=? AND day<?',(first.isoformat(),end.isoformat())).fetchone()
                rows=self.db.execute('SELECT name,SUM(upload) upload,SUM(download) download FROM daily_rank WHERE day>=? AND day<? AND dimension=? GROUP BY name ORDER BY SUM(upload)+SUM(download) DESC,name',(first.isoformat(),end.isoformat(),rank)).fetchall()
                paths=self.db.execute("SELECT path,SUM(upload)+SUM(download) total FROM daily_rank WHERE day>=? AND day<? AND dimension='node' GROUP BY path",(first.isoformat(),end.isoformat())).fetchall()
                gaps=self.db.execute('SELECT start,end,reason FROM gaps WHERE end>=? AND start<? ORDER BY start',(first_s,end_s)).fetchall()
                started=self._get('started_at')
                last=self._get('last_sample')
                status=self._get('status','waiting')
                if status=='collecting' and last is not None and time.time()-last>max(5,3*self._get('sample_seconds',1)):
                    status='stale'
                warning=self._get('attribution_warning','')
                history_timezone=self._get('aggregation_timezone',self.timezone)
                timeline=[]
                if period=='day':
                    minutes=self.db.execute('SELECT bucket,upload,download FROM minute_totals WHERE bucket>=? AND bucket<? ORDER BY bucket',(first_s,end_s)).fetchall()
                    grouped={}
                    for row in minutes:
                        hour=dt.datetime.fromtimestamp(row['bucket'],self.zone).strftime('%H:00')
                        entry=grouped.setdefault(hour,{'label':hour,'upload':0,'download':0,'total':0})
                        entry['upload']+=row['upload']; entry['download']+=row['download']
                        entry['total']=entry['upload']+entry['download']
                    timeline=list(grouped.values())
                else:
                    for row in self.db.execute('SELECT * FROM daily_totals WHERE day>=? AND day<? ORDER BY day',(first.isoformat(),end.isoformat())):
                        timeline.append({'label':row['day'],'upload':row['upload'],'download':row['download'],'total':row['upload']+row['download']})
                has_data=bool(totals['count'])
                upload,download=(totals['upload'],totals['download']) if has_data else (None,None)
                total=(upload+download) if has_data else None
                observed=sum(row['total'] for row in paths)
                path_values={row['path']:row['total'] for row in paths}
                split=({'proxy':path_values.get('proxy',0),'direct':path_values.get('direct',0),
                        'unclassified':max(0,total-path_values.get('proxy',0)-path_values.get('direct',0))}
                       if has_data else {'proxy':None,'direct':None,'unclassified':None})
                coverage=(min(100.,100*observed/total) if total else 100.) if has_data else None
                return {'upload':upload,'download':download,'total':total,'paths':split,'timeline':timeline,
                        'rankings':[{'name':r['name'],'upload':r['upload'],'download':r['download'],'total':r['upload']+r['download']} for r in rows],
                        'coverage':coverage,'attributed_total':observed if has_data else None,
                        'started_at':dt.datetime.fromtimestamp(started,self.zone).isoformat() if started is not None else None,
                        'last_sample':last,'gaps':[dict(row) for row in gaps],'status':status,
                        'period':period,'date':chosen.isoformat(),'rank':rank,'timezone':self.timezone,
                        'range_start':first.isoformat(),'range_end':(end-dt.timedelta(days=1)).isoformat(),
                        'empty_reason':'' if has_data else ('采集刚开始，仅建立基线，尚未记录增量。' if started is not None and first_s<=started<end_s else '此范围没有已采集的历史流量。'),
                        'timeline_reason':'分钟明细已过保留期限，仅有日汇总。' if has_data and period=='day' and not timeline else '',
                        'attribution_warning':warning,
                        'coverage_note':'排行仅含采样时可观察到的连接；短连接可能遗漏，未分类包含核心总量与已归因量的差额。',
                        'history_timezone':history_timezone,
                        'timezone_note':('历史日汇总保留采集时区 '+history_timezone+'；时区修改对新采样生效。' if history_timezone!=self.timezone else ''),
                        'partial_history':started is not None and started>first_s,
                        'message':self._get('message','')}
            except sqlite3.Error:
                raise SafeError('统计数据库查询失败。') from None

    def export_csv(self,path,period='day',date=None,rank='app'):
        out=self.query(period,date,rank)
        target=Path(path)
        try:
            if target.parent.stat().st_uid!=os.geteuid(): raise SafeError('导出目录必须由当前用户所有。')
            stream=io.StringIO(newline='')
            writer=csv.writer(stream)
            writer.writerow(['range_start','range_end','timezone','rank','name','upload_bytes','download_bytes','total_bytes'])
            for row in out['rankings']:
                writer.writerow([out['range_start'],out['range_end'],out['timezone'],rank,_csv_name(row['name']),row['upload'],row['download'],row['total']])
            writer.writerow([out['range_start'],out['range_end'],out['timezone'],'core_total','核心总量',out['upload'],out['download'],out['total']])
            writer.writerow(['coverage_percent',out['coverage']])
            writer.writerow(['coverage_note',out['coverage_note']])
            for gap in out['gaps']:
                writer.writerow(['gap',gap['start'],gap['end'],_csv_name(gap['reason'])])
            atomic_write(target,stream.getvalue(),0o600)
            return {'path':str(target),'message':'流量 CSV 已导出。'}
        except (OSError,ValueError):
            raise SafeError('无法导出流量 CSV。') from None

    def clear(self):
        with self._transaction():
            for table in ('meta','minute_totals','daily_totals','minute_rank','daily_rank','gaps'):
                self.db.execute('DELETE FROM '+table)
        return {'message':'统计历史已清理，下次采样重新建立基线。'}

    def prune(self,minute_days=90,daily_days=365,timestamp=None):
        if (not isinstance(minute_days,int) or not isinstance(daily_days,int)
                or not 1<=minute_days<=3650 or not 1<=daily_days<=36500):
            raise SafeError('统计保留期限无效。')
        ts=time.time() if timestamp is None else float(timestamp)
        cutoff=dt.datetime.fromtimestamp(ts,self.zone).date()-dt.timedelta(days=daily_days)
        with self._transaction():
            for table in ('minute_totals','minute_rank'):
                self.db.execute('DELETE FROM '+table+' WHERE bucket<?',(ts-minute_days*86400,))
            for table in ('daily_totals','daily_rank'):
                self.db.execute('DELETE FROM '+table+' WHERE day<?',(cutoff.isoformat(),))
            self.db.execute('DELETE FROM gaps WHERE end<?',(ts-daily_days*86400,))

    def close(self):
        with self._lock:
            if not self._closed:
                self.db.close()
                self._closed=True
