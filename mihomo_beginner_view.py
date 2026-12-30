"""Cell-aligned, beginner-first presentation of the selected Stitch design.

Rendering has no network or filesystem side effects. Blue denotes keyboard
focus; green denotes the currently active node, service, or subscription.
"""
import curses
from dataclasses import dataclass
from datetime import datetime
from zoneinfo import ZoneInfo
import math
import os
import re

from mihomo_common import redact
from mihomo_six_page import cell_width, fit_cells, label, short, size, subscription_summary

VERSION = '1.2.0'
NAV_ORDER = (0, 1, 2, 3, 5, 4)
TITLES = {0: ('首页', 'Home'), 1: ('节点选择', 'Nodes'), 2: ('订阅管理', 'Subscriptions'),
          3: ('流量查看', 'Traffic'), 5: ('日志', 'Logs'), 4: ('设置', 'Settings')}
_FLAGS = re.compile('[\U0001f1e6-\U0001f1ff]')


@dataclass(frozen=True)
class Layout:
    x: int
    width: int
    compact: bool
    header_y: int
    nav_y: int
    heading_y: int
    toolbar_y: int
    body_y: int
    body_height: int


def layout_for(rows, cols):
    """One cell-based viewport shared by all six pages after every resize."""
    width, x = max(0, cols-5), 2
    compact = rows < 20 or width < 68
    body_y = 3 if compact else 6
    return Layout(x, width, compact, 0 if compact else 1,
                  1 if compact else 3, body_y, body_y,
                  body_y, max(0, rows-4-body_y))


def _mono_theme():
    return {'base': 0, 'header': curses.A_BOLD, 'surface': 0, 'raised': 0,
            'muted': curses.A_DIM, 'border': curses.A_DIM,
            'primary': curses.A_BOLD, 'focus': curses.A_REVERSE,
            'nav': curses.A_REVERSE | curses.A_BOLD,
            'active': curses.A_BOLD, 'active_focus': curses.A_REVERSE | curses.A_BOLD,
            'error': curses.A_BOLD, 'warning': curses.A_BOLD,
            'muted_surface': curses.A_DIM, 'muted_raised': curses.A_DIM,
            'primary_surface': curses.A_BOLD, 'active_base': curses.A_BOLD,
            'success_badge': curses.A_REVERSE | curses.A_BOLD,
            'button': curses.A_REVERSE | curses.A_BOLD, 'danger': curses.A_BOLD,
            'surface_low': 0, 'muted_low': curses.A_DIM, 'outline': curses.A_DIM}


def init_theme(settings=None, terminal=curses):
    """Translate Stitch blue/green surfaces to available terminal color pairs."""
    settings = settings or {}
    from mihomo_terminal import set_rgb_palette
    set_rgb_palette()
    fallback = _mono_theme()
    if settings.get('color_mode') == 'none':
        return fallback
    try:
        if not terminal.has_colors():
            return fallback
        terminal.start_color()
        if terminal.COLORS < 8 or terminal.COLOR_PAIRS <= 24:
            return fallback
        rich = terminal.COLORS >= 256 and settings.get('color_mode') != '8'
        hint = os.environ.get('COLORFGBG', '').split(';')[-1]
        light = settings.get('theme') == 'light' or settings.get('theme') == 'auto' and hint in {'7', '15'}
        if rich:
            base, head, surface, raised = (255, 254, 254, 252) if light else (233, 232, 235, 236)
            text, muted, edge = (234, 240, 248) if light else (255, 246, 239)
            blue, focus_bg, focus_text, green = (25, 252, 234, 28) if light else (111, 236, 255, 78)
            red, amber = (160, 130) if light else (210, 215)
            if not light and settings.get('color_mode') == 'auto':
                values = {233:'#101418',232:'#0B0E13',234:'#191C21',235:'#1D2025',236:'#272A2F',
                          255:'#E1E2E9',246:'#C2C6D6',239:'#424754',240:'#8C909F',111:'#ADC6FF',
                          18:'#002E6A',78:'#4EDEA3',22:'#003824',210:'#FFB4AB',215:'#FFB95F'}
                set_rgb_palette({k:tuple(int(v[i:i+2],16) for i in (1,3,5)) for k,v in values.items()})
        else:
            base = head = surface = raised = terminal.COLOR_WHITE if light else terminal.COLOR_BLACK
            text = muted = edge = terminal.COLOR_BLACK if light else terminal.COLOR_WHITE
            blue = terminal.COLOR_BLUE if light else terminal.COLOR_CYAN
            focus_bg, focus_text, green = base, text, terminal.COLOR_GREEN
            red, amber = terminal.COLOR_RED, terminal.COLOR_YELLOW
        palette = [('base', text, base), ('header', text, head), ('surface', text, surface),
                   ('raised', text, raised), ('muted', muted, base), ('border', edge, base),
                   ('primary', blue, base), ('focus', focus_text, focus_bg), ('nav', 18 if rich and not light else head, blue),
                   ('active', green, surface), ('active_focus', 22 if rich and not light else head, green), ('error', red, base),
                   ('warning', amber, base), ('muted_surface', muted, surface),
                   ('muted_raised', muted, raised), ('primary_surface', blue, surface),
                   ('active_base', green, base), ('success_badge', 22 if rich and not light else head, green),
                   ('button', 18 if rich and not light else head, blue),('danger',red,raised),
                   ('surface_low',text,234 if rich and not light else surface),
                   ('muted_low',muted,234 if rich and not light else surface),('outline',muted,surface)]
        theme = {}
        for index, (name, fg, bg) in enumerate(palette, 1):
            terminal.init_pair(index, fg, bg)
            theme[name] = terminal.color_pair(index)
        for name in ('nav', 'active', 'active_focus', 'primary', 'success_badge', 'button'):
            theme[name] |= curses.A_BOLD
        return theme
    except (curses.error, AttributeError, ValueError):
        set_rgb_palette()
        return fallback


class Painter:
    """All widths are terminal cells; content cannot overwrite the last column."""
    def __init__(self, screen, model, theme):
        self.screen, self.model, self.theme = screen, model, theme
        self.rows, self.cols = screen.getmaxyx()
        self.ascii = model.data.get('settings', {}).get('glyph_mode') == 'ascii'

    def put(self, y, x, text, role='base', width=None, bold=False):
        if not 0 <= y < self.rows or not 0 <= x < self.cols-1:
            return
        limit = min(self.cols-x-1, max(0, width) if width is not None else self.cols)
        if limit <= 0:
            return
        text = _FLAGS.sub('', redact(text)).replace('\n', ' ').replace('\r', ' ').replace('\t', ' ')
        if self.ascii:
            text = text.translate(str.maketrans({'—': '-', '…': '.', '│': '|', '─': '-',
                                                '↑': '^', '↓': 'v', '·': ':', '×': 'x',
                                                '┌': '+', '┐': '+', '└': '+', '┘': '+'}))
        text = fit_cells(text, limit)
        try:
            self.screen.addstr(y, x, text, self.theme.get(role, 0) | (curses.A_BOLD if bold else 0))
        except curses.error:
            pass

    def fill(self, y, x, height, width, role='base'):
        for row in range(max(0, y), min(self.rows, y+height)):
            self.put(row, max(0, x), ' '*max(0, width), role, width)

    def box(self, y, x, height, width, title='', focused=False, role='surface'):
        if height < 3 or width < 6:
            return
        self.fill(y, x, height, width, 'raised' if focused else role)
        edge = 'primary' if focused else 'border'
        self.put(y, x, '┌'+'─'*(width-2)+'┐', edge, width)
        self.put(y+height-1, x, '└'+'─'*(width-2)+'┘', edge, width)
        for row in range(y+1, y+height-1):
            self.put(row, x, '│', edge, 1)
            self.put(row, x+width-1, '│', edge, 1)
        if title:
            self.put(y, x+2, ' '+short(title, width-6, self.ascii)+' ', edge, width-4, True)

    def row(self, y, x, width, text, focused=False, role='surface'):
        actual = 'focus' if focused else role
        self.fill(y, x, 1, width, actual)
        self.put(y, x, ('> ' if focused else '  ')+short(text, max(0, width-2), self.ascii), actual, width)
        if focused:
            self.put(y,x,'>','primary',1,True)

    def button(self,y,x,text,focused=False,danger=False,width=None):
        width = min(width if width is not None else cell_width(text)+2, self.cols-x-1)
        role = 'danger' if danger else 'button'
        self.fill(y,x,1,width,role)
        self.put(y,x,('>' if focused else ' ')+short(text,max(0,width-2),self.ascii),role,width,True)


class ViewportPainter:
    """Source-order card canvas clipped to the available terminal body."""
    def __init__(self,base,top,height,scroll=0):
        self.base,self.top,self.height,self.scroll = base,top,max(0,height),max(0,scroll)
        self.rows,self.cols,self.model,self.theme,self.ascii = base.rows,base.cols,base.model,base.theme,base.ascii
    def put(self,y,x,text,role='base',width=None,bold=False):
        row = self.top+y-self.scroll
        if self.top <= row < self.top+self.height:
            self.base.put(row,x,text,role,width,bold)
    def fill(self,y,x,height,width,role='base'):
        for row in range(max(y,self.scroll),min(y+height,self.scroll+self.height)):
            self.put(row,x,' '*max(0,width),role,width)
    box = Painter.box
    row = Painter.row
    button = Painter.button


def _number(value, default=0):
    try:
        number = float(value)
        return number if math.isfinite(number) else default
    except (ValueError, TypeError, OverflowError):
        return default


def _uptime(value):
    seconds = max(0, int(_number(value)))
    hours, minutes = seconds//3600, seconds//60 % 60
    return '%dh %02dm' % (hours, minutes) if hours else '%dm %02ds' % (minutes, seconds % 60)


def _window(model, page, count, height):
    """Retain independent cursor/scroll state without changing backend context."""
    if count <= 0 or height <= 0:
        return 0
    cursor = min(max(0, model.cursors[page]), count-1)
    offset = max(0, min(model.offsets[page], max(0, count-height)))
    if cursor < offset:
        offset = cursor
    elif cursor >= offset+height:
        offset = cursor-height+1
    model.offsets[page] = offset
    return offset


def _spark(values, width, ascii_mode=False):
    if not values or width < 1:
        return ''
    numbers = [max(0, _number(value)) for value in values]
    if len(numbers) > width:
        numbers = [max(numbers[i*len(numbers)//width:(i+1)*len(numbers)//width] or [0]) for i in range(width)]
    maximum = max(numbers) or 1
    glyphs = '.:-=+*#@' if ascii_mode else '▁▂▃▄▅▆▇█'
    return ''.join(glyphs[min(7, int(number/maximum*7))] for number in numbers)


def _help(model):
    common = model.tr('Tab 切区域  ↑↓ 选择  Enter 操作  1–6 页面  ? 帮助  q 退出',
                      'Tab area  Up/Down select  Enter act  1–6 pages  ? help  q quit')
    if model.page == 1:
        return model.tr('Enter 使用节点  T 测试全部  S 排序  / 搜索  Tab 更多操作',
                        'Enter use node  T test all  S sort  / search  Tab actions')
    if model.page == 2:
        return model.tr('Enter 使用  A 添加订阅  U 更新  D 删除  Tab 更多操作',
                        'Enter use  A add  U update  D delete  Tab actions')
    if model.page == 5:
        return model.tr('↑↓ 浏览  P 跟随/暂停  / 搜索  E 导出  Tab 更多操作',
                        'Up/Down scroll  P follow/pause  / search  E export  Tab actions')
    return common


def _header(p, model, layout):
    x,width,y = layout.x,layout.width,layout.header_y
    p.fill(y,x,1,width,'header')
    brand = 'MIHOMO TUI  '+VERSION if width>=65 else 'MIHOMO TUI'
    p.put(y,x,brand,'header',max(12,width//2),True)
    if width>=92:
        p.put(y,x+cell_width(brand)+2,model.tr('新手向导版','Beginner edition'),'muted',20)
    core = model.data.get('core') or {}
    active = next((v for v in model.data.get('profiles',[]) if v.get('active')), {})
    status = model.tr('● 代理运行中','● Running') if core.get('active') is True else model.tr('○ 代理已停止','○ Stopped') if core.get('active') is False else model.tr('读取状态…','Loading…')
    badge_width = min(cell_width(status)+2,max(8,width//3))
    bx = x+width-badge_width
    p.fill(y,bx,1,badge_width,'success_badge' if core.get('active') else 'raised')
    p.put(y,bx+1,status,'success_badge' if core.get('active') else 'muted_raised',badge_width-2,True)
    if width>=76:
        available = max(0,bx-(x+width//2)-2)
        context = model.tr('当前订阅: ','Subscription: ')+label(active.get('name') or model.tr('未选择','None'))
        p.put(y,x+width//2,short(context,available,p.ascii),'header',available)
    full = ['[%d] %s' % (i+1,model.tr(*TITLES[page])) for i,page in enumerate(NAV_ORDER)]
    brief = {0:('首页','Home'),1:('节点','Nodes'),2:('订阅','Subs'),3:('流量','Traffic'),5:('日志','Logs'),4:('设置','Setup')}
    def required(items): return sum(cell_width(t)+2 for t in items)+max(0,len(items)-1)
    if required(full)>width: full=['%d %s' % (i+1,model.tr(*brief[page])) for i,page in enumerate(NAV_ORDER)]
    if required(full)>width: full=[str(i+1) for i in range(6)]
    nx=x
    for page,title in zip(NAV_ORDER,full):
        tw=cell_width(title)+2
        p.put(layout.nav_y,nx,' '+title+' ','nav' if page==model.page else 'muted',tw,page==model.page or model.focus==2)
        nx+=tw+1
    if not layout.compact: p.put(4,x,'─'*width,'border',width)


def _toolbar(p, model, y, x, width):
    tools = model.toolbar() if hasattr(model, 'toolbar') else []
    tools = list(tools or [])
    index = min(max(0, getattr(model, 'tool_cursor', 0)), max(0, len(tools)-1))
    items = ['[%s] %s' % (tool.get('key','Enter'), tool.get('name','')) for tool in tools]
    total = sum(cell_width(item)+3 for item in items)
    # A horizontally scrolled action strip always shows the focused control.
    start = 0
    if model.focus == 1 and total > width:
        start = index
        used = cell_width(items[index])+3 if items else 0
        while start > 0 and used+cell_width(items[start-1])+3 <= width:
            start -= 1
            used += cell_width(items[start])+3
    if start:
        p.put(y, x, '< ', 'muted', 2)
        x, width = x+2, width-2
    for i in range(start, len(items)):
        item = items[i]
        desired = cell_width(item)+2
        if desired > width and i != start:
            if width >= 2:
                p.put(y, x, ' >', 'muted', 2)
            break
        desired = min(desired, width)
        p.put(y, x, ' '+item+' ', 'focus' if model.focus == 1 and i == index else 'primary', desired)
        x, width = x+desired+1, width-desired-1
        if width <= 0:
            break


def _action_text(entry):
    value = entry.get('value')
    return label(entry.get('name',''))+('  '+label(value) if value not in (None, '') else '')


def _action_index(model,action):
    return next((i for i,row in enumerate(model.dashboard_rows()) if row.get('action')==action),-1)


def _home_focused(model,action):
    index=_action_index(model,action)
    return index>=0 and model.focus==0 and model.cursors[0]==index


def _group_nodes(model):
    rows=list(model.data.get('nodes') or [])
    names=model.current_group().get('all')
    return [row for row in rows if row.get('name') in names] if names is not None else rows


def _tool_focused(model,action):
    tools=model.toolbar()
    return model.focus==1 and bool(tools) and tools[model.tool_cursor%len(tools)]['id']==action


def bar_chart(p,y,x,height,width,upload,download):
    """Two real series, rendered as terminal columns with no sample inventions."""
    count=min(16,len(upload),len(download),max(1,width//3))
    if count<=0 or height<=0:
        p.put(y,x,p.model.tr('等待速率采样…','Waiting for rate samples…'),'muted_low',width)
        return
    upload=[max(0,_number(v)) for v in upload[-count:]]
    download=[max(0,_number(v)) for v in download[-count:]]
    peak=max(upload+download) or 1
    pitch=max(3,width//count)
    for i,(up,down) in enumerate(zip(upload,download)):
        uh=int(round(up/peak*height));dh=int(round(down/peak*height))
        for row in range(height):
            bottom=height-row
            if bottom<=dh:p.put(y+row,x+i*pitch,'█','active',1)
            if bottom<=uh:p.put(y+row,x+i*pitch+1,'█','primary_surface',1)
    p.put(y+height-1,x,'─'*width,'border',width) if not any(upload+download) else None


def _home_power(p,model,y,x,h,w):
    core=model.data.get('core') or {}
    running=core.get('active') is True
    p.box(y,x,h,w,model.tr('代理总开关','Proxy power'),_home_focused(model,'core.toggle'))
    if running:
        for row in range(y+1,y+h-1):p.put(row,x,'┃','active',1)
    title=model.tr('代理正在运行','Proxy is running') if running else model.tr('代理已停止','Proxy is stopped') if core.get('active') is False else model.tr('正在读取状态','Loading status')
    p.put(y+1,x+3,title,'active' if running else 'muted_surface',w-6,True)
    if h>=8:p.put(y+2,x+3,model.tr('已运行 ','Uptime ')+_uptime(core.get('uptime')),'muted_surface',w-6)
    sy=y+3 if h>=8 else y+2
    states=[('system_proxy','proxy.toggle','系统代理','System proxy'),('tun','tun.toggle','虚拟网卡 (TUN)','Virtual interface (TUN)')]
    for offset,(key,action,zh,en) in enumerate(states):
        state=model.data.get(key) or {}
        if w>=42:
            half=(w-6)//2;bx=x+3+offset*(half+1)
            chosen=_home_focused(model,action)
            p.fill(sy,bx,2,half,'raised' if chosen else 'surface_low')
            p.put(sy,bx,('> ' if chosen else '')+model.tr(zh,en),'primary_surface' if chosen else 'muted_low',half,chosen)
            text=model.tr('已接管','Managed') if state.get('enabled') else model.tr('未开启','Off')
            if state.get('available') is False:text=model.tr('不可用','Unavailable')
            p.put(sy+1,bx,text,'active' if state.get('enabled') else 'surface_low',half,True)
        else:
            text=model.tr(zh,en)+'  '+model.enabled(state)
            p.row(sy+offset,x+1,w-2,text,_home_focused(model,action),'surface_low')
    label_text=model.tr('[Space] 停止代理','[Space] Stop proxy') if running else model.tr('[Space] 启动代理','[Space] Start proxy')
    p.button(y+h-2,x+3,label_text,_home_focused(model,'core.toggle') or _tool_focused(model,'core.toggle'),running,min(w-6,cell_width(label_text)+2))
    if h>=10:p.put(y+h-3,x+3,model.tr('系统代理仅作用于支持它的桌面应用','System proxy affects supported desktop apps'),'muted_surface',w-6)


def _home_modes(p,model,y,x,h,w):
    p.box(y,x,h,w,model.tr('网络模式','Network mode'))
    modes=[('rule','规则模式 (Rule)','Rule mode','按配置中的规则处理流量','Follow configured rules'),
           ('global','全局模式 (Global)','Global mode','所有请求使用全局策略组','Use the GLOBAL group'),
           ('direct','直连模式 (Direct)','Direct mode','直接连接，不经过代理节点','Connect without proxy nodes')]
    item_h=4 if h>=16 else 2
    gap=1 if h>=10 else 0
    start=y+1
    for i,(mode,zh,en,desc,english) in enumerate(modes):
        by=start+i*(item_h+gap)
        chosen=_home_focused(model,'mode.'+mode)
        active=model.data.get('mode')==mode
        inner_h=min(item_h,y+h-1-by)
        if inner_h<=0:continue
        if inner_h>=3:p.box(by,x+2,inner_h,w-4,'',chosen,'surface_low');ty=by+1
        else:p.fill(by,x+2,inner_h,w-4,'raised' if chosen else 'surface_low');ty=by
        p.put(ty,x+3,('> ' if chosen else '  ')+model.tr(zh,en),'primary_surface' if chosen else 'surface',max(0,w-15),True)
        if active:
            badge=model.tr('正在使用','In use');bw=cell_width(badge)+2
            p.fill(ty,x+w-bw-3,1,bw,'success_badge');p.put(ty,x+w-bw-2,badge,'success_badge',bw-2,True)
        elif w>=38:p.put(ty,x+w-9,model.tr('切换','Switch'),'muted_surface',6)
        if inner_h>=2:p.put(ty+1,x+5,model.tr(desc,english),'muted_low',w-8)


def _home_node(p,model,y,x,h,w):
    p.box(y,x,h,w,model.tr('当前使用节点','Current node'),_home_focused(model,'node.open') or _home_focused(model,'nodes.test_all'))
    group=model.current_group()
    current=group.get('now') or model.data.get('selected') or ''
    node=next((v for v in model.data.get('nodes',[]) if v.get('name')==current),{})
    failed=node.get('status') in {'failed','unavailable','timeout','error'}
    name=label(current) or model.tr('尚未选择节点','No node selected')
    delay=model.tr('测试失败','Test failed') if failed else size(None) if node.get('delay') is None else '%d ms'%_number(node['delay'])
    available=sum(v.get('status')=='available' for v in _group_nodes(model))
    info=label(node.get('type') or model.tr('协议未提供','Protocol unavailable'))+'  '+model.tr('策略组: ','Group: ')+label(group.get('name') or '—')
    total=len(_group_nodes(model))
    if w>=60:
        p.put(y+1,x+3,name,'surface',w-33,True)
        p.put(y+2,x+3,info,'primary_surface',w-33)
        p.put(y+1,x+w-28,model.tr('当前延迟','Latency'),'muted_surface',12)
        p.put(y+1,x+w-15,model.tr('可用节点','Available'),'muted_surface',12)
        p.put(y+2,x+w-28,delay,'error' if failed else 'active',12,True)
        p.put(y+2,x+w-15,str(available)+' / '+str(total),'surface',12,True)
        p.put(y+3,x+3,model.tr('延迟仅反映测试地址的响应，不代表带宽','Latency measures the test endpoint, not bandwidth'),'muted_surface',w-6)
    else:
        p.put(y+1,x+3,name,'surface',w-6,True)
        p.put(y+2,x+3,info,'primary_surface',w-6)
        p.put(y+3,x+3,model.tr('当前延迟 ','Latency ')+delay+'  '+model.tr('已测可用 ','Available ')+str(available)+' / '+str(total),'error' if failed else 'active',w-6)
    if h>=9:
        alternatives=sorted([v for v in _group_nodes(model) if v.get('name')!=current and v.get('status')=='available' and v.get('delay') is not None],key=lambda v:v['delay'])[:2]
        fast='  '.join(short(v['name'],max(6,(w-16)//2),p.ascii)+' (%dms)'%v['delay'] for v in alternatives)
        p.put(y+5,x+3,model.tr('备选快节点: ','Alternatives: ')+(fast or model.tr('暂无测速结果','No measured alternatives')),'muted_surface',w-6)
    first=model.tr('[T] 一键测速','[T] Test nodes');second=model.tr('[2] 切换节点','[2] Choose node')
    fw=min(cell_width(first)+2,max(8,(w-7)//2))
    p.button(y+h-2,x+3,first,_home_focused(model,'nodes.test_all') or _tool_focused(model,'nodes.test_all'),False,fw)
    p.button(y+h-2,x+4+fw,second,_home_focused(model,'node.open') or _tool_focused(model,'node.open'),False,max(0,w-fw-7))


def _home_traffic(p,model,y,x,h,w):
    p.box(y,x,h,w,model.tr('实时上传与下载','Live upload and download'),_home_focused(model,'traffic.open'))
    realtime=model.data.get('realtime') or {};core=model.data.get('core') or {};stats=model.data.get('stats') or {}
    columns=[('实时下载','Download',realtime.get('download',core.get('download_rate')),'active'),('实时上传','Upload',realtime.get('upload',core.get('upload_rate')),'primary_surface'),('今日已用流量','Today traffic',stats.get('total'),'surface')]
    step=max(1,(w-6)//3)
    for i,(zh,en,value,role) in enumerate(columns):
        bx=x+3+i*step
        p.put(y+1,bx,model.tr(zh,en),'muted_surface',step-1)
        p.put(y+2,bx,size(value)+('/s' if i<2 else ''),role,step-1,True)
    p.put(y+3,x+3,model.tr('近期速率趋势','Recent rate trend'),'muted_surface',w-6)
    if w>=45:
        p.put(y+3,x+w-21,model.tr('■ 下载','■ Down'),'active',8)
        p.put(y+3,x+w-12,model.tr('■ 上传','■ Up'),'primary_surface',8)
    trend=realtime.get('trend') or []
    chart_h=max(1,min(7,h-7))
    bar_chart(p,y+4,x+3,chart_h,w-6,[v.get('upload') for v in trend],[v.get('download') for v in trend])
    if 4+chart_h<h-2:
        p.put(y+4+chart_h,x+3,model.tr('较早','Earlier'),'muted_surface',12)
        p.put(y+4+chart_h,x+w-9,model.tr('现在','Now'),'muted_surface',6)
    if h>=13:
        failed=sum(v.get('status') in {'failed','unavailable','timeout','error'} for v in _group_nodes(model))
        notice=model.tr('%d 个节点上次测速失败 · [5] 查看日志','%d failed node tests · [5] Logs')%failed if failed else model.tr('关闭界面后后台继续记录流量','Background collection continues after closing')
        p.put(y+h-3,x+3,notice,'warning' if failed else 'muted_surface',w-6)
    label_text=model.tr('[4] 流量详情','[4] Traffic details')
    p.button(y+h-2,x+3,label_text,_home_focused(model,'traffic.open'),False,min(w-6,cell_width(label_text)+2))


def _home(p, model, y, x, height, width, compact):
    if height<=0:return
    dual=width>=88
    if dual:
        gap=2;lw=(width-gap)*5//12;rx=x+lw+gap;rw=width-lw-gap
        total=max(18,min(28,height));ph=9 if total>=24 else 7;nh=9 if total>=24 else 7
        cards=[('power',0,x,ph,lw),('modes',ph+1,x,total-ph-1,lw),('node',0,rx,nh,rw),('traffic',nh+1,rx,total-nh-1,rw)]
    else:
        ph,mh,nh,th=max(6,min(8,height)),max(8,min(12,height)),max(7,min(9,height)),max(8,min(13,height))
        cards=[('power',0,x,ph,width),('modes',ph+1,x,mh,width),('node',ph+mh+2,x,nh,width),('traffic',ph+mh+nh+3,x,th,width)]
        total=ph+mh+nh+th+3
    action_cards={'core.toggle':'power','proxy.toggle':'power','tun.toggle':'power','mode.rule':'modes','mode.global':'modes','mode.direct':'modes','mode.menu':'modes','node.open':'node','nodes.test_all':'node','node.current_test':'node','traffic.open':'traffic'}
    entries=model.dashboard_rows();entry=entries[min(model.cursors[0],len(entries)-1)] if entries else {}
    action=entry.get('action')
    if model.focus==1 and model.toolbar():action=model.toolbar()[model.tool_cursor%len(model.toolbar())]['id']
    selected=action_cards.get(action)
    offset=min(max(0,model.offsets[0]),max(0,total-height))
    bounds=next(((by,by+bh) for name,by,_,bh,_ in cards if name==selected),None)
    if bounds:
        start,end=bounds
        span=1
        if selected=='modes':
            mh=end-start;ih=4 if mh>=16 else 2;gap=1 if mh>=10 else 0
            which={'mode.rule':0,'mode.global':1,'mode.direct':2}.get(action,0)
            point=start+1+which*(ih+gap)+(1 if ih>=4 else 0);span=2
        elif selected=='power' and action in {'proxy.toggle','tun.toggle'}:
            point=start+(3 if end-start>=8 else 2)
            if width<88:point+=0 if action=='proxy.toggle' else 1
            span=2 if width>=88 else 1
        else:
            point=end-2
        if point<offset:offset=max(0,point-1)
        elif point+span>offset+height:offset=max(0,point+span-height)
    model.offsets[0]=max(0,min(offset,max(0,total-height)))
    vp=ViewportPainter(p,y,height,model.offsets[0])
    funcs={'power':_home_power,'modes':_home_modes,'node':_home_node,'traffic':_home_traffic}
    for name,by,bx,bh,bw in cards:funcs[name](vp,model,by,bx,bh,bw)


def _nodes(p, model, y, x, height, width, compact):
    if height <= 0: return
    group = model.current_group()
    groups = model.data.get('groups') or []
    name = label(group.get('name','')) or model.tr('没有策略组','No groups')
    other = '  '.join(label(g.get('name')) for g in groups if g.get('name') != group.get('name'))
    p.put(y,x,'['+short(name,max(6,width//2),p.ascii)+']  '+other,'primary',width,True)
    rows = model.nodes()
    manual = group.get('manual',False)
    if height >= 3:
        p.put(y+1,x,model.tr('Enter 使用所选节点','Enter to use selected node') if manual else model.tr('此组由核心自动选择','The core selects this group automatically'),'muted',width)
        y,height = y+2,height-2
    if height <= 0: return
    if not rows:
        p.put(y,x,model.tr('没有匹配节点；清空搜索或换一个策略组','No matching nodes; clear search or switch groups'),'muted',width)
        return
    wide = width >= 67
    tail = 35 if wide else 25
    name_width = max(8,width-tail-2)
    if height >= 3 and not compact:
        p.put(y,x+2,model.tr('节点','Node'),'muted',name_width)
        if wide: p.put(y,x+2+name_width,model.tr('协议','Protocol'),'muted',9)
        p.put(y,x+2+name_width+(10 if wide else 0),model.tr('延迟 / 状态','Delay / status'),'muted',16)
        y,height = y+1,height-1
    start = _window(model,1,len(rows),height)
    current = group.get('now') or model.data.get('selected')
    for offset,node in enumerate(rows[start:start+height]):
        index = start+offset
        selected = model.focus == 0 and model.cursors[1] == index
        role = 'focus' if selected else 'surface'
        row_y = y+offset
        p.fill(row_y,x,1,width,role)
        p.put(row_y,x,('> ' if selected else '  ')+short(node.get('name',''),name_width,p.ascii),role,name_width+2)
        nx = x+name_width+2
        if wide:
            p.put(row_y,nx,node.get('type',''),role,9)
            nx += 10
        failed = node.get('status') in {'failed','unavailable','timeout','error'}
        delay = ('%d ms' % _number(node['delay'])) if node.get('delay') is not None else model.tr('未测速','Untested')
        p.put(row_y,nx,model.tr('失败','Failed') if failed else delay,role,9)
        state = model.tr('可用','OK') if node.get('status') == 'available' else model.tr('待测','Wait') if not failed else ''
        p.put(row_y,nx+10,state,role,5)
        if node.get('name') == current:
            p.put(row_y,x+width-8,model.tr('使用中','Active'),'active_focus' if selected else 'active',8,True)


def _updated_at(model,value):
    raw = label(value)
    if not raw:
        return model.tr('尚未更新','Never updated')
    try:
        timestamp = datetime.fromisoformat(raw.replace('Z','+00:00'))
        if timestamp.tzinfo is not None:
            zone = (model.data.get('settings') or {}).get('stats_timezone')
            if zone:
                try:
                    timestamp = timestamp.astimezone(ZoneInfo(zone))
                except (ValueError,KeyError):
                    pass
        # A source timestamp without an offset is shown as supplied.
        return timestamp.strftime('%m-%d %H:%M')
    except (ValueError,TypeError,OverflowError):
        return raw.replace('T',' ')[:19]


def _profiles(p, model, y, x, height, width, compact):
    rows = model.profiles()
    if not rows:
        p.put(y,x+2,model.tr('还没有订阅','No subscriptions yet'),'primary',width-4,True)
        if height >= 2:
            p.put(y+1,x+2,model.tr('选择 [A] 添加，粘贴订阅链接即可','Choose [A] Add, then paste a subscription link'),'muted',width-4)
        return
    card_height = 3 if compact else 5
    visible = max(1,height//card_height)
    start = _window(model,2,len(rows),visible)
    for offset,profile in enumerate(rows[start:start+visible]):
        index = start+offset
        by = y+offset*card_height
        selected = model.focus == 0 and model.cursors[2] == index
        actual_height = min(card_height,height-offset*card_height)
        role = 'focus' if selected else 'surface'
        if not compact and actual_height >= 4:
            p.box(by,x,actual_height,width,'',selected)
            bx,bw = x+2,width-4
            name_y = by+1
        else:
            p.fill(by,x,actual_height,width,role)
            bx,bw,name_y = x,width,by
        p.put(name_y,bx,('> ' if selected else '  ')+short(profile.get('name',''),max(0,bw-12),p.ascii),role,bw-10,True)
        if profile.get('active'):
            p.put(name_y,bx+bw-8,model.tr('使用中','Active'),'active_focus' if selected else 'active',8,True)
        counts = []
        for key,zh,en in [('node_count','个节点','nodes'),('group_count','个策略组','groups'),('rule_count','条规则','rules')]:
            if key == 'node_count' and profile.get(key) == 0 and _number(profile.get('provider_count')) > 0:
                counts.append(model.tr('节点由资源提供','Nodes supplied by providers'))
            elif profile.get(key) is not None:
                counts.append(str(profile[key])+' '+model.tr(zh,en))
        updated = _updated_at(model,profile.get('updated_at',''))
        details = '  '.join(counts)+'  '+model.tr('更新 ','Updated ')+updated
        if name_y+1 < by+actual_height-1 or compact and actual_height >= 2:
            p.put(name_y+1,bx+2,details,'muted_surface' if not selected else role,bw-2)
        if compact and actual_height >= 3:
            error = profile.get('last_error')
            info = profile.get('subscription_info')
            summary = label(error) if error else subscription_summary(info,model.tr) if info else model.tr('Enter 使用  U 更新  D 删除','Enter use  U update  D delete')
            p.put(by+2,bx+2,summary,'error' if error else 'muted_surface',bw-2)
        elif actual_height >= 5:
            info = profile.get('subscription_info')
            error = profile.get('last_error')
            summary = label(error) if error else subscription_summary(info,model.tr) if info else model.tr('Enter 使用  U 更新  D 删除','Enter use  U update  D delete')
            p.put(name_y+2,bx+2,summary,'error' if error else 'muted_surface',bw-2)


def _traffic(p, model, y, x, height, width, compact):
    stats = model.data.get('stats') or {}
    if height <= 0: return
    period = {'day':('日','Day'),'week':('周','Week'),'month':('月','Month')}.get(model.period,('日','Day'))
    summary = model.tr('累计 ','Total ')+size(stats.get('total'))+'  '+model.tr('↑ 上传 ','Up ')+size(stats.get('upload'))+'  '+model.tr('↓ 下载 ','Down ')+size(stats.get('download'))
    if compact or height < 12:
        p.put(y,x,summary,'primary',width,True)
        y,height = y+1,height-1
    else:
        gap = 2
        panel_width = (width-gap*2)//3
        for i,(key,zh,en) in enumerate([('total','总流量','Total'),('upload','↑ 上传','Up'),('download','↓ 下载','Down')]):
            bx = x+i*(panel_width+gap)
            bw = panel_width if i < 2 else width-i*(panel_width+gap)
            p.box(y,bx,4,bw,model.tr(zh,en))
            p.put(y+1,bx+3,size(stats.get(key)),'primary_surface',bw-6,True)
            p.put(y+2,bx+3,model.tr(*period)+'  '+label(stats.get('date') or stats.get('range_start') or model.date or model.tr('当前','Current'))[:10],'muted_surface',bw-6)
        y,height = y+5,height-5
    paths = stats.get('paths') or {}
    path_text = '  '.join(model.tr(zh,en)+' '+size(paths.get(key)) for key,zh,en in [('proxy','代理','Proxy'),('direct','直连','Direct'),('unclassified','未分类','Unclassified')])
    if height > 0:
        p.put(y,x,path_text,'muted',width)
        y,height = y+1,height-1
    timeline = stats.get('timeline') or []
    if timeline and height >= 5:
        p.put(y,x,_spark([r.get('total',_number(r.get('upload'))+_number(r.get('download'))) for r in timeline],width,p.ascii),'primary',width)
        y,height = y+1,height-1
    coverage = stats.get('coverage')
    if height >= 4:
        note = model.tr('采样排行 · 覆盖 ', 'Sampled ranking · coverage ')+('%.1f%%' % _number(coverage) if coverage is not None else model.tr('尚无数据','No data'))
        if stats.get('gaps'): note += model.tr(' · 有采样中断',' · sampling gaps')
        p.put(y,x,note,'muted',width)
        y,height = y+1,height-1
    if height <= 0: return
    by_kind = stats.get('rankings_by') or {}
    simultaneous = width >= 90 and not compact and bool(by_kind)
    if simultaneous:
        for i,(kind,zh,en) in enumerate([('app','应用','Applications'),('domain','域名','Domains'),('node','节点','Nodes')]):
            bw = (width-4)//3
            bx = x+i*(bw+2)
            if i == 2: bw = width-2*(bw+2)
            rows = model.rankings() if kind == model.rank else by_kind.get(kind) or []
            _rank_panel(p,model,y,bx,height,bw,rows,model.tr(zh,en),kind == model.rank)
    else:
        rank_name = {'app':('应用','Applications'),'domain':('域名','Domains'),'node':('节点','Nodes')}.get(model.rank,('应用','Applications'))
        rows = model.rankings()
        _rank_panel(p,model,y,x,height,width,rows,model.tr(*rank_name),True)


def _rank_panel(p,model,y,x,height,width,rows,title,selected):
    framed = height >= 5 and width >= 25
    if framed:
        p.box(y,x,height,width,title,selected and model.focus == 0)
        y,x,height,width = y+1,x+1,height-2,width-2
    else:
        p.put(y,x,title,'primary',width,True)
        y,height = y+1,height-1
    start = _window(model,3,len(rows),height) if selected else 0
    if not rows:
        p.put(y,x+1,model.tr('尚无采样记录','No sampled records'),'muted_surface',width-2)
        return
    for offset,row in enumerate(rows[start:start+height]):
        focused = selected and model.focus == 0 and model.cursors[3] == start+offset
        role = 'focus' if focused else 'surface'
        p.fill(y+offset,x,1,width,role)
        suffix = size(row.get('total'))
        name_width = max(4,width-cell_width(suffix)-4)
        p.put(y+offset,x,('> ' if focused else '  ')+short(row.get('name',''),name_width,p.ascii),role,name_width+2)
        p.put(y+offset,x+width-cell_width(suffix)-1,suffix,role,cell_width(suffix)+1)


def _logs(p,model,y,x,height,width,compact):
    if height <= 0: return
    tr = model.tr
    view = getattr(model,'diagnostic_view','logs')
    if view != 'logs':
        rows = model.diagnostic_rows()
        start = _window(model,5,len(rows),height)
        for offset,row in enumerate(rows[start:start+height]):
            text = row.get('message') if isinstance(row,dict) else str(row)
            if text is None: text = '  '.join(label(row.get(k,'')) for k in ('name','kind','status'))
            p.row(y+offset,x,width,text,model.focus == 0 and model.cursors[5] == start+offset)
        return
    status = tr('跟随最新日志','Following latest logs') if model.follow else tr('已暂停','Paused')
    if not model.follow and getattr(model,'log_new',0):
        status += tr(' · %d 条新日志',' · %d new logs') % model.log_new
    counts = {}
    for row in (model.data.get('diagnostics') or {}).get('logs') or []:
        if isinstance(row,dict):
            key = str(row.get('level','')).lower(); counts[key] = counts.get(key,0)+1
    p.put(y,x,status+'  '+tr('级别 ','Level ')+label(model.log_level),'primary',width,True)
    y,height = y+1,height-1
    if not compact and height >= 7:
        p.put(y,x,'  '.join('%s %s' % (key.upper(),counts[key]) for key in ('info','warning','error') if counts.get(key)) or tr('还没有日志','No logs yet'),'muted',width)
        y,height = y+1,height-1
    rows = model.diagnostic_rows()
    if not rows:
        p.put(y,x,tr('没有匹配日志；调整级别或清空搜索','No matching logs; change level or clear search'),'muted',width)
        return
    start = _window(model,5,len(rows),height)
    for offset,row in enumerate(rows[start:start+height]):
        selected = model.focus == 0 and model.cursors[5] == start+offset
        role = 'focus' if selected else 'surface'
        p.fill(y+offset,x,1,width,role)
        time = label(row.get('time',''))
        if len(time) > 8: time = time[11:19] if 'T' in time else time[-8:]
        level = str(row.get('level','')).lower()
        level_text = {'warning':'WARN','warn':'WARN','error':'ERROR','info':'INFO','debug':'DEBUG'}.get(level,level.upper() or 'LOG')
        prefix = ('> ' if selected else '  ')+time.ljust(8)+' '+level_text.ljust(5)+' '
        p.put(y+offset,x,prefix,'focus' if selected else 'error' if level == 'error' else 'warning' if level in ('warning','warn') else 'muted_surface',min(width,cell_width(prefix)))
        p.put(y+offset,x+cell_width(prefix),row.get('message',''),role,max(0,width-cell_width(prefix)))


def _setting_value(model,key):
    settings = model.data.get('settings') or {}
    value = settings.get(key)
    if key == 'mixed_port' and key not in settings:
        value = (model.data.get('lan') or {}).get('port')
        if value is None:
            local = str(model.data.get('local_proxy') or '')
            value = local.rsplit(':',1)[-1] if ':' in local else None
    if isinstance(value,bool): return model.tr('开启','On') if value else model.tr('关闭','Off')
    choices = {'theme':{'dark':('深色','Dark'),'light':('浅色','Light'),'auto':('自动','Auto')},
               'language':{'zh':('中文','Chinese'),'en':('English','English')},
               'glyph_mode':{'unicode':('标准','Unicode'),'ascii':('兼容','ASCII')},
               'color_mode':{'auto':('自动','Auto'),'none':('无颜色','Monochrome'),'256':('256 色','256 colors'),'8':('8 色','8 colors')}}
    translated = choices.get(key,{}).get(value)
    if translated: return model.tr(*translated)
    units = {'test_timeout_ms':(' ms',' ms'),'stats_sample_seconds':(' 秒',' sec'),
             'stats_minute_days':(' 天',' days'),'stats_daily_days':(' 天',' days'),
             'refresh_seconds':(' 秒',' sec')}
    if value is None: return model.tr('未设置','Unset')
    if key == 'control_token': return '********' if value else model.tr('本机默认','Local default')
    suffix = model.tr(*units[key]) if key in units else ''
    return label(value)+suffix


def _settings(p,model,y,x,height,width,compact):
    rows = list(model.setting_rows() if hasattr(model,'setting_rows') else model.entries())
    if height <= 0: return
    if not compact and height >= 12:
        p.put(y,x,model.tr('Enter 打开选项 · 常用设置','Enter to choose · basic settings') if not getattr(model,'advanced',False) else model.tr('高级设置已展开','Advanced settings expanded'),'muted',width)
        y,height = y+2,height-2
    start = _window(model,4,len(rows),height)
    value_width = min(32,max(14,width//3))
    label_width = max(6,width-value_width-3)
    for offset,entry in enumerate(rows[start:start+height]):
        key = entry[0]
        text = model.tr(entry[1],entry[2])
        selected = model.focus == 0 and model.cursors[4] == start+offset
        role = 'focus' if selected else 'surface'
        p.fill(y+offset,x,1,width,role)
        p.put(y+offset,x,('> ' if selected else '  ')+short(text,label_width-2,p.ascii),role,label_width)
        p.put(y+offset,x+label_width+1,_setting_value(model,key),role if selected else 'primary_surface',value_width)


def _edit_display(text,cursor,width,sensitive=False):
    """Keep the insertion cursor visible even for long links and passwords."""
    cursor = min(max(0,cursor),len(text))
    text = '*'*len(text) if sensitive else text
    before,after = text[:cursor],text[cursor:]
    allowance = max(0,width-1)
    # At most one screenful of leading text is retained, measured in cells.
    while before and cell_width(before) > allowance:
        before = before[1:]
    return fit_cells(before+'|'+after,max(0,width))


def _dialog(p,model):
    dialog = {'kind':'pending','title':model.tr('虚拟网卡待确认','Confirm virtual adapter')} if model.pending else model.dialog
    if not dialog or p.rows < 6 or p.cols < 20: return
    kind = dialog.get('kind')
    fields = dialog.get('fields') or []
    items = dialog.get('items') or []
    content_count = len(fields)*2 if kind == 'form' else len(items) if kind == 'menu' else len(dialog.get('lines') or [])
    desired = 7 if kind in ('confirm','pending','search') else max(7,min(20,content_count+5))
    height = min(desired,p.rows-3)
    width = min(86,p.cols-4)
    y,x = max(1,(p.rows-height)//2),max(1,(p.cols-width)//2)
    p.box(y,x,height,width,dialog.get('title',''),True,'raised')
    inner_width,available = width-4,height-4
    footer = model.tr('Esc 返回','Esc back')
    lines = []
    if kind == 'pending':
        lines = [model.tr('剩余 %d 秒；未确认会自动恢复','%d seconds left; unconfirmed changes auto-restore') % model.remaining,
                 model.tr('Enter 保留  Esc 恢复  q 恢复后退出','Enter keep  Esc restore  q restore then quit'),model.message]
    elif kind == 'confirm':
        lines = [dialog.get('title',''),model.tr('Enter / y 确认    Esc / n 取消','Enter / y confirm    Esc / n cancel')]
    elif kind == 'search':
        lines = [_edit_display(dialog.get('text',''),dialog.get('cursor',0),inner_width),model.tr('Enter 保留搜索  Esc 取消','Enter keep search  Esc cancel')]
    elif kind == 'menu':
        index = min(max(0,dialog.get('index',0)),max(0,len(items)-1))
        start = max(0,min(index-available+1,max(0,len(items)-available)))
        for offset,item in enumerate(items[start:start+available]):
            chosen = start+offset == index
            text = item.get('name','') if isinstance(item,dict) else str(item)
            p.row(y+1+offset,x+1,width-2,text,chosen,'raised')
        footer = model.tr('↑↓ 选择  Enter 确认  Esc 返回','Up/Down choose  Enter confirm  Esc back')
    elif kind == 'form':
        focused = min(max(0,dialog.get('field',0)),max(0,len(fields)-1))
        for index,field in enumerate(fields):
            value = str((dialog.get('values') or {}).get(field['key'],''))
            value = _edit_display(value,dialog.get('cursor',0),inner_width-2,field.get('sensitive',False)) if index == focused else '*'*min(len(value),inner_width-2) if field.get('sensitive') else short(value,inner_width-2,p.ascii)
            lines.extend([('> ' if index == focused else '  ')+field.get('label',''),'  '+value])
        start = max(0,min(focused*2,max(0,len(lines)-available)))
        if focused*2+1 >= start+available: start = focused*2+2-available
        lines = lines[start:start+available]
        footer = model.tr('Tab 切字段  Enter 提交  Esc 取消','Tab field  Enter submit  Esc cancel')
    else:
        offset = max(0,dialog.get('offset',0))
        lines = (dialog.get('lines') or [])[offset:offset+available]
        footer = model.tr('↑↓ 浏览  Esc 返回','Up/Down scroll  Esc back')
    for offset,line in enumerate(lines[:available]):
        p.put(y+1+offset,x+2,line,'raised',inner_width,kind == 'pending' and offset == 0)
    p.put(y+height-2,x+2,footer,'muted_raised',inner_width)


def draw(screen, model, theme=None):
    """Draw six responsive pages using only the model's public snapshot."""
    theme = theme or _mono_theme()
    p = Painter(screen,model,theme)
    try:
        screen.bkgd(' ',theme.get('base',0))
    except curses.error:
        pass
    screen.erase()
    if p.rows < 8 or p.cols < 34:
        p.put(0,0,'MIHOMO TUI','primary',p.cols-1,True)
        p.put(2,0,model.tr('请放大终端到 40×10','Resize terminal to 40x10'),'muted',p.cols-1)
        p.put(max(0,p.rows-2),0,'q '+model.tr('退出','quit'),'muted',p.cols-1)
        screen.refresh()
        return
    layout = layout_for(p.rows,p.cols)
    compact, x, width = layout.compact, layout.x, layout.width
    p.box(0,0,p.rows,p.cols-1,'',False,'base')
    _header(p,model,layout)
    y, height = layout.body_y, layout.body_height
    if model.page==0:
        _home(p,model,y,x,height,width,compact)
    else:
        from mihomo_stitch_sections import draw_page
        draw_page(p,model,y,x,height,width,compact)
    message = model.message
    api = model.data.get('api') or {}
    if not model.busy and api.get('status') not in ('connected','loading'):
        message = label(api.get('message')) or model.tr('核心连接异常；到 [5] 日志查看','Core connection issue; open [5] Logs')
    if model.focus==1 and model.toolbar():
        tool=model.toolbar()[model.tool_cursor%len(model.toolbar())]
        message=model.tr('操作: ','Action: ')+'['+tool['key']+'] '+tool['name']+model.tr(' · Enter 执行',' · Enter to run')
        if model.busy:message+=model.tr(' · 处理中',' · Working')
    elif model.busy:
        message = model.tr('处理中 · ','Working · ')+message
    p.put(p.rows-3,x,message,'error' if model.message_error else 'muted',width)
    footer = _help(model)
    if width<60:
        footer=model.tr('↑↓选择 Enter执行 ?帮助 q退出','Arrows Enter ?help qquit')
    elif width < cell_width(footer):
        footer = model.tr('Tab 区域  ↑↓选择  Enter操作  ?帮助  q退出','Tab area  Arrows select  Enter act  ?help  qquit')
    p.fill(p.rows-2,1,1,p.cols-3,'header')
    p.put(p.rows-2,x,footer,'muted',width)
    if model.dialog or model.pending:
        _dialog(p,model)
    screen.refresh()
