"""Render production Go View() output from public snapshots; never connect to a controller."""
import argparse,curses,json,re,subprocess,sys
from datetime import datetime,timezone
from pathlib import Path
sys.path.insert(0,str(Path(__file__).resolve().parents[1]))
from render_tui_frames import clusters,cluster_width,xterm_extended_color

names=['home','nodes','subscriptions','traffic','logs','settings']
sizes=[(120,36),(110,28),(80,24),(60,15),(40,10),(160,45),(200,70)]
pattern=re.compile(r'\x1b\[([0-9;:]*)m')
masks={'color':curses.A_COLOR,'bold':curses.A_BOLD,'dim':curses.A_DIM,'reverse':curses.A_REVERSE,'standout':curses.A_STANDOUT,'underline':curses.A_UNDERLINE}
basic=[(0,0,0),(205,0,0),(0,205,0),(205,205,0),(0,0,238),(205,0,205),(0,205,205),(229,229,229),(127,127,127),(255,0,0),(0,255,0),(255,255,0),(92,92,255),(255,0,255),(0,255,255),(255,255,255)]
def convert(raw,name,cols,rows):
 fg,bg=(225,226,233),(16,20,24);flag=0;colors={};pairs={};ids={};rgbids={};lines=[];attrs=[];numbers=[]
 def pair():
  def cid(rgb):
   if rgb not in rgbids:
    i=16+len(rgbids);rgbids[rgb]=i;colors[str(i)]=[round(v*1000/255) for v in rgb]
   return rgbids[rgb]
  key=(fg,bg)
  if key not in ids:
   i=len(ids)+1;ids[key]=i;pairs[str(i)]=[cid(fg),cid(bg)]
  return ids[key]
 def sgr(text):
  nonlocal fg,bg,flag
  values=[int(v or '0') for v in text.replace(':',';').split(';')];i=0
  while i<len(values):
   v=values[i]
   if v==0:fg,bg=(225,226,233),(16,20,24);flag=0
   elif v in (1,2,4,7):flag|={1:masks['bold'],2:masks['dim'],4:masks['underline'],7:masks['reverse']}[v]
   elif v==22:flag&=~(masks['bold']|masks['dim'])
   elif v==24:flag&=~masks['underline']
   elif v==27:flag&=~masks['reverse']
   elif v==39:fg=(225,226,233)
   elif v==49:bg=(16,20,24)
   elif v in (38,48) and i+1<len(values):
    if values[i+1]==2 and i+4<len(values):color=tuple(values[i+2:i+5]);i+=4
    elif values[i+1]==5 and i+2<len(values):idx=values[i+2];color=xterm_extended_color(idx) or basic[idx%16];i+=2
    else:i+=1;continue
    if v==38:fg=color
    else:bg=color
   elif 30<=v<=37:fg=basic[v-30]
   elif 40<=v<=47:bg=basic[v-40]
   elif 90<=v<=97:fg=basic[v-90+8]
   elif 100<=v<=107:bg=basic[v-100+8]
   i+=1
 for source in raw.splitlines()[:rows]:
  text='';row_attrs=[];row_nums=[];pos=0
  for match in list(pattern.finditer(source))+[None]:
   end=match.start() if match else len(source);segment=source[pos:end]
   for cluster in clusters(segment):
    width=cluster_width(cluster)
    if len(row_attrs)+width>cols:break
    text+=cluster;n=pair();row_attrs.extend([flag|(n<<8)]*width);row_nums.extend([n]*width)
   if match:sgr(match.group(1));pos=match.end()
  n=pair();missing=cols-len(row_attrs);text+=' '*missing;row_attrs.extend([flag|(n<<8)]*missing);row_nums.extend([n]*missing)
  lines.append(text);attrs.append(row_attrs);numbers.append(row_nums)
 while len(lines)<rows:
  n=pair();lines.append(' '*cols);attrs.append([n<<8]*cols);numbers.append([n]*cols)
 return {'name':name,'page':name.split('-')[0],'cols':cols,'rows':rows,'lines':lines,'attributes':attrs,'pair_numbers':numbers,'pairs':pairs,'colors':colors}
def main():
 parser=argparse.ArgumentParser();parser.add_argument('--binary',required=True,type=Path);parser.add_argument('--fixture',required=True,type=Path);parser.add_argument('--output',required=True,type=Path);args=parser.parse_args()
 frames=[]
 for cols,rows in sizes:
  for page,name in enumerate(names,1):
   result=subprocess.run([str(args.binary.resolve()),'preview','--fixture',str(args.fixture.resolve()),'--size',f'{cols}x{rows}','--page',str(page),'--color'],capture_output=True,text=True,check=True)
   frames.append(convert(result.stdout,f'{name}-{cols}x{rows}',cols,rows))
 fixture=json.loads(args.fixture.read_text());data={'captured_at':datetime.now(timezone.utc).isoformat(),'description':'Production Go ui.Preview/View output transcribed from captured ANSI; fixture contains synthetic demonstration data.','fixture_origin':fixture.get('origin'),'fixture_captured_at':fixture.get('captured_at'),'palette_mode':'stitch-rgb','term':'forced truecolor preview','color_count':256,'attribute_masks':masks,'frames':frames}
 args.output.parent.mkdir(parents=True,exist_ok=True);args.output.write_text(json.dumps(data,ensure_ascii=False,indent=2)+'\n');print('Captured',len(frames),'Go production View frames')

if __name__=="__main__":
 main()
