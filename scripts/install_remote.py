#!/usr/bin/env python3
"""Install a verified release without restarting the Mihomo core."""
import argparse
import hashlib
import importlib.util
import json
import os
from pathlib import Path
import re
import shutil
import stat
import subprocess
import sys
import time


def run(command, timeout=45, check=True):
    result = subprocess.run(command, stdin=subprocess.DEVNULL, stdout=subprocess.PIPE,
                            stderr=subprocess.PIPE, text=True, timeout=timeout, check=False)
    if check and result.returncode:
        raise RuntimeError('安装检查失败：'+command[0])
    return result


def install_file(source, destination, mode):
    destination=Path(destination)
    temp=destination.with_name('.'+destination.name+'.install-'+str(os.getpid()))
    with temp.open('xb') as stream:
        stream.write(Path(source).read_bytes())
        stream.flush(); os.fsync(stream.fileno())
    os.chmod(temp,mode); os.chown(temp,0,0)
    os.replace(temp,destination)


def main():
    parser=argparse.ArgumentParser()
    parser.add_argument('--stage',required=True,type=Path)
    parser.add_argument('--release',required=True)
    args=parser.parse_args()
    if os.geteuid()!=0 or not re.fullmatch(r'[a-zA-Z0-9-]{1,64}',args.release):
        raise RuntimeError('安装必须由管理员执行，版本标识必须有效。')
    stage=args.stage.resolve()
    manifest=json.loads((stage/'manifest.json').read_text())
    for name,digest in manifest.items():
        path=stage/name
        if '/' in name or path.is_symlink() or not path.is_file():
            raise RuntimeError('安装文件无效。')
        if hashlib.sha256(path.read_bytes()).hexdigest()!=digest:
            raise RuntimeError('安装校验失败。')
    modules=sorted(name for name in manifest if name.startswith('mihomo') and name.endswith('.py'))
    required={'mihomo-control.py','mihomo_six_page.py','mihomo_beginner.py','mihomo_beginner_view.py','mihomo_stitch_sections.py','mihomo_terminal.py','mihomo_app_backend.py','mihomo_common.py',
              'mihomo_profiles.py','mihomo_settings.py','mihomo_stats.py','mihomo-collector.py',
              'mihomo_tun.py','mihomo_system_proxy.py','mihomo-tui.py'}
    if not required<=set(modules): raise RuntimeError('安装组件不完整。')
    base=Path('/usr/local/libexec/mihomo-tui-releases'); base.mkdir(mode=0o755,exist_ok=True)
    release=base/args.release
    release.mkdir(mode=0o755)
    for name in modules:
        install_file(stage/name,release/name,0o755 if name in {'mihomo-control.py','mihomo-collector.py'} else 0o644)
    shutil.copyfile(stage/'manifest.json',release/'manifest.json')
    backup=Path('/var/backups/mihomo-tui')/args.release
    backup.mkdir(parents=True,mode=0o700)
    launcher=Path('/usr/local/bin/mihomo-menu')
    unit=Path('/etc/systemd/system/mihomo-tui-collector.service')
    current=Path('/usr/local/libexec/mihomo-tui-current')
    old_target=os.readlink(current) if current.is_symlink() else None
    for path in (launcher,unit):
        if path.is_file(): shutil.copy2(path,backup/path.name)
    old_active=run(['systemctl','is-active','mihomo-tui-collector.service'],check=False).returncode==0
    old_enabled=run(['systemctl','is-enabled','mihomo-tui-collector.service'],check=False).returncode==0
    state={'previous_target':old_target,'previous_active':old_active,'previous_enabled':old_enabled,'release':str(release)}
    (backup/'rollback.json').write_text(json.dumps(state))
    stopped=run(['systemctl','stop','mihomo-tui-collector.service'],timeout=300,check=False)
    if old_active and stopped.returncode:
        raise RuntimeError('旧后台采集器停止失败，尚未切换版本。')
    if run(['systemctl','is-active','mihomo-tui-collector.service'],check=False).returncode==0:
        raise RuntimeError('旧后台采集器仍运行，尚未切换版本。')
    installed_at=time.time()
    temporary=current.with_name('.mihomo-tui-current-'+str(os.getpid()))
    try:
        os.symlink(release,temporary); os.replace(temporary,current)
        install_file(stage/'mihomo-menu',launcher,0o755)
        template=(stage/'mihomo-tui-collector.service').read_text()
        # Pin the collector's entire import tree to this release.
        template=template.replace('/usr/local/libexec/mihomo-collector.py',str(release/'mihomo-collector.py'))
        unit_source=release/'collector.service'; unit_source.write_text(template)
        install_file(unit_source,unit,0o644)
        run(['systemctl','daemon-reload'])
        sys.path.insert(0,str(release))
        spec=importlib.util.spec_from_file_location('installed_control',release/'mihomo-control.py')
        control=importlib.util.module_from_spec(spec); spec.loader.exec_module(control)
        from mihomo_profiles import ProfileManager
        ProfileManager(control.ApiClient(control.read_secret())).bootstrap()
        run(['systemctl','enable','--now','mihomo-tui-collector.service'])
        time.sleep(3)
        run(['systemctl','is-active','mihomo-tui-collector.service'])
        actual=run(['systemctl','show','mihomo-tui-collector.service','-p','MainPID','-p','ExecStart'])
        fields=dict(line.split('=',1) for line in actual.stdout.splitlines() if '=' in line)
        if not fields.get('MainPID','0').isdigit() or int(fields['MainPID'])<=0 or str(release/'mihomo-collector.py') not in fields.get('ExecStart',''):
            raise RuntimeError('后台采集器运行版本核对失败。')
        from mihomo_stats import TrafficStore
        store=TrafficStore()
        meta=store.metadata(); store.close()
        if not meta.get('last_sample') or meta['last_sample']<installed_at:
            raise RuntimeError('新版后台采集未产生新采样。')
        print(json.dumps({'release':str(release),'backup':str(backup),'collector':'active','last_sample':meta['last_sample']},ensure_ascii=False))
    except BaseException:
        run(['systemctl','stop','mihomo-tui-collector.service'],timeout=300,check=False)
        if old_target:
            os.symlink(old_target,temporary); os.replace(temporary,current)
        elif current.is_symlink(): current.unlink()
        for path in (launcher,unit):
            saved=backup/path.name
            if saved.is_file(): install_file(saved,path,0o755 if path==launcher else 0o644)
            elif path==unit: path.unlink(missing_ok=True)
        run(['systemctl','daemon-reload'],check=False)
        if old_enabled: run(['systemctl','enable','mihomo-tui-collector.service'],check=False)
        else: run(['systemctl','disable','mihomo-tui-collector.service'],check=False)
        if old_active: run(['systemctl','start','mihomo-tui-collector.service'],check=False)
        raise


if __name__=='__main__':
    try: main()
    except Exception as error:
        if type(error).__name__ in ('SafeError','RuntimeError'):
            print(str(error),file=sys.stderr)
        print('安装未完成，原启动入口和服务已按恢复记录还原。',file=sys.stderr)
        raise SystemExit(1)
