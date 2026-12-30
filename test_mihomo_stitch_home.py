"""Source-of-truth structural and interaction checks for the selected Stitch Home."""
import time
import unittest
from mihomo_beginner import BeginnerModel
from test_mihomo_six_page import Backend
from test_mihomo_beginner_view import Screen
import mihomo_beginner_view as view

class StitchHomeTests(unittest.TestCase):
 def setUp(self):
  self.model=BeginnerModel(Backend());self.model.apply_snapshot(self.model.backend.snapshot())
 def tearDown(self):self.model.close()
 def locate(self,screen,text):
  return next((y,x) for y,x,t,_ in screen.writes if text in t)
 def settle(self):
  end=time.monotonic()+3
  while self.model.busy and time.monotonic()<end:time.sleep(.005);self.model.drain()
  self.assertFalse(self.model.busy)
 def test_source_columns_keep_power_and_modes_left_node_and_traffic_right(self):
  s=Screen(36,120);view.draw(s,self.model)
  power=self.locate(s,'代理总开关');mode=self.locate(s,'网络模式');node=self.locate(s,'当前使用节点');traffic=self.locate(s,'实时上传与下载')
  self.assertEqual(power[1],mode[1]);self.assertEqual(node[1],traffic[1]);self.assertGreater(node[1],power[1]);self.assertGreater(mode[0],power[0]);self.assertGreater(traffic[0],node[0]);self.assertEqual(power[0],node[0])
 def test_mode_choices_are_three_vertical_actions_not_a_popup_required(self):
  rows=self.model.dashboard_rows();actions=[x['action'] for x in rows]
  for mode in ['rule','global','direct']:self.assertIn('mode.'+mode,actions)
  s=Screen(36,120);view.draw(s,self.model)
  positions=[self.locate(s,name) for name in ['规则模式','全局模式','直连模式']]
  self.assertEqual(len({x for _,x in positions}),1);self.assertEqual(len({y for y,_ in positions}),3)
  self.model.cursors[0]=actions.index('mode.global');self.model.handle_key('ENTER');self.settle()
  self.assertIsNone(self.model.dialog);self.assertEqual(self.model.backend.calls[0][:2],('mode.set',{'mode':'global'}))
 def test_source_actions_live_in_card_footers(self):
  s=Screen(36,120);view.draw(s,self.model)
  stop=self.locate(s,'[Space] 停止代理');test=self.locate(s,'[T] 一键测速');choose=self.locate(s,'[2] 切换节点')
  power=self.locate(s,'代理总开关');node=self.locate(s,'当前使用节点')
  self.assertGreater(stop[0],power[0]);self.assertGreater(test[0],node[0]);self.assertGreater(choose[0],node[0]);self.assertEqual(test[0],choose[0])
 def test_header_has_subscription_context_and_source_badge(self):
  s=Screen(36,120);view.draw(s,self.model)
  self.assertIn('当前订阅',s.text());self.assertIn('代理运行中',s.text());self.assertIn('新手向导版',s.text())
 def test_narrow_screen_stacks_source_cards_and_scrolls_current_action(self):
  self.model.cursors[0]=0;s=Screen(24,80);view.draw(s,self.model);self.assertIn('代理总开关',s.text());self.assertIn('网络模式',s.text())
  self.model.cursors[0]=len(self.model.dashboard_rows())-1;s=Screen(15,60);view.draw(s,self.model);self.assertIn('实时上传与下载',s.text());self.assertIn('流量详情',s.text());self.assertGreater(self.model.offsets[0],0)
 def test_source_chart_and_copy_use_real_data(self):
  self.model.data['realtime']={'upload':1024,'download':2048,'trend':[{'upload':256,'download':512},{'upload':1024,'download':2048}]}
  s=Screen(36,120);view.draw(s,self.model)
  for text in ['实时下载','实时上传','今日已用流量','近期速率趋势']:self.assertIn(text,s.text())
  self.assertNotIn('4K 视频',s.text());self.assertNotIn('国内网站直连',s.text());self.assertNotIn('200 GB',s.text())
 def test_source_viewport_uses_full_width(self):
  l=view.layout_for(70,200);self.assertEqual(l.x,2);self.assertEqual(l.width,195)
 def test_home_counts_ignore_nodes_page_search(self):
  self.model.searches[1]='no-match';s=Screen(36,120);view.draw(s,self.model)
  self.assertIn('1 / 2',s.text())
 def test_mode_descriptions_survive_large_and_compact_cards(self):
  for cols,rows in [(120,36),(110,28)]:
   s=Screen(rows,cols);view.draw(s,self.model)
   for text in ['按配置中的规则处理流量','所有请求使用全局策略组','直接连接，不经过代理节点']:self.assertIn(text,s.text())
 def test_every_toolbar_action_has_a_visible_operation_label(self):
  for page in range(6):
   self.model.page=page;self.model.focus=1
   for index,tool in enumerate(self.model.toolbar()):
    self.model.tool_cursor=index;s=Screen(36,120);view.draw(s,self.model)
    self.assertIn(tool['name'],s.text())
 def test_background_refresh_keeps_toolbar_operation_visible(self):
  import threading
  self.model.backend.gate=threading.Event()
  def held_refresh():
   self.model.backend.gate.wait(3)
   return self.model.backend.snapshot()
  self.model._start('refresh',held_refresh)
  self.model.focus=1;self.model.tool_cursor=3
  try:
   self.assertTrue(self.model.busy)
   s=Screen(28,110);view.draw(s,self.model)
   self.assertIn('更多网络选项',s.text())
   self.assertIn('处理中',s.text())
  finally:
   self.model.backend.gate.set();self.settle()

if __name__=='__main__':unittest.main()
