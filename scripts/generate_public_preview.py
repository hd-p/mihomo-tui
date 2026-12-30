"""Render public TUI examples entirely from synthetic, offline data."""
import argparse
import json
import math
import subprocess
import sys
from pathlib import Path

from PIL import Image

ROOT = Path(__file__).resolve().parents[1]
sys.path.insert(0, str(ROOT/'design/go-preview'))
from capture_native import convert, masks
sys.path.insert(0, str(ROOT/'design/typography-refinement-2026-12-28'))
from terminal_type import render


def fixture():
    nodes = []
    # City-centre coordinates and all other values are demonstration data.
    for region, code, city, lon, lat in [
        ('香港', 'HK', 'Hong Kong', 114.17, 22.32),
        ('日本', 'JP', 'Tokyo', 139.69, 35.68),
        ('新加坡', 'SG', 'Singapore', 103.85, 1.29),
        ('美国', 'US', 'Los Angeles', -118.24, 34.05),
        ('德国', 'DE', 'Frankfurt', 8.68, 50.11),
    ]:
        for i in range(3):
            name = f'{region}·演示{chr(65+i)}'
            row = {'name':name,'type':'Trojan','status':'available','delay':55+len(nodes)*47,'selected':False}
            if i==2 and code in ['JP','US']:row.update(status='timeout',delay=None)
            if i<2:
                row['location']={'source':'ip-offline','status':'located','country_code':code,
                                 'city':city,'longitude':lon,'latitude':lat,'precision':'city'}
            nodes.append(row)
    selected='新加坡·演示C'
    nodes[8]['selected']=True
    groups=[{'name':'PROXY','type':'Selector','now':selected,'manual':True,'all':[n['name'] for n in nodes]},
            {'name':'AUTO','type':'URLTest','now':'日本·演示A','manual':False,'all':[n['name'] for n in nodes[:6]]},
            {'name':'MEDIA','type':'Selector','now':'德国·演示A','manual':True,'all':[n['name'] for n in nodes[9:]]}]
    trend=[{'timestamp':i,'upload':int((1+math.sin(i/4))*190000),'download':int((2+math.sin(i/3))*950000)} for i in range(40)]
    return {'origin':'Synthetic demonstration; no device, account or network data',
            'core':{'active':True,'state':'active'},'api':{'status':'connected'},
            'settings':{'language':'zh','theme':'dark','glyph_mode':'unicode','color_mode':'auto','refresh_seconds':2,
                        'mixed_port':7890,'test_timeout_ms':5000,'sample_seconds':10,'retention_days':30},
            'mode':'rule','group':'PROXY','groups':groups,'nodes':nodes,'all_nodes':nodes,'selected':selected,
            'system_proxy':{'available':True,'enabled':True,'managed':True,'mode':'manual','port':7890},
            'tun':{'enabled':False,'available':True,'pending':False,'remaining':0},
            'lan':{'enabled':False,'port':7890},'realtime':{'download':2300000,'upload':180000,'trend':trend},
            'profiles':[{'id':'demo-a','name':'演示配置 A','active':True,'source':'local','valid':True,'nodes':15},
                        {'id':'demo-b','name':'演示配置 B','active':False,'source':'local','valid':True,'nodes':12}],
            'stats':{'date':'2026-01-01','period':'day','upload':180000000,'download':2600000000,
                     'total':2780000000,'coverage':98.5,'sample_seconds':10,'timeline':trend,
                     'paths':{'proxy':2200000000,'direct':580000000,'unclassified':0},
                     'rankings':[{'name':'演示应用','total':1200000000}],
                     'rankings_by':{'app':[{'name':'演示应用','total':1200000000}],
                                    'domain':[{'name':'example.com','total':800000000}],
                                    'node':[{'name':selected,'total':2780000000}]},
                     'applications':[{'name':'演示应用','upload':90000000,'download':1200000000}],
                     'domains':[{'name':'example.com','upload':60000000,'download':800000000}],
                     'nodes':[{'name':selected,'upload':180000000,'download':2600000000}]},
            'logs':[{'time':'12:00:00','level':'info','message':'演示：配置已载入'},
                    {'time':'12:00:02','level':'info','message':'演示：节点延迟已更新'},
                    {'time':'12:00:04','level':'warning','message':'演示：两个节点测试超时'}],
            'diagnostics':{'summary':'演示数据','logs':[
                {'time':'12:00:00','level':'info','message':'演示：配置已载入'},
                {'time':'12:00:02','level':'info','message':'演示：节点延迟已更新'},
                {'time':'12:00:04','level':'warning','message':'演示：两个节点测试超时'}]},
            'preview_navigation':{'focus':'content','cursor':1}}


def main():
    parser=argparse.ArgumentParser();parser.add_argument('--binary',required=True,type=Path);args=parser.parse_args()
    out=ROOT/'design/public-preview';out.mkdir(parents=True,exist_ok=True)
    sample=out/'fixture.json';sample.write_text(json.dumps(fixture(),ensure_ascii=False,indent=2)+'\n')
    for page,name in enumerate(['home','nodes','subscriptions','traffic','logs','settings'],1):
        raw=subprocess.check_output([str(args.binary.resolve()),'preview','--fixture',str(sample),
                                     '--page',str(page),'--size','200x42','--color'],text=True)
        image=render(convert(raw,name,200,42),masks)
        image.thumbnail((1800,924),getattr(Image,'Resampling',Image).LANCZOS)
        image.save(out/(name+'.png'))  # Fresh pixels; no EXIF or PNG text fields.
    print('Generated six offline synthetic screenshots without image metadata')


if __name__=='__main__':main()
