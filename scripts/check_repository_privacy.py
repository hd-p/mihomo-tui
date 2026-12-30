"""Reject operational records and unverified screenshots before publication."""
import ipaddress
import json
import re
import subprocess
import sys
from pathlib import Path

from PIL import Image

ROOT = Path(__file__).resolve().parents[1]
IPV4 = re.compile(r'(?<![\w.])(?:\d{1,3}\.){3}\d{1,3}(?![\w.])')
PRIVATE_PATH = re.compile(r'/(?:home|Users|media)/[A-Za-z0-9_.-]+')
SENSITIVE_FILE = re.compile(r'(?:live-fixture|native-trace|baseline|preservation|subscription-url|controller\.secret|\.env)(?:[.-]|$)')
DEMO_NAMES = {'home.png','nodes.png','subscriptions.png','traffic.png','logs.png','settings.png'}


def main():
    names = subprocess.check_output(['git','ls-files','-co','--exclude-standard'],cwd=ROOT,text=True).splitlines()
    violations = []
    for name in sorted(set(names)):
        path = ROOT/name
        if not path.is_file():continue
        if name.startswith(('archive/','private/','.private/')) or SENSITIVE_FILE.search(path.name):
            violations.append((name,'private operational artifact'))
        if path.suffix.lower() in {'.zip','.gz','.bundle','.ansi','.jsonl','.sqlite','.db','.mmdb','.pem','.key'}:
            violations.append((name,'archive, raw capture or private state'))
        if path.suffix.lower() in {'.png','.jpg','.jpeg','.gif','.webp','.svg'}:
            if path.parent!=ROOT/'design/public-preview' or path.name not in DEMO_NAMES:
                violations.append((name,'image is not an approved synthetic preview'))
            elif path.suffix=='.png':
                with Image.open(path) as image:
                    if image.info or image.getexif():violations.append((name,'hidden image metadata'))
            continue
        try:text = path.read_text()
        except UnicodeError:continue
        # Source code may define generic home-directory resolution. A concrete
        # personal path is allowed only inside a deliberately synthetic test.
        is_test = path.name.startswith('test_') or path.name.endswith('_test.go')
        if not is_test and PRIVATE_PATH.search(text):violations.append((name,'personal home or mount path'))
        if not is_test:
            for match in IPV4.finditer(text):
                try:address = ipaddress.ip_address(match.group())
                except ValueError:continue
                suffix=text[match.end():match.end()+4]
                if address.is_private and not address.is_loopback and str(address) not in {'0.0.0.0','255.255.255.255'} and not suffix.startswith('/'):
                    if any(address in ipaddress.ip_network(net) for net in ['192.0.2.0/24','198.51.100.0/24','203.0.113.0/24']):continue
                    violations.append((name,'concrete private network address'))
        if path==ROOT/'design/public-preview/fixture.json':
            fixture=json.loads(text)
            if fixture.get('origin')!='Synthetic demonstration; no device, account or network data':
                violations.append((name,'preview source is not synthetic'))
            for row in fixture.get('all_nodes',[]):
                if '演示' not in row.get('name','') or any(k in row for k in ['server','password','uuid','url']):
                    violations.append((name,'preview node contains endpoint or account data'))
    for name,reason in sorted(set(violations)):print(name+': '+reason)
    if violations:return 1
    print('Repository privacy checks passed: only synthetic images, no operational records or personal paths')
    return 0


if __name__=='__main__':sys.exit(main())
