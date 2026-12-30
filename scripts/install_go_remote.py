"""Atomic native Go release installation; core configuration is never rewritten."""
import argparse,hashlib,json,os,shutil,sqlite3,subprocess,time
from pathlib import Path

def run(command,check=True):
 r=subprocess.run(command,capture_output=True,text=True,timeout=45)
 if check and r.returncode:raise RuntimeError('安装检查未完成：'+command[0])
 return r
def write(path,data,mode=0o644):
 path=Path(path);temp=path.with_name('.'+path.name+'.native-install-'+str(os.getpid()))
 with temp.open('xb') as f:os.fchmod(f.fileno(),mode);f.write(data);f.flush();os.fsync(f.fileno())
 temp.replace(path)
def main():
 p=argparse.ArgumentParser();p.add_argument('--stage',required=True,type=Path);p.add_argument('--release',required=True);a=p.parse_args()
 if os.geteuid()!=0 or not all(c.isalnum()or c=='-' for c in a.release):raise RuntimeError('安装参数无效')
 manifest=json.loads((a.stage/'manifest.json').read_text());payload={}
 for name,digest in manifest.items():
  src=a.stage/name
  if '/'in name or src.is_symlink()or not src.is_file():raise RuntimeError('候选文件无效')
  payload[name]=src.read_bytes()
  if hashlib.sha256(payload[name]).hexdigest()!=digest:raise RuntimeError('候选文件校验失败')
 state=Path('/var/lib/mihomo-tui');tun=Path('/var/lib/mihomo-menu/tun/pending.json')
 if tun.exists()or(state/'transaction.json').exists():raise RuntimeError('存在未结束事务，尚未切换')
 core_pid=run(['systemctl','show','mihomo.service','-p','MainPID','--value']).stdout.strip()
 config_hash=hashlib.sha256(Path('/etc/mihomo/config.yaml').read_bytes()).hexdigest()
 base=Path('/usr/local/libexec/mihomo-tui-releases');release=base/a.release;release.mkdir(mode=0o755)
 write(release/'mihomo-menu-native',payload['mihomo-menu-native'],0o755)
 backup=Path('/var/backups/mihomo-tui')/a.release;backup.mkdir(parents=True,mode=0o700)
 paths=[Path('/usr/local/bin/mihomo-menu'),Path('/etc/systemd/system/mihomo-tui-collector.service'),Path('/usr/local/libexec/mihomo-tun-rollback'),Path('/usr/local/libexec/mihomo-tun-prepare')]
 originals={}
 for path in paths:
  if path.exists():originals[str(path)]=(path.read_bytes(),path.stat().st_mode&0o777);write(backup/path.name,path.read_bytes(),0o600)
 current=Path('/usr/local/libexec/mihomo-tui-current');old=os.readlink(current);active=run(['systemctl','is-active','mihomo-tui-collector.service'],False).returncode==0;enabled=run(['systemctl','is-enabled','mihomo-tui-collector.service'],False).returncode==0
 write(backup/'rollback.json',json.dumps({'previous_target':old,'previous_active':active,'previous_enabled':enabled,'release':str(release)},indent=2).encode(),0o600)
 try:
  run(['systemctl','stop','mihomo-tui-collector.service'])
  if run(['systemctl','is-active','mihomo-tui-collector.service'],False).returncode==0:raise RuntimeError('旧采集器仍运行')
  with sqlite3.connect(state/'traffic.sqlite3') as src,sqlite3.connect(backup/'traffic.sqlite3')as dst:src.backup(dst)
  os.chmod(backup/'traffic.sqlite3',0o600)
  with (backup/'state.tar.gz').open('wb')as f:
   r=subprocess.run(['tar','--exclude=traffic.sqlite3*','-czf','-','-C',str(state),'.'],stdout=f,stderr=subprocess.DEVNULL,timeout=45)
   if r.returncode:raise RuntimeError('状态备份失败')
  os.chmod(backup/'state.tar.gz',0o600)
  temp=current.with_name('.mihomo-native-current-'+str(os.getpid()));os.symlink(release,temp);temp.replace(current)
  previous=Path('/usr/local/libexec/mihomo-tui-python-previous')
  if not previous.exists():os.symlink(old,previous)
  write(paths[0],payload['mihomo-menu'],0o755)
  unit=payload['mihomo-tui-collector.service'].decode().replace('@RELEASE@',str(release));write(paths[1],unit.encode())
  helper=('#!/bin/sh\nexec '+str(release/'mihomo-menu-native')+' tun rollback --pending-only\n').encode();write(paths[2],helper,0o755)
  helper=('#!/bin/sh\nexec '+str(release/'mihomo-menu-native')+' tun prepare\n').encode();write(paths[3],helper,0o755)
  run(['systemctl','daemon-reload']);started=time.time();run(['systemctl','enable','--now','mihomo-tui-collector.service']);time.sleep(3);run(['systemctl','is-active','mihomo-tui-collector.service'])
  sample=None
  with sqlite3.connect(state/'traffic.sqlite3')as db:
   row=db.execute('SELECT value FROM meta WHERE key=?',('last_sample',)).fetchone()
   if row:sample=json.loads(row[0])
  if not sample or sample<started:raise RuntimeError('新版采集未产生样本')
  with sqlite3.connect(state/'traffic.sqlite3')as db:
   interval=json.loads(db.execute('SELECT value FROM meta WHERE key=?',('sample_seconds',)).fetchone()[0])
  deadline=time.monotonic()+max(8,min(60,float(interval))*2+5);advances=0
  while advances<2 and time.monotonic()<deadline:
   time.sleep(.5);run(['systemctl','is-active','mihomo-tui-collector.service'])
   with sqlite3.connect(state/'traffic.sqlite3')as db:
    next_sample=json.loads(db.execute('SELECT value FROM meta WHERE key=?',('last_sample',)).fetchone()[0])
   if next_sample>sample:advances+=1;sample=next_sample
  if advances<2:raise RuntimeError('新版采集未持续更新')
  if core_pid!=run(['systemctl','show','mihomo.service','-p','MainPID','--value']).stdout.strip()or config_hash!=hashlib.sha256(Path('/etc/mihomo/config.yaml').read_bytes()).hexdigest():raise RuntimeError('核心或配置发生变化')
  print(json.dumps({'release':str(release),'backup':str(backup),'collector':'active','last_sample':sample,'core_pid':core_pid,'config_hash':config_hash,'version':run([str(release/'mihomo-menu-native'),'--version']).stdout.strip()}))
 except BaseException:
  run(['systemctl','stop','mihomo-tui-collector.service'],False)
  temp=current.with_name('.mihomo-native-revert-'+str(os.getpid()));os.symlink(old,temp);temp.replace(current)
  for path in paths:
   if str(path)in originals:write(path,*originals[str(path)])
   else:path.unlink(missing_ok=True)
  run(['systemctl','daemon-reload'],False)
  run(['systemctl','enable'if enabled else'disable','mihomo-tui-collector.service'],False)
  if active:run(['systemctl','start','mihomo-tui-collector.service'],False)
  raise
if __name__=='__main__':main()
