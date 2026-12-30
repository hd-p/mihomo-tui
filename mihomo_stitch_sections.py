"""Terminal translations of Stitch's five non-home page compositions.

Each source component retains its position and identity. Narrow displays scroll
source cards instead of replacing the page with an unrelated action list.
Only existing model data is shown; these functions perform no I/O or mutation.
"""
import math

def _h():
    from mihomo_beginner_view import (ViewportPainter, label, short, size, cell_width,
                                     _window, _setting_value, _updated_at,
                                     subscription_summary, _number)
    return ViewportPainter,label,short,size,cell_width,_window,_setting_value,_updated_at,subscription_summary,_number


def _button(p,model,y,x,text,action,width=None,danger=False,focus_allowed=True):
    _,_,short,_,cw,*_= _h()
    tools=model.toolbar()
    index=getattr(model,'tool_cursor',0)%max(1,len(tools))
    focused=focus_allowed and model.focus==1 and tools and tools[index]['id']==action
    if danger or action in {'nodes.test_all','profiles.update_all','profiles.add','backup.create'}:
        p.button(y,x,text,bool(focused),danger,width)
    else:
        w=width if width is not None else cw(text)+2
        p.fill(y,x,1,w,'raised')
        p.put(y,x,('>' if focused else ' ')+short(text,max(0,w-2),p.ascii),'primary_surface' if focused else 'raised',w,True)


def _badge(p,y,x,text,width=None):
    p.put(y,x,' '+text+' ','success_badge',width,True)


def _title(p,model,width,title,status,button,action,x=0):
    _,_,short,_,cw,*_= _h()
    p.put(0,x,title,'base',max(8,width//3),True)
    status_x=x+min(width//3,cw(title)+3)
    if width>=65 and status:
        _badge(p,0,status_x,short(status,max(8,width//3-4)))
    if button:
        bw=min(cw(button)+4,max(14,width//3))
        _button(p,model,0,x+max(cw(title)+2,width-bw),button,action,bw,action in {'settings.reset','stats.clear'})


def _scroll(model,page,height,total,target=None):
    limit=max(0,total-height)
    offset=max(0,min(model.offsets[page],limit))
    if target is not None:
        top,bottom=target
        if top<offset:offset=top
        elif bottom>offset+height:offset=max(top,bottom-height)
    offset=max(0,min(offset,limit));model.offsets[page]=offset
    return offset


def _tool(model):
    tools=model.toolbar()
    return tools[getattr(model,'tool_cursor',0)%len(tools)]['id'] if tools and model.focus==1 else None


def draw_page(p,model,y,x,height,width,compact=False):
    if height<=0 or width<=0:return
    funcs={1:draw_nodes,2:draw_profiles,3:draw_traffic,4:draw_settings,5:draw_logs}
    funcs[model.page](p,model,y,x,height,width,compact)


def draw_nodes(base,model,y,x,height,width,compact=False):
    VP,label,short,size,cw,window,*_= _h()
    p=VP(base,y,height)
    if height<7:
        group=model.current_group();node=model.focused_node()
        if height>=3:p.put(0,x,model.tr('节点选择','Nodes'),'base',width,True)
        if height>=5:
            _button(p,model,1,x,model.tr('[/] 搜索节点','[/] Search nodes'),'search',width)
        if height>=4:
            row=2 if height>=5 else 1
            p.put(row,x,'['+label(group.get('name') or model.tr('没有策略组','No group'))+']','muted',width)
        if height>=6:p.put(3,x,model.tr('当前光标节点 · Enter按下方说明操作','Focused node · Enter follows the hint'),'muted',width)
        manual=group.get('manual',False)
        hint=model.tr('Enter选择此节点 · T测速','Enter selects this node · T tests') if manual else model.tr('此组自动选择，不能手动切换','Automatic group; cannot switch manually')
        if model.focus==1:
            tools=model.toolbar();tool=tools[getattr(model,'tool_cursor',0)%len(tools)] if tools else {}
            hint=model.tr('Enter执行: ','Enter action: ')+tool.get('name','')
        elif model.focus==2:hint=model.tr('Enter返回节点内容','Enter returns to node content')
        if node:
            title=label(node.get('name',''))
            if height==1:
                title=(model.tr('[Enter]选择 ','[Enter] select ') if manual and model.focus==0 else '')+title
            elif width>=45 and node.get('type'):title+='  ['+label(node['type'])+']'
            p.row(max(0,height-2),x,width,title,model.focus==0)
        else:p.put(max(0,height-2),x,model.tr('没有匹配节点','No matching nodes'),'muted',width)
        if height>=2:p.put(height-1,x,hint if node else model.tr('[/]搜索 · [G]切换策略组','[/]Search · [G]Choose group'),'muted',width)
        return
    # The child viewport keeps horizontal coordinates from the outer screen.
    _title(p,model,width,model.tr('节点选择','Nodes'),model.tr('当前使用 ','In use ')+label(model.current_group().get('now') or model.data.get('selected')),
           '[T] '+model.tr('一键测速','Test all'),'nodes.test_all',x)
    _button(p,model,1,x,model.tr('[/] 搜索地区或节点名: ','[/] Search nodes: ')+label(model.searches[1] or model.tr('输入关键词…','Type keywords…')),'search',max(10,width//2))
    sorts=[('subscription','默认','Default'),('delay','延迟 ↑','Latency'),('name','名称','Name')]
    s=' '.join(('['+model.tr(zh,en)+']' if model.sort==key else model.tr(zh,en)) for key,zh,en in sorts)
    _button(p,model,1,x+max(10,width//2),model.tr('排列 ','Sort ')+s,'nodes.sort',width-max(10,width//2))
    groups=model.data.get('groups') or []
    g='  '.join(('['+label(row.get('name'))+']' if row.get('name')==model.group else label(row.get('name'))) for row in groups)
    _button(p,model,2,x,g or model.tr('没有策略组','No groups'),'nodes.group',width)
    top=4;table_height=max(0,height-top)
    row_height=3 if width>=90 and table_height>=6 else 1
    framed=row_height==3
    legend=model.tr('▶ 蓝框: 光标选中    ┃ 绿条: 正在使用','Blue frame: focus    Green bar: in use') if framed else model.tr('▶ 蓝字: 光标选中    ● 绿标: 正在使用','Blue arrow: focus    Green badge: in use')
    if width<65:legend=model.tr('▶ 光标选中   ● 正在使用','▶ Focus   ● In use')
    p.put(3,x,legend,'muted',width)
    rows=model.nodes();manual=model.current_group().get('manual',False)
    if table_height<4:
        if rows:
            p.row(top,x,width,label(model.focused_node().get('name')),model.focus==0)
            if table_height>=2:p.put(top+1,x,model.tr('[Enter]切换此节点 · T测速','[Enter]Use this node · T test') if manual else model.tr('此组自动选择，不能手动切换','Automatic group; cannot switch manually'),'muted',width)
        return
    p.box(top,x,table_height,width,model.tr('节点列表','Node list'))
    outer_ix,outer_iw=x+1,max(0,width-2)
    ix,iw=outer_ix+(2 if framed else 0),outer_iw-(3 if framed else 0)
    delay_w,status_w,action_w=(9,8,12) if iw>=45 else (8,6,10)
    desc_width=iw//4 if iw>=108 else 0
    tail=delay_w+status_w+action_w+3+desc_width+(1 if desc_width else 0)
    name_width=max(8,iw-tail)
    caption=model.tr('节点名称 / 协议','Node / protocol')
    p.put(top+1,ix+1,caption,'muted_surface',name_width)
    desc_x=ix+name_width
    if desc_width:p.put(top+1,desc_x,model.tr('说明 / 来源','Notes / provider'),'muted_surface',desc_width)
    delay_x=desc_x+desc_width+(1 if desc_width else 0)
    p.put(top+1,delay_x,model.tr('延迟','Delay'),'muted_surface',delay_w)
    p.put(top+1,delay_x+delay_w,model.tr('可用状态','Health') if status_w>=8 else model.tr('状态','State'),'muted_surface',status_w)
    p.put(top+1,ix+iw-action_w,model.tr('当前状态','Current'),'muted_surface',action_w)
    capacity=max(0,(table_height-3)//row_height);start=window(model,1,len(rows),capacity)
    current=model.current_group().get('now') or model.data.get('selected')
    cursor=max(0,min(model.cursors[1],max(0,len(rows)-1)))
    if not rows:
        p.put(top+2,ix+1,model.tr('没有匹配节点，调整搜索或策略组','No matches; adjust search/group'),'muted_surface',iw-2)
    for n,row in enumerate(rows[start:start+capacity]):
        index=start+n;block_y=top+2+n*row_height;ry=block_y+(1 if framed else 0);focused=model.focus==0 and cursor==index
        active=row.get('name')==current
        if framed:
            if focused:p.box(block_y,outer_ix+1,3,outer_iw-1,'',True)
            else:p.fill(block_y,outer_ix+1,3,outer_iw-1,'surface_low' if active else 'surface')
            if active:
                for line in range(3):p.put(block_y+line,outer_ix,'|' if base.ascii else '┃','active',1,True)
        if focused:p.fill(ry,ix,1,iw,'raised')
        lead='▶ ' if focused else '● ' if active else '  '
        proto=label(row.get('type',''))
        title=short(row.get('name',''),max(0,name_width-cw(proto)-5),base.ascii)+'  ['+proto+']' if name_width>=18 else short(row.get('name',''),name_width-2,base.ascii)
        p.put(ry,ix,lead+title,'primary_surface' if focused else 'active' if row.get('name')==current else 'surface',name_width,focused)
        failed=row.get('status') in {'failed','unavailable','timeout','error'}
        delay=model.tr('失败','Failed') if failed else '%d ms'%_h()[-1](row['delay']) if row.get('delay') is not None else model.tr('待测','Untested')
        if desc_width:
            description=row.get('description') or (model.tr('资源: ','Provider: ')+label(row['provider']) if row.get('provider') else model.tr('未提供说明','No description supplied'))
            p.put(ry,desc_x,description,'muted_surface',desc_width)
        p.put(ry,delay_x,delay,'error' if failed else 'active' if row.get('status')=='available' else 'muted_surface',delay_w)
        state=model.tr('可用','OK') if row.get('status')=='available' else model.tr('待测','Wait') if not failed else model.tr('失败','Fail')
        p.put(ry,delay_x+delay_w,state,'active' if row.get('status')=='available' else 'muted_surface',status_w)
        if row.get('name')==current:_badge(p,ry,ix+iw-action_w,model.tr('正在使用','In use'),action_w)
        elif focused:p.put(ry,ix+iw-action_w,model.tr('[Enter]切换','Enter use') if manual else model.tr('自动选择','Auto'),'primary_surface',action_w,True)


def draw_profiles(base,model,y,x,height,width,compact=False):
    VP,label,short,size,cw,window,value,updated,subsummary,num=_h()
    rows=model.profiles();import_height=5 if width>=76 else 4
    # Quota/update status are source-card content even at the ordinary80-column
    # width; the virtual canvas scrolls instead of silently dropping that row.
    card_height=5
    import_y=2;saved_y=import_y+import_height+1;first=saved_y+1
    total=first+max(1,len(rows))*card_height
    focused=min(model.cursors[2],max(0,len(rows)-1));tool=_tool(model)
    target=(first+focused*card_height,first+(focused+1)*card_height) if model.focus==0 and rows else (import_y,import_y+import_height) if tool=='profiles.add' else (0,1) if tool=='profiles.update_all' else None
    if height<5 and model.focus==0 and rows:
        name_y=first+focused*card_height+1
        target=(name_y,name_y+min(3,height))
    offset=_scroll(model,2,height,total,target)
    p=VP(base,y,height,offset)
    _title(p,model,width,model.tr('订阅管理','Subscriptions'),model.tr('%d 个订阅','%d profiles')%len(rows),'[R] '+model.tr('更新全部订阅','Update all'),'profiles.update_all',x)
    p.box(import_y,x,import_height,width,model.tr('导入新订阅','Import subscription'))
    p.put(import_y+1,x+2,model.tr('订阅链接: [A] 粘贴链接…','URL: [A] Paste a link…'),'muted_surface',max(8,width*2//3-4))
    if import_height>=5:
        p.put(import_y+2,x+2,model.tr('显示名称: 添加时填写','Name: enter when adding'),'muted_surface',max(8,width*2//3-4))
    bw=min(20,max(12,width//3))
    _button(p,model,import_y+1,x+width-bw-2,'[A] '+model.tr('加载节点','Load nodes'),'profiles.add',bw)
    p.put(import_y+import_height-2,x+2,model.tr('填写名称和链接，校验后保存；不会自动切换','Enter name and URL; validate/save, then activate separately'),'muted_surface',width-4)
    p.put(saved_y,x,model.tr('已保存的订阅 (%d)','Saved subscriptions (%d)')%len(rows),'base',width//2,True)
    if width>=76:p.put(saved_y,x+width//2,model.tr('↑↓ 选择  Enter 切换  U 更新  D 删除','Select / Enter use / U update / D delete'),'muted',width-width//2)
    if not rows:
        p.put(first,x+2,model.tr('还没有订阅，选择 [A] 加载节点','No profiles yet; choose [A] Load nodes'),'muted',width-4);return
    for index,row in enumerate(rows):
        by=first+index*card_height;chosen=model.focus==0 and index==focused
        p.box(by,x,card_height,width,'',chosen)
        name=short(row.get('name',''),max(8,width-26),base.ascii)
        p.put(by+1,x+2,('▶ ' if chosen else '● ' if row.get('active') else '  ')+name,'primary_surface' if chosen else 'active' if row.get('active') else 'surface',max(8,width-24),True)
        if row.get('active'):_badge(p,by+1,x+width-16,model.tr('正在使用','In use'),14)
        elif chosen:p.put(by+1,x+width-20,model.tr('[Enter]切换使用','[Enter] Activate'),'primary_surface',18,True)
        count=model.tr('节点由资源提供','Provider nodes') if row.get('node_count')==0 and num(row.get('provider_count'))>0 else model.tr('%s 节点','%s nodes')%row.get('node_count','—')
        p.put(by+2,x+2,count,'muted_surface',max(8,width-32))
        _button(p,model,by+2,x+width-30,'[U] '+model.tr('更新','Update'),'profiles.update',13,focus_allowed=index==focused)
        p.put(by+2,x+width-16,'[D] '+model.tr('删除','Delete'),'error',14)
        if card_height>=5:
            info=row.get('subscription_info');err=row.get('last_error')
            summary=label(err) if err else subsummary(info,model.tr) if info else model.tr('套餐信息未提供','Plan details not supplied')
            when=updated(model,row.get('updated_at'))
            p.put(by+3,x+2,summary+'  '+model.tr('更新 ','Updated ')+when,'error' if err else 'muted_surface',width-4)


def _chart(p,model,y,x,height,width,timeline):
    _,label,short,size,cw,*_= _h()
    num=_h()[-1]
    if height<2 or width<4:return
    p.put(y,x,model.tr('流量趋势','Traffic trend'),'muted_surface',width)
    chart_h=max(1,height-2);chart_w=max(1,width-2)
    rows=timeline or []
    numbers=[max(0,num(r.get('total')) if r.get('total') is not None else num(r.get('upload'))+num(r.get('download'))) for r in rows]
    ceiling=max(numbers or [0])
    p.put(y,x+max(0,width-cw(size(ceiling))),size(ceiling),'muted_surface',width)
    for k in range(chart_h):p.put(y+1+k,x,'─'*width,'border',width)
    if not rows:
        p.put(y+1,x+2,model.tr('等待流量采样…','Waiting for traffic samples…'),'muted_surface',width-4);return
    count=min(len(rows),max(1,chart_w//2));spacing=max(1,chart_w//max(1,count))
    for index in range(count):
        sample=rows[index*len(rows)//count];value=max(0,num(sample.get('total')) if sample.get('total') is not None else num(sample.get('upload'))+num(sample.get('download')))
        bars=round(value/max(1,ceiling)*chart_h)
        for h in range(bars):p.put(y+chart_h-h,x+1+index*spacing,'█','active',1)
    first=label(rows[0].get('label') or rows[0].get('time') or '')
    last=label(rows[-1].get('label') or rows[-1].get('time') or '')
    p.put(y+height-1,x,short(first,width//2,False),'muted_surface',width//2)
    p.put(y+height-1,x+width//2,short(last,width-width//2,False),'muted_surface',width-width//2)


def draw_traffic(base,model,y,x,height,width,compact=False):
    VP,label,short,size,cw,window,value,updated,subsummary,num=_h()
    stats=model.data.get('stats') or {};side_by_side=width>=90
    hero_height=9 if height>=22 else 7
    rank_height=max(5,min(11,height-hero_height-3))
    rank_top=hero_height+3
    rank_kinds=[('app','应用','Applications'),('domain','域名','Domains'),('node','节点','Nodes')]
    total=rank_top+rank_height if side_by_side else rank_top+3*(rank_height+1)-1
    selected_kind=next((i for i,(key,*_) in enumerate(rank_kinds) if key==model.rank),0)
    target=(rank_top,rank_top+rank_height) if side_by_side else (rank_top+selected_kind*(rank_height+1),rank_top+selected_kind*(rank_height+1)+rank_height)
    if model.focus!=0:target=(0,2) if _tool(model) in {'traffic.period','traffic.date','stats.clear','traffic.export'} else target
    p=VP(base,y,height,_scroll(model,3,height,total,target))
    status=model.tr('后台持续记录','Recorded in background') if stats.get('status')=='collecting' else ''
    _title(p,model,width,model.tr('流量统计','Traffic statistics'),status,'[C] '+model.tr('清空统计','Clear history'),'stats.clear',x)
    if not status and width>=65:
        p.put(0,x+width//3,model.tr('采样状态未提供','Sampling status unavailable'),'muted',width//3)
    periods='  '.join(('['+model.tr(zh,en)+']' if key==model.period else model.tr(zh,en)) for key,zh,en in [('day','日','Day'),('week','周','Week'),('month','月','Month')])
    _button(p,model,1,x,periods,'traffic.period',width//2)
    _button(p,model,1,x+max(0,width-18),'[E] '+model.tr('导出','Export'),'traffic.export',18)
    p.box(2,x,hero_height,width,model.tr('周期流量详情与趋势图','Period usage and trend'))
    left=max(20,(width-4)//3);right_x=x+left+2;right_width=max(0,width-left-4)
    heading={'day':('今天','Today'),'week':('本周','This week'),'month':('本月','This month')}.get(model.period,('今天','Today'))
    date=label(stats.get('date') or stats.get('range_start') or model.date or '')[:10]
    p.put(3,x+2,model.tr(*heading)+'  '+date,'surface',left-2,True)
    p.put(4,x+2,size(stats.get('total')),'primary_surface',left-2,True)
    p.put(5,x+2,'↓ '+size(stats.get('download'))+'  ↑ '+size(stats.get('upload')),'muted_surface',left-2)
    paths=stats.get('paths') or {};total_bytes=num(stats.get('total'))
    pct='%.0f%%'%(num(paths.get('proxy'))/total_bytes*100) if total_bytes>0 else '—'
    if hero_height>=7:p.put(6,x+2,model.tr('代理占比 ','Proxy share ')+pct,'active',left-2)
    if hero_height>=8:p.put(7,x+2,model.tr('代理 ','Proxy ')+size(paths.get('proxy')),'muted_surface',left-2)
    if hero_height>=9:p.put(8,x+2,model.tr('直连 ','Direct ')+size(paths.get('direct')),'muted_surface',left-2)
    if hero_height<8:p.put(hero_height,x+2,model.tr('代理/直连 ','Proxy/direct ')+size(paths.get('proxy'))+'/'+size(paths.get('direct')),'muted_surface',left-2)
    _chart(p,model,3,right_x,max(2,hero_height-2),right_width,stats.get('timeline') or [])
    coverage=stats.get('coverage')
    try:
        percent=float(coverage) if not isinstance(coverage,bool) else float('nan')
        coverage_text=model.tr('覆盖率 %.1f%%','Coverage %.1f%%')%percent if math.isfinite(percent) else model.tr('覆盖率未提供','Coverage unavailable')
    except (TypeError,ValueError,OverflowError):coverage_text=model.tr('覆盖率未提供','Coverage unavailable')
    gaps=stats.get('gaps')
    gaps_text=model.tr('中断 %d 次','%d collection gaps')%len(gaps) if isinstance(gaps,list) else model.tr('中断信息未提供','Gap information unavailable')
    unclassified=paths.get('unclassified')
    unknown_text=model.tr('未分类 ','Unclassified ')+size(unclassified) if unclassified is not None else model.tr('未分类未提供','Unclassified unavailable')
    note=' · '.join((coverage_text,gaps_text,unknown_text))
    if cw(note)>width and width<48:
        coverage_short='%.1f%%'%percent if coverage is not None and 'percent' in locals() and math.isfinite(percent) else '—'
        gap_short=str(len(gaps)) if isinstance(gaps,list) else '—'
        note=model.tr('覆盖 %s  中断 %s  未分类 %s','Coverage %s  Gaps %s  Unknown %s')%(coverage_short,gap_short,size(unclassified))
    p.put(hero_height+2,x,note,'warning' if isinstance(gaps,list) and gaps else 'muted',width)
    by_kind=stats.get('rankings_by') or {}
    for index,(kind,zh,en) in enumerate(rank_kinds):
        bw=(width-4)//3 if side_by_side else width
        bx=x+index*(bw+2) if side_by_side else x
        if side_by_side and index==2:bw=width-2*(bw+2)
        by=rank_top if side_by_side else rank_top+index*(rank_height+1)
        selected=kind==model.rank
        p.box(by,bx,rank_height,bw,model.tr(zh,en),selected and model.focus==0)
        rows=model.rankings() if selected else list(by_kind.get(kind) or [])
        capacity=max(0,rank_height-3)
        start=0;cursor=0
        if selected:
            cursor=max(0,min(model.cursors[3],max(0,len(rows)-1)))
            start=max(0,min(cursor-capacity+1,max(0,len(rows)-capacity)))
        p.put(by+1,bx+2,model.tr('共 %d 项 · 框内滚动','%d items · scroll within')%len(rows),'muted_surface',bw-4)
        if not rows:p.put(by+2,bx+2,model.tr('尚无采样记录','No sampled records'),'muted_surface',bw-4)
        for n,row in enumerate(rows[start:start+capacity]):
            ry=by+2+n;focused=selected and model.focus==0 and cursor==start+n
            suffix=size(row.get('total'));nw=max(0,bw-cw(suffix)-6)
            if focused:p.fill(ry,bx+1,1,bw-2,'raised')
            p.put(ry,bx+2,('▶ ' if focused else '  ')+short(row.get('name',''),nw,base.ascii),'primary_surface' if focused else 'surface',nw+2,focused)
            p.put(ry,bx+bw-cw(suffix)-2,suffix,'surface',cw(suffix))


def draw_settings(base,model,y,x,height,width,compact=False):
    VP,label,short,size,cw,window,value,updated,subsummary,num=_h()
    rows=list(model.setting_rows());indices={row[0]:i for i,row in enumerate(rows)}
    basic=[k for k in ['theme','language','mixed_port','test_timeout_ms','core_autostart'] if k in indices]
    stats_keys=[k for k in ['stats_sample_seconds','stats_minute_days','stats_daily_days','stats_timezone'] if k in indices]
    advanced=[row[0] for row in rows if row[0] not in set(basic+stats_keys)]
    basic_h=len(basic)+3;lower_y=basic_h+3;lower_h=max(7,len(stats_keys)+3)
    side=width>=72;adv_y=lower_y+lower_h+1 if side else lower_y+2*(lower_h+1)
    total=adv_y+len(advanced)+3 if advanced else adv_y
    positions={k:3+i for i,k in enumerate(basic)}
    positions.update({k:lower_y+2+i for i,k in enumerate(stats_keys)})
    positions.update({k:adv_y+1+i for i,k in enumerate(advanced)})
    focused=max(0,min(model.cursors[4],max(0,len(rows)-1)));key=rows[focused][0] if rows else ''
    target=(positions[key]-1,positions[key]+2) if key in positions and model.focus==0 else None
    tool=_tool(model)
    if tool in {'backup.create','backup.restore'}:target=(lower_y if side else lower_y+lower_h+1,lower_y+lower_h if side else lower_y+2*lower_h+1)
    elif tool=='settings.reset':target=(0,1)
    p=VP(base,y,height,_scroll(model,4,height,total,target))
    _title(p,model,width,model.tr('设置','Settings'),model.tr('修改后立即生效','Changes apply immediately'),'[R] '+model.tr('恢复默认','Defaults'),'settings.reset',x)
    p.box(2,x,basic_h,width,model.tr('基础设置','Basic settings'))
    options={'theme':[('dark','深色','Dark'),('light','浅色','Light'),('auto','跟随系统','Terminal')],
             'language':[('zh','简体中文','Chinese'),('en','English','English')]}
    for i,k in enumerate(basic):
        ry=3+i;row=rows[indices[k]];chosen=model.focus==0 and focused==indices[k]
        if chosen:p.fill(ry,x+1,1,width-2,'raised')
        text=model.tr(row[1],row[2]);p.put(ry,x+2,('▶ ' if chosen else '  ')+text,'primary_surface' if chosen else 'surface',max(10,width//2-2),chosen)
        display=value(model,k)
        if k in options:
            chosen_value=model.data.get('settings',{}).get(k)
            display='  '.join(('['+model.tr(zh,en)+']' if option==chosen_value else model.tr(zh,en)) for option,zh,en in options[k])
        p.put(ry,x+width//2,display,'primary_surface',width-width//2-2,chosen)
    stats_w=(width-2)//2 if side else width;backup_x=x+stats_w+2 if side else x;backup_y=lower_y if side else lower_y+lower_h+1
    backup_w=width-stats_w-2 if side else width
    p.box(lower_y,x,lower_h,stats_w,model.tr('统计','Statistics'))
    _button(p,model,lower_y+1,x+2,'[C] '+model.tr('清理历史','Clear history'),'stats.clear',stats_w-4,True)
    for i,k in enumerate(stats_keys):
        ry=lower_y+2+i;row=rows[indices[k]];chosen=model.focus==0 and focused==indices[k]
        if chosen:p.fill(ry,x+1,1,stats_w-2,'raised')
        text={'stats_sample_seconds':model.tr('采样间隔','Sample interval'),'stats_minute_days':model.tr('保留期限','Retention'),'stats_daily_days':model.tr('每日汇总','Daily totals'),'stats_timezone':model.tr('统计时区','Timezone')}[k]
        p.put(ry,x+2,('▶ ' if chosen else '  ')+text,'primary_surface' if chosen else 'surface',max(8,stats_w//2-2),chosen)
        display=value(model,k)
        choices={'stats_sample_seconds':(5,10,30),'stats_minute_days':(30,90,365)}
        if k in choices and stats_w>=48:
            current=model.data.get('settings',{}).get(k)
            vals=list(choices[k]);vals.insert(0,current) if current not in vals and current is not None else None
            display=' '.join(('['+str(v)+']' if v==current else str(v)) for v in vals)+(' 秒' if k=='stats_sample_seconds' else ' 天')
        p.put(ry,x+stats_w//2,display,'primary_surface',stats_w-stats_w//2-2,chosen)
    p.box(backup_y,backup_x,lower_h,backup_w,model.tr('备份','Backup'))
    _button(p,model,backup_y+1,backup_x+2,'[B] '+model.tr('创建本地备份','Create local backup'),'backup.create',backup_w-4)
    p.put(backup_y+2,backup_x+2,model.tr('保存到本机私有目录','Saved to a private local folder'),'muted_surface',backup_w-4)
    p.put(backup_y+3,backup_x+2,model.tr('选择恢复范围','Choose restore contents'),'surface',backup_w-4,True)
    choices=getattr(model,'restore_options',{})
    text='  '.join(('[x] ' if choices.get(key,key!='include_stats') else '[ ] ')+model.tr(zh,en) for key,zh,en in [('include_profiles','配置','Config'),('include_settings','设置','Settings'),('include_stats','统计','Stats')])
    p.put(backup_y+4,backup_x+2,text,'primary_surface',backup_w-4)
    _button(p,model,backup_y+5,backup_x+2,'[I] '+model.tr('从备份恢复所选内容','Restore selected contents'),'backup.restore',backup_w-4)
    if advanced:
        p.box(adv_y,x,len(advanced)+3,width,model.tr('高级设置','Advanced settings'))
        for i,k in enumerate(advanced):
            ry=adv_y+1+i;row=rows[indices[k]];chosen=model.focus==0 and focused==indices[k]
            p.row(ry,x+1,width-2,model.tr(row[1],row[2])+'  '+value(model,k),chosen)


def draw_logs(base,model,y,x,height,width,compact=False):
    VP,label,short,size,cw,window,*_= _h()
    p=VP(base,y,height)
    if getattr(model,'diagnostic_view','logs')!='logs':
        _title(p,model,width,model.tr('诊断工具','Diagnostics'),'', '[M] '+model.tr('工具','Tools'),'logs.more',x)
        rows=model.diagnostic_rows();capacity=max(0,height-2);start=window(model,5,len(rows),capacity)
        for n,row in enumerate(rows[start:start+capacity]):
            text=row.get('message') if isinstance(row,dict) else str(row)
            if text is None:text=' '.join(label(row.get(k,'')) for k in ('name','kind','status'))
            p.row(n+2,x,width,text,model.focus==0 and model.cursors[5]==start+n)
        return
    core=model.data.get('core') or {};api=model.data.get('api') or {}
    live=api.get('status')=='connected' and core.get('active') is True and not model.data.get('cached') and model.follow
    _title(p,model,width,model.tr('日志','Logs'),model.tr('跟随最新','Following latest') if live else '',
           '[E] '+model.tr('导出日志','Export logs'),'logs.export',x)
    if not live and width>=65:
        if not model.follow:state=model.tr('已暂停跟随','Following paused')
        elif core.get('active') is False or api.get('status')=='stopped':state=model.tr('核心已停止','Core stopped')
        elif model.data.get('cached') or api.get('status')=='stale':state=model.tr('显示缓存日志','Showing cached logs')
        elif api.get('status') in {'loading',None}:state=model.tr('读取日志状态…','Reading log status…')
        elif api.get('status') in {'unreachable','authentication'}:state=model.tr('核心接口异常','Core controller issue')
        else:state=model.tr('日志状态未确认','Log status unconfirmed')
        p.put(0,x+cw(model.tr('日志','Logs'))+3,state,'warning' if api.get('status') not in {'connected','loading',None} else 'muted',width//2)
    logs=(model.data.get('diagnostics') or {}).get('logs') or []
    counts=(model.data.get('diagnostics') or {}).get('log_counts') or {}
    if not counts:
        counts={'all':len(logs)}
        for row in logs:
            if isinstance(row,dict):
                key=str(row.get('level','')).lower();counts[key]=counts.get(key,0)+1
    filters=[]
    for key in ['all','error','warning','info','debug']:
        name=model.tr('全部','All') if key=='all' else key
        token=name+' '+str(counts.get(key,0));filters.append('['+token+']' if key==model.log_level else token)
    _button(p,model,1,x,'  '.join(filters),'logs.level',width)
    search=model.tr('[/] 搜索日志内容: ','[/] Search logs: ')+label(model.searches[5] or model.tr('输入关键词…','Type keywords…'))
    _button(p,model,2,x,search,'search',max(10,width-22))
    _button(p,model,2,x+max(10,width-22),'[P] '+model.tr('跟随最新' if model.follow else '继续跟随','Follow latest' if model.follow else 'Resume'),'logs.pause',min(22,width-10))
    top=3
    if not model.follow:
        p.fill(top,x,1,width,'raised');p.put(top,x,model.tr('已暂停跟随 · 收到 +%d 条新日志 · 阅读位置已锁定','Paused · +%d new logs · reading position locked')%getattr(model,'log_new',0),'warning',width,True);top+=1
    th=height-top
    if th<4:
        rows=model.diagnostic_rows();capacity=max(1,height-2);start=window(model,5,len(rows),capacity)
        cursor=max(0,min(model.cursors[5],max(0,len(rows)-1)))
        p.fill(0,x,height,width,'surface')
        first=1 if height>=3 else 0
        if first:p.put(0,x,model.tr('日志 · 当前光标内容','Logs · focused entry'),'base',width,True)
        if not rows:p.put(first,x,model.tr('没有匹配日志','No matching logs'),'muted_surface',width)
        for n,row in enumerate(rows[start:start+capacity]):
            level=str(row.get('level','')).lower();leveltext={'warning':'WARN','warn':'WARN'}.get(level,level.upper() or 'LOG')
            p.row(first+n,x,width,leveltext+' '+label(row.get('message','')),model.focus==0 and cursor==start+n)
        if height>=2:
            hint=model.tr('Enter查看详情 · /搜索 · P跟随','Enter details · /search · P follow')
            if model.focus==1:
                tools=model.toolbar();tool=tools[getattr(model,'tool_cursor',0)%len(tools)] if tools else {}
                hint=model.tr('Enter执行: ','Enter action: ')+tool.get('name','')
            elif model.focus==2:hint=model.tr('Enter返回日志内容','Enter returns to log content')
            p.put(height-1,x,hint,'muted_surface',width)
        return
    p.box(top,x,th,width,model.tr('日志列表','Log list'))
    ix,iw=x+1,width-2
    time_w=9;level_w=9;source_w=12 if iw>=75 else 8
    message_x=ix+time_w+level_w+source_w;message_w=max(0,iw-time_w-level_w-source_w)
    for px,pw,zh,en in [(ix,time_w,'时间','Time'),(ix+time_w,level_w,'日志等级','Level'),(ix+time_w+level_w,source_w,'来源','Source'),(message_x,message_w,'内容','Message')]:p.put(top+1,px,model.tr(zh,en),'muted_surface',pw,True)
    rows=model.diagnostic_rows();capacity=max(0,th-3);start=window(model,5,len(rows),capacity)
    cursor=max(0,min(model.cursors[5],max(0,len(rows)-1)))
    if not rows:p.put(top+2,ix+1,model.tr('没有匹配日志，调整等级或搜索条件','No matching logs; adjust level or search'),'muted_surface',iw-2)
    for n,row in enumerate(rows[start:start+capacity]):
        ry=top+2+n;chosen=model.focus==0 and cursor==start+n
        if chosen:p.fill(ry,ix,1,iw,'raised')
        rawtime=label(row.get('time',''));stamp=rawtime[11:19] if 'T' in rawtime else rawtime[-8:]
        level=str(row.get('level','')).lower();leveltext={'warning':'WARN','warn':'WARN'}.get(level,level.upper() or 'LOG')
        role='error' if level=='error' else 'warning' if level in {'warn','warning'} else 'muted_surface'
        p.put(ry,ix,stamp,'primary_surface' if chosen else 'muted_surface',time_w,chosen)
        p.put(ry,ix+time_w,leveltext,role,level_w)
        p.put(ry,ix+time_w+level_w,row.get('source') or row.get('src') or '—','primary_surface',source_w)
        p.put(ry,message_x,('▶ ' if chosen else '')+label(row.get('message','')),'primary_surface' if chosen else 'surface',message_w,chosen)
