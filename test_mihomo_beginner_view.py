"""Terminal layout contracts for the Stitch beginner design (no network I/O)."""
import curses
import unittest

from mihomo_six_page import SixPageModel, cell_width, SETTING_ROWS
from mihomo_beginner import BeginnerModel
import mihomo_beginner_view as view


class Backend:
    def close(self): pass


class Model(BeginnerModel):
    def __init__(self):
        super().__init__(Backend())
        self.tool_cursor = 0
        self.advanced = False
        self.log_new = 2
        self.data.update(core={'active':True,'version':'v1.19.35','uptime':3600},
                         api={'status':'connected'}, mode='rule', selected='香港一号',
                         groups=[{'name':'常用策略','now':'香港一号','manual':True,'all':['香港一号','长名称代理节点二号']}],
                         nodes=[{'name':'香港一号','type':'Trojan','delay':45,'status':'available'},
                                {'name':'长名称代理节点二号','type':'VLESS','delay':75,'status':'failed'}],
                         profiles=[{'id':'one','name':'常用订阅','active':True,'node_count':24,'updated_at':'2026-12-27 08:00'}],
                         settings={'language':'zh','color_mode':'none','glyph_mode':'unicode'},
                         stats={'total':3072,'upload':1024,'download':2048,'coverage':67,
                                'paths':{'proxy':2048,'direct':512,'unclassified':512},
                                'rankings':[{'name':'应用甲','total':3072}],
                                'timeline':[{'label':'09:00','total':1024},{'label':'10:00','total':2048}]},
                         diagnostics={'logs':[{'time':'09:00','level':'warning','message':'连接失败，请重试'}]},
                         system_proxy={'enabled':False,'available':False}, tun={'enabled':False})
    def toolbar(self):
        return [{'id':'search','name':'搜索','key':'/'},{'id':'test','name':'测试全部','key':'T'}]


class Screen:
    def __init__(self, rows, cols): self.rows,self.cols,self.writes=rows,cols,[]
    def getmaxyx(self): return self.rows,self.cols
    def erase(self): self.writes=[]
    def bkgd(self,*args): pass
    def refresh(self): pass
    def addstr(self,y,x,text,attr=0):
        assert 0 <= y < self.rows, (y,self.rows,text)
        assert 0 <= x < self.cols, (x,self.cols,text)
        assert x+cell_width(text) < self.cols, (x,self.cols,text)
        self.writes.append((y,x,text,attr))
    def text(self): return '\n'.join(t for _,_,t,_ in self.writes)


class ViewTests(unittest.TestCase):
    def test_all_pages_clip_at_large_small_and_tiny_sizes(self):
        for cols,rows in [(160,45),(110,28),(80,24),(60,15),(40,10),(20,6),(4,3)]:
            for page in range(6):
                model=Model(); model.page=page
                model.data['nodes'][1]['name']='🇯🇵长名称'*60
                model.message='任务进度 '*60
                screen=Screen(rows,cols)
                view.draw(screen,model)
    def test_focus_and_active_node_are_separate_roles(self):
        model=Model(); model.page=1; model.cursors[1]=1
        screen=Screen(28,110)
        theme=view.init_theme({'color_mode':'none'})
        view.draw(screen,model,theme)
        self.assertTrue(any('正在使用' in t and a & curses.A_BOLD for _,_,t,a in screen.writes))
        self.assertTrue(any('▶ 长名称代理节点二号' in t for _,_,t,_ in screen.writes))
        self.assertIn('失败',screen.text())
    def test_home_scrolls_each_of_nine_source_actions_into_view(self):
        expected=['[Space]','系统代理','虚拟网卡','规则模式','全局模式','直连模式','一键测速','切换节点','流量详情']
        for cols,rows in [(110,28),(80,24),(60,15)]:
            model=Model()
            self.assertEqual(len(model.dashboard_rows()),len(expected))
            for index,text in enumerate(expected):
                model.cursors[0]=index;screen=Screen(rows,cols);view.draw(screen,model)
                self.assertIn(text,screen.text(),(cols,rows,index))
    def test_home_does_not_show_stale_delay_as_success(self):
        model=Model(); model.data['nodes'][0]['status']='failed'
        screen=Screen(28,110); view.draw(screen,model)
        self.assertIn('测试失败',screen.text())
        self.assertNotIn('45 ms',screen.text())

    def test_profile_metadata_does_not_overwrite_bottom_border(self):
        model=Model(); model.page=2
        model.data['profiles'][0]['subscription_info']={'total':1048576,'used':1024}
        screen=Screen(28,110); view.draw(screen,model)
        name_y=next(y for y,_,t,_ in screen.writes if t.startswith(('▶ 常用订阅','● 常用订阅')))
        metadata_y=next(y for y,_,t,_ in screen.writes if '更新 12-27' in t)
        bottom_y=min(y for y,_,t,_ in screen.writes if y>name_y and t.startswith('└'))
        self.assertGreater(metadata_y,name_y);self.assertLess(metadata_y,bottom_y)
        self.assertFalse(any('KB' in t or 'MB' in t for y,_,t,_ in screen.writes if y==bottom_y))

    def test_paused_logs_and_real_level_are_visible(self):
        model=Model(); model.page=5; model.follow=False
        screen=Screen(24,80); view.draw(screen,model)
        self.assertIn('暂停',screen.text()); self.assertIn('2',screen.text())
        self.assertIn('WARN',screen.text())
    def test_no_subscription_mock_quota_or_expiry(self):
        model=Model(); model.page=2
        screen=Screen(24,80); view.draw(screen,model)
        self.assertIn('常用订阅',screen.text()); self.assertNotIn('100 GB',screen.text())
    def test_form_scrolls_to_focused_field_and_masks_secrets(self):
        model=Model()
        fields=[model.field('field'+str(i),'字段'+str(i),'Field '+str(i)) for i in range(12)]
        fields[-1].update(sensitive=True)
        model.form('订阅信息','profile.add_url',fields)
        model.dialog.update(field=11,cursor=50)
        model.dialog['values']['field11']='secret-token-'*8
        screen=Screen(15,60); view.draw(screen,model)
        self.assertIn('字段11',screen.text()); self.assertNotIn('secret-token',screen.text())
    def test_all_dialog_types_clip_without_covering_footer(self):
        for kind in ['confirm','search','preview','menu']:
            for cols,rows in [(110,28),(60,15),(40,10)]:
                model=Model()
                model.dialog={'kind':kind,'title':'确认操作','text':'订阅地址'*100,'cursor':300,
                              'lines':['内容'*100]*40,'offset':8,
                              'items':[{'name':'项目'+str(i),'action':'test'} for i in range(20)],'index':19}
                screen=Screen(rows,cols); view.draw(screen,model)
    def test_subscription_provider_nodes_are_not_shown_as_zero(self):
        model=Model(); model.page=2
        model.data['profiles'][0].update(node_count=0,provider_count=1,
              providers=[{'kind':'proxy','type':'file'}],updated_at='2026-12-27T07:55:25')
        screen=Screen(24,80); view.draw(screen,model)
        self.assertIn('节点由资源提供',screen.text())
        self.assertNotIn('0 个节点',screen.text())
        self.assertIn('更新 12-27 07:55',screen.text())
        self.assertNotIn('T07:55',screen.text())

    def test_subscription_aware_timestamp_uses_selected_timezone(self):
        model=Model(); model.data['settings']['stats_timezone']='Asia/Shanghai'
        self.assertEqual(view._updated_at(model,'2026-12-27T07:55:25+00:00'),'12-27 15:55')
        self.assertEqual(view._updated_at(model,'2026-12-27T07:55:25'),'12-27 07:55')

    def test_selected_traffic_panel_matches_filtered_action_rows(self):
        model=Model(); model.page=3; model.rank='app'; model.searches[3]='应用乙'
        rows=[{'name':'应用甲','total':1024},{'name':'应用乙','total':2048}]
        model.data['stats']['rankings']=rows
        model.data['stats']['rankings_by']={'app':rows,'domain':[], 'node':[]}
        screen=Screen(28,110); view.draw(screen,model)
        self.assertIn(model.focused()['name'],screen.text())
        self.assertNotIn('应用甲',screen.text())
        selected=[t for _,_,t,_ in screen.writes if t.startswith('▶ ')]
        self.assertTrue(any(model.focused()['name'] in t for t in selected))

    def test_mixed_port_uses_backend_settings_authority(self):
        model=Model();model.data['settings']['mixed_port']=8088
        model.data['lan']={'port':7890}
        self.assertEqual(view._setting_value(model,'mixed_port'),'8088')
        model.data['settings']['mixed_port']=None
        self.assertEqual(view._setting_value(model,'mixed_port'),'未设置')

    def test_ascii_theme_uses_ascii_borders(self):
        model=Model(); model.data['settings']['glyph_mode']='ascii'
        screen=Screen(28,110); view.draw(screen,model)
        self.assertNotIn('┌',screen.text()); self.assertNotIn('│',screen.text())
    def test_low_color_terminals_have_monochrome_fallback(self):
        class Terminal:
            COLORS=2; COLOR_PAIRS=2
            def has_colors(self): return True
            def start_color(self): pass
        theme=view.init_theme({},Terminal())
        self.assertTrue(theme['focus'] & curses.A_REVERSE)
        self.assertTrue(theme['active'] & curses.A_BOLD)


if __name__=='__main__': unittest.main()
