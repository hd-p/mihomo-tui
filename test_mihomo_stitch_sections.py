"""Source layout fidelity and interactive row identity for Stitch's five pages."""
import unittest
from mihomo_beginner import BeginnerModel
from test_mihomo_six_page import Backend
from test_mihomo_beginner_view import Screen
import mihomo_beginner_view as view
from mihomo_stitch_sections import draw_page


class SectionTests(unittest.TestCase):
    def setUp(self):
        self.model=BeginnerModel(Backend())
        self.model.apply_snapshot(self.model.backend.snapshot())
    def tearDown(self): self.model.close()
    def draw(self,page,cols=120,rows=36,theme=None):
        self.model.page=page;screen=Screen(rows,cols)
        draw_page(view.Painter(screen,self.model,theme or view.init_theme({'color_mode':'none'})),self.model,4,2,rows-8,cols-5,cols<76)
        return screen
    def test_nodes_show_source_filter_controls_legend_and_table(self):
        s=self.draw(1)
        for text in ['节点选择','当前使用','搜索','默认','延迟','名称','光标选中','正在使用','节点名称 / 协议','可用状态','当前状态']:
            self.assertIn(text,s.text())
        self.assertTrue(any(t.startswith('┌') for _,_,t,_ in s.writes))
    def test_subscriptions_keep_import_panel_above_saved_cards(self):
        s=self.draw(2)
        ys={needle:min(y for y,_,t,_ in s.writes if needle in t) for needle in ['导入新订阅','已保存的订阅','常用订阅']}
        self.assertLess(ys['导入新订阅'],ys['已保存的订阅']);self.assertLess(ys['已保存的订阅'],ys['常用订阅'])
        for text in ['订阅链接','显示名称','加载节点']:self.assertIn(text,s.text())
    def test_traffic_uses_one_overview_above_three_equal_rank_cards(self):
        self.model.data['stats']['rankings_by']={'app':[{'name':'应用甲','total':1024}],'domain':[{'name':'域名乙','total':2048}],'node':[{'name':'节点丙','total':3072}]}
        s=self.draw(3)
        for text in ['周期流量','应用','域名','节点','代理','直连','趋势']:self.assertIn(text,s.text())
        heading=[(y,x) for y,x,t,_ in s.writes if any((' '+v+' ') in t for v in ['应用','域名','节点'])]
        self.assertEqual(len(set(y for y,_ in heading)),1)
        self.assertEqual(len(set(x for _,x in heading)),3)
    def test_settings_source_cards_are_grouped_in_order(self):
        s=self.draw(4)
        ys={v:min(y for y,_,t,_ in s.writes if v in t) for v in ['基础设置','统计','备份']}
        self.assertLess(ys['基础设置'],ys['统计']);self.assertEqual(ys['统计'],ys['备份'])
        for v in ['深色','浅色','跟随系统','简体中文','English','创建本地备份','选择恢复范围']:self.assertIn(v,s.text())
    def test_logs_have_count_filters_and_source_column(self):
        s=self.draw(5)
        for v in ['全部','error','warning','info','debug','搜索日志','跟随最新','时间','日志等级','来源','内容']:self.assertIn(v,s.text())
    def test_all_pages_and_long_text_stay_inside_body_bounds(self):
        self.model.data['nodes'][0]['name']='香港长名称'*60
        self.model.data['profiles'][0]['name']='订阅名称'*60
        self.model.data['diagnostics']['logs'][0]['message']='日志内容'*80
        for cols,rows in [(150,46),(120,36),(110,28),(80,24),(60,15),(40,10)]:
            for page in [1,2,3,4,5]:
                s=self.draw(page,cols,rows)
                for y,x,t,_ in s.writes:
                    self.assertGreaterEqual(y,4)
                    self.assertLess(y,rows-4)
    def test_traffic_filtered_selection_matches_rendered_details_row(self):
        self.model.rank='app';self.model.searches[3]='乙'
        r=[{'name':'应用甲','total':1024},{'name':'应用乙','total':2048}]
        self.model.data['stats'].update(rankings=r,rankings_by={'app':r,'domain':[],'node':[]})
        s=self.draw(3)
        self.assertIn(self.model.focused()['name'],s.text());self.assertNotIn('应用甲',s.text())
    def test_focused_lower_settings_row_scrolls_into_view(self):
        self.model.page=4;self.model.cursors[4]=7
        s=self.draw(4,60,15)
        self.assertIn('统计时区',s.text())
    def test_no_mock_quota_capabilities_or_backup_timestamp(self):
        s=self.draw(2)
        self.assertNotIn('200 GB',s.text());self.assertNotIn('2027',s.text())
        s=self.draw(1)
        self.assertNotIn('4K',s.text());self.assertNotIn('解锁',s.text())
        s=self.draw(4)
        self.assertNotIn('08:30',s.text());self.assertNotIn('永久',s.text())

    def test_update_button_focus_points_to_only_the_focused_subscription(self):
        self.model.data['profiles'].append({**self.model.data['profiles'][0],'id':'two','name':'第二订阅','active':False})
        self.model.cursors[2]=1;self.model.focus=1
        self.model.page=2
        self.model.tool_cursor=next(i for i,t in enumerate(self.model.toolbar()) if t['id']=='profiles.update')
        s=self.draw(2)
        focused=[t for _,_,t,_ in s.writes if t.startswith('>') and '[U]' in t]
        self.assertEqual(len(focused),1)

    def test_shrinking_rankings_keep_the_actual_focused_row_visibly_selected(self):
        self.model.cursors[3]=20
        rows=[{'name':'只剩甲','total':1024},{'name':'只剩乙','total':2048}]
        self.model.data['stats'].update(rankings=rows,rankings_by={'app':rows,'domain':[],'node':[]})
        s=self.draw(3)
        name=self.model.focused()['name']
        self.assertTrue(any('▶ '+name in t for _,_,t,_ in s.writes))

    def test_ordinary_80_column_subscription_keeps_quota_and_update_time(self):
        profile=self.model.data['profiles'][0]
        profile.update(updated_at='2026-12-27T07:55:25',subscription_info={'total':200*1024**3,'used':10*1024**3})
        s=self.draw(2,80,24)
        self.assertIn('10.0 GB / 200.0 GB',s.text())
        self.assertIn('更新 12-27 07:55',s.text())

    def test_traffic_note_preserves_coverage_gaps_and_unclassified_usage(self):
        self.model.data['stats']['gaps']=[{'start':'09:00','end':'09:05'}]
        s=self.draw(3)
        note=[(y,t) for y,_,t,_ in s.writes if '覆盖率' in t]
        self.assertEqual(len(note),1)
        self.assertIn('87.5%',note[0][1]);self.assertIn('中断 1 次',note[0][1]);self.assertIn('未分类 72 B',note[0][1])
        hero_bottom=max(y for y,_,t,_ in s.writes if t.startswith('└') and y<note[0][0])
        rank_top=min(y for y,_,t,_ in s.writes if ' 应用 ' in t)
        self.assertLess(hero_bottom,note[0][0]);self.assertLess(note[0][0],rank_top)

    def test_unknown_traffic_note_does_not_claim_zero_or_full_coverage(self):
        self.model.data['stats']={'status':'unavailable','rankings':[],'paths':{}}
        s=self.draw(3)
        self.assertIn('覆盖率未提供',s.text());self.assertIn('中断信息未提供',s.text());self.assertIn('未分类未提供',s.text())
        self.assertNotIn('覆盖率 100%',s.text());self.assertNotIn('未分类 0 B',s.text())

    def test_log_follow_badge_requires_connected_active_uncached_following_state(self):
        s=self.draw(5)
        self.assertNotIn('实时采集',s.text())
        self.assertTrue(any(y==4 and '跟随最新' in t for y,_,t,_ in s.writes))
        cases=[({'active':False},{'status':'stopped'},False,True,'核心已停止'),
               ({'active':True},{'status':'stale'},True,True,'显示缓存日志'),
               ({'active':True},{'status':'connected'},False,False,'已暂停跟随'),
               ({},{'status':'loading'},False,True,'读取日志状态')]
        for core,api,cached,follow,expected in cases:
            with self.subTest(expected=expected):
                self.model.data.update(core=core,api=api,cached=cached);self.model.follow=follow
                s=self.draw(5)
                self.assertNotIn('实时采集',s.text());self.assertIn(expected,s.text())
                self.assertFalse(any(y==4 and '跟随最新' in t for y,_,t,_ in s.writes))

    def test_tiny_nodes_keep_focused_row_and_selection_meaning_visible(self):
        self.model.page=1;self.model.cursors[1]=1
        s=self.draw(1,40,10)
        self.assertIn(view.label(self.model.focused_node()['name']),s.text())
        self.assertIn('Enter',s.text());self.assertIn('选择',s.text())
        self.assertTrue(any('美国02' in t and ('▶' in t or '>' in t) for _,_,t,_ in s.writes))

    def test_wide_nodes_have_complete_focus_frame_and_independent_active_bar(self):
        theme={**view.init_theme({'color_mode':'none'}),'primary':256,'active':512}
        self.model.cursors[1]=1
        s=self.draw(1,120,36,theme)
        focus_y=next(y for y,_,t,_ in s.writes if '▶ 美国02' in t)
        borders=[(y,x,t) for y,x,t,a in s.writes if a & 0xffff==256]
        self.assertIn((focus_y-1,4,'┌'+'─'*110+'┐'),borders)
        self.assertIn((focus_y+1,4,'└'+'─'*110+'┘'),borders)
        self.assertIn((focus_y,4,'│'),borders);self.assertIn((focus_y,115,'│'),borders)
        active_y=next(y for y,_,t,_ in s.writes if '● 香港01' in t)
        bars=[(y,x,t) for y,x,t,a in s.writes if t=='┃' and a & 0xffff==512]
        self.assertEqual(bars,[(active_y-1,3,'┃'),(active_y,3,'┃'),(active_y+1,3,'┃')])
        self.assertFalse(any(y==focus_y for y,_,_ in bars))
        self.model.cursors[1]=0
        s=self.draw(1,120,36,theme)
        focus_y=next(y for y,_,t,_ in s.writes if '▶ 香港01' in t)
        self.assertTrue(any(y==focus_y and x==3 and t=='┃' and a & 0xffff==512 for y,x,t,a in s.writes))
        self.assertTrue(any(y==focus_y and x==4 and t=='│' and a & 0xffff==256 for y,x,t,a in s.writes))

    def test_node_scroll_capacity_uses_actual_row_height_and_adapts_on_resize(self):
        names=['节点%02d'%i for i in range(10)]
        self.model.data['nodes']=[{'name':n,'type':'VLESS','status':'untested'} for n in names]
        self.model.data['groups'][0].update(all=names,now=names[0]);self.model.cursors[1]=9
        s=self.draw(1,120,24)
        self.assertEqual(self.model.offsets[1],7)
        self.assertIn('▶ 节点09',s.text());self.assertNotIn('节点06',s.text())
        focus_y=next(y for y,_,t,_ in s.writes if '▶ 节点09' in t)
        self.assertTrue(any(y==focus_y+1 and t.startswith('└') for y,_,t,_ in s.writes))
        s=self.draw(1,80,24)
        self.assertEqual(self.model.offsets[1],1)
        self.assertIn('▶ 节点09',s.text());self.assertNotIn('蓝框',s.text())
        self.assertIn('蓝字',s.text())
        s=self.draw(1,120,15)
        self.assertIn('节点09',s.text());self.assertIn('Enter',s.text())

    def test_40_by_10_subscription_keeps_the_focused_name_visible(self):
        self.model.data['profiles'].append({**self.model.data['profiles'][0],'id':'two','name':'第二订阅','active':False})
        self.model.page=2;self.model.cursors[2]=1
        s=Screen(10,40);view.draw(s,self.model)
        self.assertTrue(any('▶ 第二订阅' in t for _,_,t,_ in s.writes))
        self.assertIn('Enter',s.text());self.assertIn('更新',s.text())
        s=self.draw(2,40,10)
        self.assertTrue(any('▶ 第二订阅' in t for _,_,t,_ in s.writes))

    def test_40_by_10_logs_keep_the_focused_filtered_log_and_detail_hint_visible(self):
        self.model.data['diagnostics']['logs']=[{'time':'09:00','level':'warning','message':'旧日志'},
                                              {'time':'09:01','level':'error','message':'接口连接失败'}]
        self.model.page=5;self.model.log_level='error';self.model.cursors[5]=0
        for height in (10,13):
            with self.subTest(height=height):
                s=Screen(height,40);view.draw(s,self.model)
                self.assertTrue(any('接口连接失败' in t and ('>' in t or '▶' in t) for _,_,t,_ in s.writes))
                self.assertIn('ERROR',s.text());self.assertIn('Enter',s.text());self.assertIn('详情',s.text())
                self.assertNotIn('旧日志',s.text());self.assertEqual(self.model.offsets[5],0)

if __name__=='__main__':unittest.main()
