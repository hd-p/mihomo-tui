"""Automatic layout regression tests for real beginner models and resize sequences."""
import unittest
from unittest import mock
from mihomo_beginner import BeginnerModel
from test_mihomo_six_page import Backend
from test_mihomo_beginner_view import Screen
import mihomo_beginner_view as view


class AdaptiveTests(unittest.TestCase):
    def setUp(self):
        self.model=BeginnerModel(Backend())
        self.model.apply_snapshot(self.model.backend.snapshot())

    def tearDown(self): self.model.close()

    def test_layout_bounds_content_width_and_preserves_usable_height(self):
        for cols,rows in [(40,10),(60,15),(75,24),(80,24),(110,28),(160,45),(200,70)]:
            l=view.layout_for(rows,cols)
            self.assertEqual(l.width,cols-5)
            self.assertEqual(l.x,2)
            self.assertLessEqual(l.x+l.width,cols-1)
            self.assertEqual(l.body_height,max(0,rows-4-l.body_y))

    def test_six_nav_labels_fit_at_boundary_width(self):
        screen=Screen(24,75);view.draw(screen,self.model)
        l=view.layout_for(24,75)
        nav=''.join(t for y,_,t,_ in screen.writes if y==l.nav_y)
        self.assertIn('设置',nav)
        for number in '123456':self.assertIn(number,nav)

    def test_home_panels_do_not_expand_into_tall_empty_rectangles(self):
        screen=Screen(70,200);view.draw(screen,self.model)
        borders=[y for y,x,t,_ in screen.writes if x>0 and t.startswith('└')]
        self.assertTrue(borders)
        self.assertLessEqual(max(borders)-view.layout_for(70,200).body_y,27)
        self.assertIn('[4] 流量详情',screen.text())

    def test_all_pages_reflow_across_a_continuous_resize_sequence(self):
        self.model.data['nodes'][0]['name']='日本长名称'*50
        for page in range(6):
            self.model.page=page
            self.model.focus=0
            original=list(self.model.cursors)
            for cols,rows in [(160,45),(75,24),(60,15),(110,28),(40,10),(200,70),(80,24)]:
                screen=Screen(rows,cols);view.draw(screen,self.model)
            self.assertEqual(self.model.cursors,original)

    def test_resize_event_preserves_dialog_and_selection_but_requests_redraw(self):
        self.model.page=1;self.model.cursors[1]=1
        self.model.dispatch('nodes.sort')
        original=self.model.dialog
        self.model.needs_repaint=False
        self.model.handle_key('RESIZE')
        self.assertTrue(self.model.needs_repaint)
        self.assertIs(self.model.dialog,original)
        self.assertEqual(self.model.cursors[1],1)

    def test_home_preserves_stitch_column_proportions_and_card_order(self):
        screen=Screen(45,160);view.draw(screen,self.model)
        def position(text):
            return next((y,x) for y,x,t,_ in screen.writes if text in t)
        power,mode,node,traffic=[position(t) for t in ['代理总开关','网络模式','当前使用节点','实时上传与下载']]
        self.assertEqual(power[1],mode[1]);self.assertEqual(node[1],traffic[1])
        self.assertEqual(power[0],node[0]);self.assertGreater(mode[0],power[0]);self.assertGreater(traffic[0],node[0])
        layout=view.layout_for(45,160)
        self.assertEqual(node[1]-power[1],(layout.width-2)*5//12+2)

    def test_narrow_footer_keeps_quit_and_help_visible(self):
        for cols,rows in [(40,10),(60,15),(75,24)]:
            screen=Screen(rows,cols);view.draw(screen,self.model)
            footer=''.join(t for y,_,t,_ in screen.writes if y==rows-2)
            self.assertIn('q',footer)
            self.assertIn('?',footer)

if __name__=='__main__': unittest.main()
