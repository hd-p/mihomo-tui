"""Six-page application backend; local transactions and explicit remote auth."""
from concurrent.futures import ThreadPoolExecutor, as_completed
from datetime import datetime, timezone
import copy
import json
import os
from pathlib import Path
import re
import subprocess
import threading
import time
import urllib.error
import urllib.parse
import urllib.request

import yaml

from mihomo_common import SafeError, atomic_write, ensure_private_dir, file_lock, redact, sanitize, secure_read
from mihomo_settings import BASIC_KEYS, SettingsStore

VERSION = '1.2.0'
STATE_DIR = Path('/var/lib/mihomo-tui')
GROUP_TYPES = {'selector', 'select', 'urltest', 'fallback', 'loadbalance', 'relay'}
BUILTIN_TYPES = {'direct', 'reject', 'rejectdrop', 'pass', 'compatible'}
META = re.compile(r'^(?:剩余流量|距离下次重置|套餐到期|建议[:：]|[放防]丢失官网|(?:流量|到期|订阅|官网|客服)[:：]|(?:traffic|expire|expiry|quota|reset|website|account|remaining)\b)', re.I)


class NoRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, *args, **kwargs):
        raise SafeError('控制接口不允许重定向。')


class ExplicitApi:
    """Never inherits the local controller secret for another address."""
    def __init__(self, base_url, secret=''):
        self.base_url = base_url.rstrip('/')
        self.secret = secret
        self.opener = urllib.request.build_opener(urllib.request.ProxyHandler({}), NoRedirect())

    def request(self, method, path, payload=None, timeout=7):
        if not isinstance(path, str) or not path.startswith('/') or path.startswith('//'):
            raise SafeError('控制接口路径无效。')
        data = None if payload is None else json.dumps(payload, ensure_ascii=False).encode()
        headers = {'Content-Type': 'application/json'}
        if self.secret:
            headers['Authorization'] = 'Bearer ' + self.secret
        req = urllib.request.Request(self.base_url + path, data=data, method=method, headers=headers)
        try:
            with self.opener.open(req, timeout=timeout) as stream:
                content = stream.read(4*1024*1024 + 1)
            if len(content) > 4*1024*1024:
                raise SafeError('控制接口响应过大。')
            return json.loads(content) if content else {}
        except urllib.error.HTTPError as e:
            error = SafeError({401:'控制接口认证失败。',403:'控制接口认证失败。',404:'当前核心未提供此接口。'}.get(e.code,'控制接口拒绝请求。'))
            error.code = 'authentication' if e.code in (401,403) else 'unsupported' if e.code == 404 else 'request'
            raise error from None
        except SafeError:
            raise
        except (urllib.error.URLError, OSError):
            error = SafeError('控制接口失联。'); error.code = 'unreachable'
            raise error from None
        except Exception:
            error = SafeError('控制接口响应格式无效。'); error.code = 'invalid_response'
            raise error from None


def normalized_type(value):
    return re.sub(r'[-_ ]', '', str(value).lower())


def stamp():
    return datetime.now(timezone.utc).isoformat(timespec='seconds')


class AppBackend:
    def __init__(self, control, proxy, tun, state_dir=STATE_DIR, runner=None, lock_file='/run/lock/mihomo-apply-subscription.lock'):
        self.control, self.proxy, self.tun = control, proxy, tun
        self.local_api = control.api
        self.api = self.local_api
        self.state_dir = ensure_private_dir(state_dir)
        self.lock_file = Path(lock_file)
        self.runner = runner or subprocess.run
        self.settings = SettingsStore(self.state_dir)
        self.logs = []
        self.last_error = ''
        self.message = ''
        self._cache = {}
        self._delay = {}
        self._providers = {}
        self._proxy_map = {}
        self._mu = threading.RLock()
        self._counter = None
        self._trend = []
        self._exit = {}
        self._last_journal = 0
        self._journal = []
        self._credential_cache=set()
        self._credentials_at=float('-inf')
        self.profiles = None
        self.stats = None
        self._configure_api()

    @property
    def is_local(self):
        return self.api.base_url.rstrip('/') == self.local_api.base_url.rstrip('/')

    def _configure_api(self):
        cfg = self.settings.load(include_secrets=True)
        local_url = self.local_api.base_url.rstrip('/')
        if cfg['control_url'].rstrip('/') == local_url and not cfg['control_token']:
            self.api = self.local_api
        else:
            # An explicit token is attached only to the explicitly configured address.
            self.api = ExplicitApi(cfg['control_url'], cfg['control_token'])
        self._cache = {}

    def _profile_manager(self):
        if self.profiles is None:
            from mihomo_profiles import ProfileManager
            self.profiles = ProfileManager(self.local_api, root=self.state_dir,
                                          config_file=self.control.config_file, expected_uid=os.geteuid(),
                                          lock_file=self.lock_file)
        return self.profiles

    def _traffic(self):
        cfg = self.settings.load()
        from mihomo_stats import TrafficStore
        if self.stats is None:
            self.stats = TrafficStore(self.state_dir/'traffic.sqlite3', timezone_name=cfg['stats_timezone'])
        elif getattr(self.stats, 'timezone_name', cfg['stats_timezone']) != cfg['stats_timezone']:
            self.stats.close()
            self.stats = TrafficStore(self.state_dir/'traffic.sqlite3', timezone_name=cfg['stats_timezone'])
        return self.stats

    def _safe(self, value):
        text = redact(value)
        secrets = {getattr(self.local_api,'secret',''),getattr(self.api,'secret','')}
        if time.monotonic()-self._credentials_at>5:
            found=set()
            for path in (Path(self.control.config_file),Path('/var/lib/mihomo/providers/subscription.yaml')):
                try:
                    data=yaml.safe_load(secure_read(path,max_bytes=10*1024*1024))
                    pending=[data]; seen=set(); count=0
                    while pending and count<5000:
                        node=pending.pop(); count+=1
                        if isinstance(node,(dict,list)):
                            if id(node) in seen: continue
                            seen.add(id(node))
                        if isinstance(node,dict):
                            for key,child in node.items():
                                if isinstance(child,str) and len(child)>=6 and re.fullmatch(r'(?i)(?:secret|password|passwd|token|api[_-]?key|uuid|private[_-]?key|pre[_-]?shared[_-]?key|client[_-]?(?:id|key))',str(key)):
                                    found.add(child)
                                elif isinstance(child,(dict,list)): pending.append(child)
                        elif isinstance(node,list): pending.extend(node)
                except Exception: pass
            self._credential_cache=found
            self._credentials_at=time.monotonic()
        secrets.update(self._credential_cache)
        try:
            cfg = self.settings.load(include_secrets=True)
            secrets.add(cfg.get('control_token',''))
        except Exception:
            pass
        for secret in secrets:
            if secret:
                text = text.replace(secret, '[已隐藏]')
        # URLs in core/service logs can contain unlabelled subscription credentials.
        text = re.sub(r'https?://[^\s<>]+', '[链接已隐藏]', text, flags=re.I)
        text = re.sub(r'(?i)(?:ss|ssr|vmess|vless|trojan|hysteria2?|tuic)://[^\s]+', '[节点凭据已隐藏]', text)
        return text

    def _log(self, level, message):
        item = {'time':stamp(),'level':level,'message':self._safe(message)}
        with self._mu:
            self.logs.append(item)
            self.logs[:] = self.logs[-200:]
            self.message = item['message']
            if level == 'error':
                self.last_error = item['message']

    def _run(self, cmd, timeout=10):
        try:
            return self.runner(cmd, stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True, timeout=timeout, check=False)
        except Exception:
            raise SafeError('本机服务操作未完成。') from None

    def _service(self):
        if not self.is_local:
            return {'active':None,'enabled':None,'scope':'remote','version':'','uptime':None,'connections':None,'memory':None}
        try:
            result = self._run(['systemctl','show','mihomo.service','-p','ActiveState','-p','UnitFileState','-p','MainPID','-p','MemoryCurrent','-p','ActiveEnterTimestampMonotonic'])
            fields = dict(line.split('=',1) for line in result.stdout.splitlines() if '=' in line)
            started = float(fields.get('ActiveEnterTimestampMonotonic','0')) / 1000000
            return {'active': fields.get('ActiveState')=='active', 'enabled':fields.get('UnitFileState')=='enabled',
                    'state':fields.get('ActiveState','unknown'),'pid':int(fields.get('MainPID','0')),
                    'memory':int(fields.get('MemoryCurrent','0')) if fields.get('MemoryCurrent','0').isdigit() else None,
                    'uptime':max(0,time.monotonic()-started) if started else None,'scope':'local'}
        except Exception:
            return {'active':None,'enabled':None,'state':'unknown','scope':'local'}

    def _groups_nodes(self, context):
        proxy_data = self.api.request('GET','/proxies')
        raw = proxy_data.get('proxies',{}) if isinstance(proxy_data,dict) else {}
        if not isinstance(raw,dict):
            raise SafeError('代理列表格式无效。')
        providers = self.api.request('GET','/providers/proxies')
        providers = providers.get('providers',{}) if isinstance(providers,dict) else {}
        if not isinstance(providers,dict): providers = {}
        provider_for = {}
        merged = dict(raw)
        for provider, info in providers.items():
            if not isinstance(info,dict): continue
            for node in info.get('proxies') or []:
                if isinstance(node,dict) and isinstance(node.get('name'),str):
                    merged.setdefault(node['name'],node)
                    provider_for[node['name']] = provider
        groups = []
        for name, info in raw.items():
            if not isinstance(info,dict): continue
            typ = normalized_type(info.get('type',''))
            if isinstance(info.get('all'),list) or typ in GROUP_TYPES:
                groups.append({'name':name,'type':str(info.get('type','')),'now':str(info.get('now') or ''),
                               'manual':typ in {'selector','select'},'all':[n for n in info.get('all',[]) if isinstance(n,str)]})
        requested = context.get('group')
        group = next((g for g in groups if g['name']==requested), None)
        if group is None:
            group = next((g for g in groups if g['name']=='PROXY'), next((g for g in groups if g['name']!='GLOBAL'), groups[0] if groups else {}))
        nodes = []
        for name in group.get('all',[]):
            info = merged.get(name,{})
            typ = normalized_type(info.get('type',''))
            if META.search(name.strip()) or re.search('https?://',name,re.I): continue
            if typ in {'reject','rejectdrop','compatible','pass'}: continue
            # Subgroups and DIRECT remain meaningful choices in an arbitrary selector.
            delay = self._delay.get(name,{})
            history = info.get('history') or []
            last = history[-1] if history and isinstance(history[-1],dict) else {}
            measured = delay.get('delay',last.get('delay'))
            if isinstance(measured,bool) or not isinstance(measured,(int,float)) or measured<0: measured = None
            failed_history = not delay and info.get('alive') is False
            if failed_history: measured = None
            nodes.append({'index':len(nodes)+1,'name':name,'type':str(info.get('type','Unknown')),
                          'delay':measured,'tested':bool(delay) or bool(last),'tested_at':delay.get('tested_at',last.get('time')),
                          'status':delay.get('status','failed' if failed_history else 'available' if measured is not None else 'untested'),
                          'last_success_at':delay.get('last_success_at',last.get('time') if measured else None),
                          'provider':provider_for.get(name),'group':typ in GROUP_TYPES,'testable':typ not in BUILTIN_TYPES})
        with self._mu:
            self._providers = providers; self._proxy_map = merged
        return groups, nodes, group.get('now',''), group.get('name','')

    def _journal_logs(self):
        if time.monotonic()-self._last_journal < 5: return self._journal
        self._last_journal = time.monotonic()
        try:
            result = self._run(['journalctl','-u','mihomo.service','-u','mihomo-tui-collector.service','-n','160','--no-pager','-o','json'],timeout=5)
            items=[]
            for line in result.stdout.splitlines():
                try:
                    item=json.loads(line)
                    level={'0':'error','1':'error','2':'error','3':'error','4':'warning','5':'info','6':'info','7':'debug'}.get(str(item.get('PRIORITY','6')),'info')
                    when=datetime.fromtimestamp(int(item.get('__REALTIME_TIMESTAMP','0'))/1000000,timezone.utc).isoformat(timespec='seconds')
                    items.append({'time':when,'level':level,'message':self._safe(item.get('MESSAGE',''))})
                except Exception: continue
            self._journal=items
        except Exception: pass
        return self._journal

    def _diagnostics(self, context, core, api):
        providers=[]
        for kind,path in [('proxy','/providers/proxies'),('rule','/providers/rules')]:
            try:
                data=self.api.request('GET',path).get('providers',{})
                for name,info in data.items():
                    if not isinstance(info,dict): continue
                    providers.append({'name':sanitize(name),'kind':kind,'updated_at':info.get('updatedAt'),
                                      'count':len(info.get('proxies') or []) if kind=='proxy' else info.get('ruleCount'),
                                      'status':'available' if info.get('updatedAt') or info.get('vehicleType') else 'unknown'})
            except Exception: pass
        all_logs = self._journal_logs() + list(self.logs)
        counts = {level: sum(x.get('level') == level for x in all_logs)
                  for level in ('debug', 'info', 'warning', 'error')}
        counts['all'] = len(all_logs)
        level=context.get('log_level','all'); search=str(context.get('log_search','')).casefold()
        logs=[x for x in all_logs if (level in ('all','',None) or x['level']==level) and (not search or search in x['message'].casefold())]
        return {'logs':logs,'log_counts':counts,'providers':providers,'status':{'core':core,'api':api,'proxy_scope':'GNOME 桌面；终端、Docker 和服务各自设置'},
                'about':{'version':VERSION,'config_path':str(self.control.config_file),'state_path':str(self.state_dir),'database':str(self.state_dir/'traffic.sqlite3'),'control_url':self.settings.load()['control_url'],
                         'shortcuts':'1–6 页面 · Tab 切区 · ↑↓ 移动 · Enter 操作 · ? 帮助 · q 退出'},'last_error':self.last_error}

    def snapshot(self, page=0, context=None):
        context=context or {}; core=self._service(); cfg=self.settings.load()
        cfg['mixed_port'] = None
        result={'core':core,'settings':cfg,'api':{'status':'connected','message':''},'message':self.message,'updated_at':stamp(),'cached':False}
        try:
            config=self.api.request('GET','/configs',timeout=3)
            if not isinstance(config,dict): raise SafeError('核心配置响应格式无效。')
            port = config.get('mixed-port')
            if type(port) is int and 1 <= port <= 65535:
                cfg['mixed_port'] = port
                core['mixed_port'] = port
                if self.is_local and hasattr(self.proxy, 'configure_port'):
                    self.proxy.configure_port(port)
            groups,nodes,selected,group = self._groups_nodes(context)
            try:
                version=self.api.request('GET','/version',timeout=3).get('version','')
            except Exception: version=self._cache.get('core',{}).get('version','')
            core['version']=sanitize(version)
            result.update(mode=str(config.get('mode','unknown')).lower(),groups=groups,nodes=nodes,selected=selected,group=group,
                          lan={'enabled':bool(config.get('allow-lan',False)),'address':str(config.get('bind-address','127.0.0.1')),'port':config.get('mixed-port') or config.get('port')},
                          local_proxy='127.0.0.1:'+str(config.get('mixed-port') or config.get('port') or 7890))
            core['allow_lan']=bool(config.get('allow-lan',False)); core['lan']=core['allow_lan']
            try:
                conn=self.api.request('GET','/connections',timeout=3)
                core['connections']=len(conn.get('connections') or [])
                up,down=conn.get('uploadTotal'),conn.get('downloadTotal')
                core['upload']=up; core['download']=down
                core['upload_total']=up; core['download_total']=down
                now=time.monotonic(); previous=self._counter
                rates={'upload':None,'download':None}
                if previous and now>previous[0] and all(isinstance(v,(int,float)) for v in (up,down,previous[1],previous[2])) and up>=previous[1] and down>=previous[2] and previous[3]==core.get('pid'):
                    rates={'upload':(up-previous[1])/(now-previous[0]),'download':(down-previous[2])/(now-previous[0])}
                self._counter=(now,up,down,core.get('pid')); self._trend=(self._trend+[rates])[-30:]
                result['realtime']={**rates,'trend':list(self._trend)}
                core['upload_rate']=rates['upload']; core['download_rate']=rates['download']
            except Exception: result['realtime']={'upload':None,'download':None,'trend':list(self._trend)}
            with self._mu:
                self._cache=copy.deepcopy(result)
        except Exception as error:
            status=getattr(error,'code','unreachable')
            if core.get('active') is False and self.is_local: status='stopped'
            api={'status':status,'message':self._safe(error) if 'SafeError' in [x.__name__ for x in type(error).__mro__] else '控制接口失联。'}
            with self._mu:
                cached=copy.deepcopy(self._cache)
            result={**cached,**result,'api':api,'cached':bool(cached),'last_success_at':cached.get('updated_at')}
            for key, default in [('mode','unknown'),('selected',''),('groups',[]),('nodes',[])]: result.setdefault(key,default)
        for name,adapter in [('system_proxy',self.proxy),('tun',self.tun)]:
            try: result[name]=adapter.status()
            except Exception: result[name]={'enabled':False,'available':False,'pending':False,'message':'本机网络状态读取失败。'}
        try: result['profiles']=self._profile_manager().list()
        except Exception: result['profiles']=[]
        if page in (0,3):
            try:
                store = self._traffic()
                period = 'day' if page == 0 else context.get('period', 'day')
                date = None if page == 0 else context.get('date')
                rank = context.get('rank', 'app')
                result['stats'] = store.query(period=period, date=date, rank=rank)
                if page == 3:
                    # All panels use the date actually resolved by the first
                    # query so midnight cannot split their selected periods.
                    chosen = result['stats'].get('date', date)
                    rankings = {rank: result['stats'].get('rankings', [])}
                    for dimension in ('app', 'domain', 'node'):
                        if dimension != rank:
                            rankings[dimension] = store.query(period=period, date=chosen,
                                                             rank=dimension).get('rankings', [])
                    result['stats']['rankings_by'] = rankings
            except Exception: result['stats']={'empty_reason':'流量采集尚未开始，或统计数据库暂时不可用。','status':'unavailable','rankings':[],'timeline':[],'paths':{}}
        else: result['stats']=self._cache.get('stats',{})
        result['diagnostics']=self._diagnostics(context,core,result['api']) if page==5 else {'last_error':self.last_error,'logs':list(self.logs),'providers':[],'about':{'version':VERSION}}
        result['exit']=dict(self._exit)
        return result

    def _require_local(self):
        if not self.is_local:
            raise SafeError('此操作管理运行机器上的服务和配置，请先切回本地控制接口。')

    def _export_path(self, value, default_name):
        directory=ensure_private_dir(self.state_dir/'exports')
        target=Path(value) if value else directory/default_name
        resolved=target.resolve()
        state=self.state_dir.resolve()
        reserved=[Path('/etc'),Path('/usr'),Path('/run'),Path('/var/lib/mihomo'),Path('/var/lib/mihomo-menu')]
        if (resolved==Path(self.control.config_file).resolve() or
                any(resolved==p or p in resolved.parents for p in reserved) or
                (resolved==state or state in resolved.parents) and not (directory.resolve() in resolved.parents)):
            raise SafeError('导出不能覆盖核心配置、认证或工具状态文件。')
        return target

    def _locked(self):
        return file_lock(self.lock_file)

    def _select(self, payload):
        profile_id=None
        with self._locked():
            if self.is_local:
                try:
                    manager=self._profile_manager()
                    if manager.journal_file.exists(): raise SafeError('配置恢复正在进行，请先查看配置页。')
                    profile_id=manager._read_index().get('active')
                except SafeError:
                    raise
                except Exception:
                    self._log('warning','暂时无法读取配置选择记录。')
            groups,nodes,_,_=self._groups_nodes({'group':payload.get('group')})
            group=next((g for g in groups if g['name']==payload.get('group')),None)
            if not group or not group['manual']: raise SafeError('此策略组由核心自动选择，不能手动切换。')
            name=payload.get('name')
            if name not in [n['name'] for n in nodes]: raise SafeError('当前组中没有此可选项。')
            path='/proxies/'+urllib.parse.quote(group['name'],safe='')
            try:
                self.api.request('PUT',path,{'name':name})
                if self.api.request('GET',path).get('now')!=name: raise SafeError('节点选择回读失败。')
            except BaseException:
                try:
                    self.api.request('PUT',path,{'name':group['now']})
                    if self.api.request('GET',path).get('now')!=group['now']: raise ValueError
                except Exception: raise SafeError('节点选择失败，恢复未完成，请刷新检查。') from None
                raise SafeError('节点选择失败，已恢复原选择。') from None
        if self.is_local and profile_id:
            try: self._profile_manager().record_selection(group['name'],name,expected_profile_id=profile_id)
            except Exception:
                self._log('warning','节点已选择，但配置档案中的选择记录未保存。')
        return {'message':'已选择 '+sanitize(name),'name':name,'group':group['name']}

    def _test(self, name, cfg):
        with self._mu:
            provider=next((p for p,info in self._providers.items() if any(n.get('name')==name for n in (info.get('proxies') or []) if isinstance(n,dict))),None)
        query=urllib.parse.urlencode({'timeout':cfg['test_timeout_ms'],'url':cfg['test_url'],'expected':204})
        path=('/providers/proxies/'+urllib.parse.quote(provider,safe='')+'/'+urllib.parse.quote(name,safe='')+'/healthcheck' if provider else '/proxies/'+urllib.parse.quote(name,safe='')+'/delay')+'?'+query
        result=self.api.request('GET',path,timeout=cfg['test_timeout_ms']/1000+2)
        delay=result.get('delay') if isinstance(result,dict) else None
        if isinstance(delay,bool) or not isinstance(delay,int) or delay<0: raise SafeError('延迟测试失败或超时。')
        return delay

    def _tests(self, payload, cancel_event, progress):
        cfg=self.settings.load(); groups,nodes,selected,_=self._groups_nodes({'group':payload.get('group')})
        scope=payload.get('scope','group')
        names=[n['name'] for n in nodes if n.get('testable',True)]
        if scope=='all':
            names=[name for name,info in self._proxy_map.items() if normalized_type(info.get('type','')) not in GROUP_TYPES|BUILTIN_TYPES and not META.search(name) and not re.search('https?://',name,re.I)]
        elif scope=='current': names=[selected] if selected in names else []
        elif payload.get('name'): names=[payload['name']] if payload['name'] in names else []
        names=list(dict.fromkeys(names))
        if not names: raise SafeError('没有可测试节点。')
        output=[]
        def measure(name):
            if cancel_event is not None and cancel_event.is_set(): return None
            with self._mu: self._delay[name]={**self._delay.get(name,{}),'status':'testing','tested_at':stamp()}
            try: delay=self._test(name,cfg); status='available'
            except Exception: delay=None; status='failed'
            item={'name':name,'delay':delay,'status':status,'tested_at':stamp()}
            with self._mu:
                old=self._delay.get(name,{})
                self._delay[name]={**item,'delay':delay if delay is not None else old.get('delay'),
                                   'last_success_at':item['tested_at'] if delay is not None else old.get('last_success_at')}
            return item
        with ThreadPoolExecutor(max_workers=cfg['test_concurrency']) as pool:
            futures=[pool.submit(measure,name) for name in names]
            for future in as_completed(futures):
                if cancel_event is not None and cancel_event.is_set():
                    for pending in futures: pending.cancel()
                if not future.cancelled():
                    item=future.result()
                    if item: output.append(item)
                if progress: progress({'done':len(output),'total':len(names),'message':'测速 %d/%d'%(len(output),len(names))})
        return {'results':output,'message':'测速完成：%d/%d；没有改变选择或模式。'%(len(output),len(names))}

    def _config_change(self, changes, preflight=None):
        self._require_local()
        with self._locked():
            if preflight is not None:
                preflight()
            raw=secure_read(self.control.config_file,expected_uid=self.control.expected_owner)
            info=Path(self.control.config_file).stat(); doc=yaml.safe_load(raw)
            if not isinstance(doc,dict): raise SafeError('配置校验失败。')
            old_api=self.api.request('GET','/configs')
            old={key:old_api.get(key,doc.get(key)) for key in changes}
            updated={**doc,**changes}
            try:
                self.api.request('PATCH','/configs',changes)
                result=self.api.request('GET','/configs')
                if any(result.get(key)!=value for key,value in changes.items()): raise SafeError('设置回读失败。')
                atomic_write(self.control.config_file,yaml.safe_dump(updated,allow_unicode=True,sort_keys=False),mode=info.st_mode&0o777,uid=info.st_uid,gid=info.st_gid)
            except BaseException:
                try:
                    atomic_write(self.control.config_file,raw,mode=info.st_mode&0o777,uid=info.st_uid,gid=info.st_gid)
                    self.api.request('PATCH','/configs',old)
                    result=self.api.request('GET','/configs')
                    if any(result.get(key)!=value for key,value in old.items()): raise ValueError
                except Exception: raise SafeError('设置失败，恢复未完成，请检查当前配置。') from None
                raise SafeError('设置失败，已恢复原配置和运行状态。') from None

    def _mixed_port(self):
        """Read the real endpoint; no guessed fixed port is sent to GNOME."""
        self._require_local()
        try:
            config = self.api.request('GET', '/configs', timeout=3)
        except Exception:
            try:
                config = yaml.safe_load(secure_read(self.control.config_file,
                                                   expected_uid=self.control.expected_owner))
            except Exception:
                raise SafeError('无法读取混合代理端口，请先检查核心配置。') from None
        port = config.get('mixed-port') if isinstance(config, dict) else None
        if type(port) is not int or not 1 <= port <= 65535:
            raise SafeError('请先在核心配置中设置有效的混合代理端口。')
        return port

    def _restore_network_before_stop(self):
        # TUN uses the same operation lock as configuration changes; call it
        # before acquiring that lock, then recheck immediately before stop.
        tun = self.tun.status()
        if tun.get('pending'):
            self.tun.rollback()
            tun = self.tun.status()
        if tun.get('enabled'):
            self.tun.set_enabled(False)
            tun = self.tun.status()
        if tun.get('enabled') or tun.get('pending'):
            raise SafeError('TUN 恢复未完成，核心保持运行。')
        proxy = self.proxy.status()
        if proxy.get('managed') is None and 'managed' in proxy:
            raise SafeError('无法确认系统代理恢复记录，核心保持运行。')
        if proxy.get('managed') or proxy.get('enabled'):
            self.proxy.set_enabled(False)
            restored = self.proxy.status()
            if restored.get('enabled'):
                raise SafeError('系统代理仍指向本机代理；请先在桌面关闭系统代理，核心保持运行。')
            if restored.get('managed') or ('managed' in restored and restored['managed'] is None):
                raise SafeError('系统代理恢复未完成，核心保持运行。')

    def _reset_settings(self):
        self._require_local()
        before = self.settings.load(include_secrets=True)
        defaults = SettingsStore.defaults()
        updates = {key: defaults[key] for key in BASIC_KEYS}
        old_enabled = self._service().get('enabled')
        if type(old_enabled) is not bool:
            raise SafeError('无法确认核心开机启动状态，尚未恢复设置。')
        startup_changed = old_enabled != updates['core_autostart']
        timezone_changed = before['stats_timezone'] != updates['stats_timezone']
        try:
            if startup_changed:
                command = 'enable' if updates['core_autostart'] else 'disable'
                if self._run(['systemctl', command, 'mihomo.service']).returncode:
                    raise SafeError('核心开机启动设置未能应用。')
                if self._service().get('enabled') != updates['core_autostart']:
                    raise SafeError('核心开机启动状态回读失败。')
            self.settings.set_many(updates)
            if timezone_changed:
                if self._run(['systemctl', 'try-restart', 'mihomo-tui-collector.service'], timeout=40).returncode:
                    raise SafeError('统计时区未能应用到后台采集。')
        except Exception:
            try:
                self.settings.set_many({key: before[key] for key in BASIC_KEYS})
                if startup_changed:
                    command = 'enable' if old_enabled else 'disable'
                    if self._run(['systemctl', command, 'mihomo.service']).returncode:
                        raise ValueError
                    if self._service().get('enabled') != old_enabled:
                        raise ValueError
                if timezone_changed:
                    if self._run(['systemctl', 'try-restart', 'mihomo-tui-collector.service'], timeout=40).returncode:
                        raise ValueError
            except Exception:
                raise SafeError('恢复默认设置失败且恢复未完成，请查看日志和当前设置。') from None
            raise SafeError('恢复默认设置失败，已恢复之前的设置和服务状态。') from None
        if timezone_changed and self.stats is not None:
            self.stats.close(); self.stats = None
        return {'settings': self.settings.load(),
                'message': '基本设置已恢复默认；订阅、节点、控制接口和历史流量保持不变。'}

    def perform(self, action, payload=None, cancel_event=None, progress=None):
        payload=payload or {}
        try:
            result=self._perform(action,payload,cancel_event,progress)
            if action.startswith(('profile.','backup.')):
                self._credentials_at=float('-inf')
            if not isinstance(result,dict): result={'result':result}
            result.setdefault('message','操作完成。')
            self._log('info',result['message'])
            return result
        except Exception as error:
            text=str(error) if 'SafeError' in [x.__name__ for x in type(error).__mro__] else '操作未完成，请查看诊断和当前状态。'
            text=self._safe(text)
            self._log('error',text)
            raise SafeError(text) from None

    def _perform(self, action, p, cancel_event, progress):
        if action.startswith('core.'):
            self._require_local()
            verb=action.split('.',1)[1]
            if verb not in ('start','stop','restart','enable'): raise SafeError('服务操作无效。')
            if verb == 'stop':
                self._restore_network_before_stop()
            with self._locked():
                tun = self.tun.status()
                if verb == 'stop' and (tun.get('enabled') or tun.get('pending')):
                    raise SafeError('TUN 状态已变化，请重试；核心保持运行。')
                if verb == 'stop':
                    proxy = self.proxy.status()
                    if proxy.get('enabled') or proxy.get('managed') or ('managed' in proxy and proxy['managed'] is None):
                        raise SafeError('系统代理状态已变化，请重试；核心保持运行。')
                if verb == 'restart' and tun.get('pending'): raise SafeError('请先确认或恢复待确认 TUN。')
                cmd=['systemctl',('enable' if p.get('enabled',True) else 'disable') if verb=='enable' else verb,'mihomo.service']
                if self._run(cmd,timeout=30).returncode: raise SafeError('核心服务操作失败。')
            if verb=='enable': self.settings.set('core_autostart',bool(p.get('enabled',True)))
            state=self._service()
            if verb=='stop' and state.get('active') is not False or verb in ('start','restart') and state.get('active') is not True: raise SafeError('核心服务状态回读失败。')
            return {'core':state,'message':'核心服务状态已更新。'}
        if action=='mode.set':
            self._require_local(); mode=p.get('mode')
            if mode not in {'rule','global','direct'}: raise SafeError('模式无效。')
            # Preserve the legacy PROXY semantics when that group exists.
            groups,_,_,_=self._groups_nodes({})
            if any(g['name']=='PROXY' for g in groups):
                with self._locked(): self.control.set_mode(mode)
            else: self._config_change({'mode':mode})
            return {'mode':mode,'message':'出站模式已更新。'}
        if action=='lan.set':
            enabled=p.get('enabled')
            if type(enabled) is not bool: raise SafeError('局域网开关值无效。')
            if self.tun.status().get('pending') or self.tun.status().get('enabled'): raise SafeError('请先关闭 TUN 再修改代理监听。')
            self._config_change({'allow-lan':enabled,'bind-address':'*' if enabled else '127.0.0.1'})
            return {'message':'局域网代理已'+('开启' if enabled else '关闭')+'；控制接口保持原地址。'}
        if action in ('proxy.set','tun.set','tun.confirm','tun.rollback'):
            self._require_local()
            if action=='proxy.set':
                with self._locked():
                    if p.get('enabled') is True and hasattr(self.proxy, 'configure_port'):
                        self.proxy.configure_port(self._mixed_port())
                    result=self.proxy.set_enabled(p.get('enabled'))
            elif action=='tun.set': result=self.tun.set_enabled(p.get('enabled'))
            elif action=='tun.confirm': result=self.tun.confirm()
            else: result=self.tun.rollback()
            return {**result,'message':result.get('message','网络状态已更新。')}
        if action=='node.select': return self._select(p)
        if action in ('node.test','nodes.test'):
            return self._tests({**p,'scope':'node' if action=='node.test' else p.get('scope','group')},cancel_event,progress)
        if action.startswith('profile.'):
            manager=self._profile_manager(); verb=action.split('.',1)[1]
            if verb in ('switch','update','edit','delete') and not self.is_local: self._require_local()
            if verb=='add_local': return manager.add_local(p.get('name','本地配置'),p['path'])
            if verb=='add_url': return manager.add_url(p.get('name','订阅配置'),p['url'])
            if verb=='update' and p.get('scope') in ('all','current'):
                profiles=manager.list(); output=[]
                for profile in profiles:
                    if p['scope']=='current' and not profile.get('active'): continue
                    if profile.get('source') not in ('url','remote','subscription') and not profile.get('url_masked'): continue
                    if cancel_event is not None and cancel_event.is_set(): break
                    try: output.append({'id':profile['id'],'ok':True,'result':manager.update(profile['id'])})
                    except Exception as e: output.append({'id':profile['id'],'ok':False,'message':self._safe(e)})
                return {'results':output,'message':'配置更新完成：%d 项，失败 %d 项。'%(len(output),sum(not i['ok'] for i in output))}
            if verb=='metadata': return manager.update_metadata(p['id'],url=p.get('url') or None,interval_seconds=p.get('interval_seconds'))
            if verb=='editor_path': return {'path':str(manager.editor_path(p['id']))}
            if verb=='summary': return {'summary':manager.summary(p['id'])}
            if verb=='edit': return manager.edit(p['id'],p['text'],apply=bool(p.get('apply',False)))
            if verb=='export': return manager.export(p['id'],p['path'])
            if verb=='rename': return manager.rename(p['id'],p['name'])
            if verb=='delete': return manager.delete(p['id'],replacement=p.get('replacement'))
            if verb in ('update','switch'): return getattr(manager,verb)(p['id'])
            raise SafeError('配置操作无效。')
        if action == 'settings.port':
            self._require_local()
            port = p.get('port')
            if type(port) is not int or not 1 <= port <= 65535:
                raise SafeError('混合代理端口必须是 1–65535 的整数。')
            def preflight():
                tun = self.tun.status()
                proxy = self.proxy.status()
                if tun.get('enabled') or tun.get('pending'):
                    raise SafeError('请先关闭或恢复 TUN 再修改混合代理端口。')
                if proxy.get('enabled') or proxy.get('managed') or ('managed' in proxy and proxy['managed'] is None):
                    raise SafeError('请先恢复系统代理，再修改混合代理端口。')
            self._config_change({'mixed-port': port}, preflight=preflight)
            if hasattr(self.proxy, 'configure_port'):
                self.proxy.configure_port(port)
            return {'mixed_port': port, 'message': '混合代理端口已保存；系统代理将使用新端口。'}
        if action == 'settings.reset':
            return self._reset_settings()
        if action=='settings.set':
            key,value=p['key'],p['value']
            SettingsStore.validate(key,value)
            if key in ('control_url','control_token') and self.tun.status().get('pending'):
                raise SafeError('请先确认或恢复待确认 TUN，再修改控制接口。')
            if key=='core_autostart': return self._perform('core.enable',{'enabled':value},cancel_event,progress)
            self.settings.set(key,value)
            if key in ('control_url','control_token'): self._configure_api()
            if key=='stats_timezone' and self.stats is not None: self.stats.close(); self.stats=None
            if key=='stats_timezone':
                # Sampling changes timezone prospectively; old daily rows retain their original meaning.
                if self._run(['systemctl','try-restart','mihomo-tui-collector.service'],timeout=40).returncode:
                    raise SafeError('时区已保存，但后台采集器重启失败，请查看诊断。')
            return {'settings':self.settings.load(),'message':'设置已保存。'}
        if action=='backup.create':
            return self._profile_manager().backup(path=p.get('path'),include_stats=bool(p.get('include_stats',False)))
        if action=='backup.restore':
            self._require_local()
            include_stats=bool(p.get('include_stats',False))
            include_settings=bool(p.get('include_settings',True))
            include_profiles=bool(p.get('include_profiles',True))
            manager=self._profile_manager()
            before=self.settings.load(include_secrets=True)
            old_enabled=self._service().get('enabled') if include_settings else None
            fallback=manager.backup(include_stats=include_stats)['path']
            collector_running=False
            if include_stats:
                state=self._run(['systemctl','is-active','mihomo-tui-collector.service'])
                collector_running=state.returncode==0
                if collector_running and self._run(['systemctl','stop','mihomo-tui-collector.service'],timeout=300).returncode:
                    raise SafeError('后台采集器未停止，尚未恢复统计。')
                if self.stats is not None: self.stats.close(); self.stats=None
            startup_changed=False; timezone_changed=False
            try:
                result=manager.restore(p['path'],include_stats=include_stats,
                        include_profiles=include_profiles,include_settings=include_settings)
                after=self.settings.load(include_secrets=True)
                if include_settings and old_enabled is not None and after['core_autostart']!=old_enabled:
                    startup_changed=True
                    verb='enable' if after['core_autostart'] else 'disable'
                    if self._run(['systemctl',verb,'mihomo.service']).returncode or self._service().get('enabled')!=after['core_autostart']:
                        raise SafeError('恢复的核心开机启动设置未能应用。')
                timezone_changed=include_settings and after['stats_timezone']!=before['stats_timezone']
                if timezone_changed and not collector_running:
                    if self._run(['systemctl','try-restart','mihomo-tui-collector.service'],timeout=300).returncode:
                        raise SafeError('恢复的统计时区未能应用到后台采集。')
            except Exception:
                try:
                    manager.restore(fallback,include_stats=include_stats,include_profiles=include_profiles,include_settings=include_settings)
                    if startup_changed:
                        verb='enable' if old_enabled else 'disable'
                        if self._run(['systemctl',verb,'mihomo.service']).returncode: raise ValueError
                    if timezone_changed and not collector_running:
                        if self._run(['systemctl','try-restart','mihomo-tui-collector.service'],timeout=300).returncode: raise ValueError
                except Exception: raise SafeError('备份恢复失败且恢复未完成，请查看诊断和恢复记录。') from None
                raise SafeError('备份恢复失败，已恢复之前的配置和设置。') from None
            finally:
                if collector_running and self._run(['systemctl','start','mihomo-tui-collector.service'],timeout=30).returncode:
                    self._log('error','统计恢复后后台采集器启动失败，请查看服务。')
            self._configure_api()
            if self.stats is not None: self.stats.close(); self.stats=None
            return result
        if action=='stats.clear': self._traffic().clear(); return {'message':'历史统计已清理；采集基线重新建立。'}
        if action=='stats.export':
            path=self._export_path(p.get('path'),'traffic-'+str(time.time_ns())+'.csv')
            return self._traffic().export_csv(path,p.get('period','day'),p.get('date'),p.get('rank','app'))
        if action=='provider.update':
            kind=p.get('kind','proxy')
            if kind not in ('proxy','rule'): raise SafeError('资源类型无效。')
            collection='/providers/'+('proxies' if kind=='proxy' else 'rules')
            names=self.api.request('GET',collection).get('providers',{})
            if p.get('name') not in names: raise SafeError('资源不存在。')
            self.api.request('PUT',collection+'/'+urllib.parse.quote(p['name'],safe=''),timeout=30)
            return {'message':'资源更新已请求，请刷新查看更新时间。'}
        if action in ('diagnostic.export','logs.export'):
            data=self.snapshot(page=5,context=p)
            public={'version':VERSION,'core':data['core'],'api':data['api'],'network':{'tun':data['tun'],'system_proxy':data['system_proxy']},'diagnostics':data['diagnostics']}
            if action=='logs.export' or p.get('kind')=='logs':
                public={'version':VERSION,'logs':data['diagnostics']['logs']}
            path=self._export_path(p.get('path'),'diagnostics-'+str(time.time_ns())+'.json')
            content=json.dumps(public,ensure_ascii=False,indent=2)
            # Individual messages already sanitized; sanitize JSON without stripping newlines.
            for token in (getattr(self.local_api,'secret',''),getattr(self.api,'secret','')):
                if token: content=content.replace(token,'[已隐藏]')
            atomic_write(path,content)
            return {'path':str(path),'message':'脱敏诊断文件已导出。'}
        if action=='exit.detect':
            if not self.is_local: raise SafeError('出口检测只支持本机代理。')
            proxy_url='http://127.0.0.1:'+str(self._mixed_port())
            opener=urllib.request.build_opener(urllib.request.ProxyHandler({'https':proxy_url,'http':proxy_url}),NoRedirect())
            try:
                with opener.open('https://api.ipify.org?format=json',timeout=8) as stream:
                    raw=stream.read(4097)
                if len(raw)>4096: raise ValueError
                ip=json.loads(raw).get('ip','')
                import ipaddress
                ipaddress.ip_address(ip)
                self._exit={'ip':ip,'tested_at':stamp(),'status':'available'}
                return {'exit':dict(self._exit),'message':'出口检测完成。'}
            except Exception:
                self._exit={'tested_at':stamp(),'status':'failed'}
                raise SafeError('出口检测失败。') from None
        raise SafeError('操作不存在。')

    def close(self):
        if self.stats is not None:
            self.stats.close(); self.stats=None
