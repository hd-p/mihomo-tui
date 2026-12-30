"""Beginner controls drive real backend actions, with safe navigation and inputs."""
import curses
import threading
import time
import unittest
from test_mihomo_six_page import Backend
from mihomo_beginner import BeginnerModel, NAV_ORDER


class BeginnerInteractionTests(unittest.TestCase):
    def setUp(self):
        self.backend=Backend()
        self.model=BeginnerModel(self.backend)
        self.model.apply_snapshot(self.backend.snapshot())

    def tearDown(self):
        if self.backend.gate: self.backend.gate.set()
        self.model.close()

    def settle(self):
        deadline=time.monotonic()+3
        while self.model.busy and time.monotonic()<deadline:
            time.sleep(.005); self.model.drain()
        self.assertFalse(self.model.busy)

    def test_stitch_navigation_order_and_nav_arrows(self):
        for key,page in zip('123456',NAV_ORDER):
            self.model.handle_key(key); self.assertEqual(self.model.page,page)
        self.model.focus=2
        self.model.handle_key('RIGHT')
        self.assertEqual(self.model.page,0)

    def test_space_stop_requires_confirmation_and_escape_dismisses(self):
        self.model.handle_key(' ')
        self.assertEqual(self.model.dialog['action'],'core.stop')
        self.assertEqual(self.backend.calls,[])
        self.model.handle_key('ESC')
        self.assertIsNone(self.model.dialog)
        self.assertTrue(self.model.running)

    def test_mode_menu_uses_explicit_choice(self):
        self.model.dispatch('mode.menu')
        self.assertEqual(self.model.dialog['kind'],'menu')
        self.model.handle_key('DOWN'); self.model.handle_key('ENTER'); self.settle()
        self.assertEqual(self.backend.calls[0][:2],('mode.set',{'mode':'global'}))

    def test_toolbar_tab_arrows_enter_test_all_nodes(self):
        self.model.handle_key('2'); self.model.handle_key('TAB')
        self.assertEqual(self.model.focus,1)
        self.assertEqual(self.model.toolbar()[0]['id'],'nodes.test_all')
        self.model.handle_key('ENTER'); self.settle()
        self.assertEqual(self.backend.calls[0][0],'nodes.test')
        self.assertEqual(self.backend.calls[0][1]['scope'],'all')

    def test_node_selection_preserves_actual_identifier_and_group(self):
        self.model.handle_key('2'); self.model.handle_key('ENTER'); self.settle()
        self.assertEqual(self.backend.calls[0][:2],('node.select',{'name':'🇭🇰 香港01','group':'默认出口'}))

    def test_tun_enable_requires_explanation_then_existing_confirmation(self):
        self.model.dispatch('tun.toggle')
        self.assertEqual(self.model.dialog['action'],'tun.set')
        self.assertEqual(self.backend.calls,[])
        self.model.handle_key('ENTER'); self.settle()
        self.assertTrue(self.model.pending)
        self.model.handle_key('ESC'); self.settle()
        self.assertFalse(self.model.pending)

    def test_subscription_input_digits_and_quit_are_literal(self):
        self.model.handle_key('3'); self.model.handle_key('a')
        self.model.handle_key('2'); self.model.handle_key('q'); self.model.handle_key('j')
        self.assertEqual(self.model.page,2)
        self.assertEqual(self.model.dialog['values']['name'],'2qj')
        self.assertFalse(self.model.exit_requested)

    def test_search_can_be_cancelled_and_not_leave_filtered_rows(self):
        self.model.handle_key('2'); self.model.handle_key('/')
        self.model.handle_key('z')
        self.assertEqual(self.model.nodes(),[])
        self.model.handle_key('ESC')
        self.assertEqual(len(self.model.nodes()),2)

    def test_paused_logs_keep_position_and_indicate_new_logs(self):
        self.model.handle_key('5'); self.model.handle_key('p')
        self.assertFalse(self.model.follow)
        before=list(self.model.diagnostic_rows())
        incoming=self.backend.snapshot()
        incoming['diagnostics']={**incoming['diagnostics'],'logs':before+[{'time':'09:01','level':'error','message':'新错误'}]}
        self.model.apply_snapshot(incoming,page=5,context=self.model.context())
        self.assertEqual(self.model.diagnostic_rows(),before)
        self.assertEqual(self.model.log_new,1)
        self.model.handle_key('p')
        self.assertTrue(self.model.follow)
        self.assertEqual(self.model.diagnostic_rows()[-1]['message'],'新错误')
        self.assertEqual(self.model.log_new,0)

    def test_other_page_refresh_does_not_replace_paused_journal_buffer(self):
        self.model.handle_key('5'); self.model.pause_logs()
        expected=list(self.model.diagnostic_rows())
        self.model.handle_key('2')
        snapshot=self.backend.snapshot()
        snapshot['diagnostics']={'logs':[{'message':'只在其他页返回的内部记录'}]}
        self.model.apply_snapshot(snapshot,page=1,context=self.model.context())
        self.model.handle_key('5'); self.model.resume_logs()
        self.assertEqual(self.model.diagnostic_rows(),expected)
        self.assertEqual(self.model.log_new,0)

    def test_settings_show_basic_only_and_port_is_form(self):
        self.model.handle_key('6')
        keys=[r[0] for r in self.model.entries()]
        self.assertIn('mixed_port',keys)
        self.assertNotIn('control_token',keys)
        self.model.dispatch('settings.advanced')
        self.assertIn('control_token',[r[0] for r in self.model.entries()])
        self.model.edit_setting('mixed_port')
        self.model.dialog['values']['port']='7891'
        self.model.handle_key('ENTER'); self.settle()
        self.assertEqual(self.backend.calls[0][:2],('settings.port',{'port':7891}))

    def test_restore_has_visible_content_choices_and_final_confirmation(self):
        self.model.dispatch('backup.restore')
        self.model.dialog['values']['path']='/tmp/private-backup.tar.gz'
        self.model.handle_key('ENTER')
        self.assertEqual(self.model.dialog['kind'],'menu')
        self.model.dispatch('restore.toggle',{'key':'include_stats'})
        self.assertTrue(self.model.restore_options['include_stats'])
        self.model.dispatch('restore.confirm')
        self.assertEqual(self.model.dialog['kind'],'confirm')
        self.model.handle_key('ENTER'); self.settle()
        self.assertEqual(self.backend.calls[0][0],'backup.restore')
        self.assertTrue(self.backend.calls[0][1]['include_stats'])

    def test_quit_waits_for_task_and_does_not_stop_core(self):
        self.backend.gate=threading.Event()
        self.model.handle_key('2'); self.model.dispatch('nodes.test_all')
        self.assertTrue(self.backend.started.wait(1))
        self.model.handle_key('q')
        self.assertTrue(self.model.running)
        self.backend.gate.set(); self.settle()
        self.assertFalse(self.model.running)
        self.assertNotIn('core.stop',[c[0] for c in self.backend.calls])

    def test_log_export_contains_current_filters(self):
        self.model.handle_key('5')
        self.model.log_level='error'; self.model.searches[5]='失败'
        self.model.dispatch('logs.export'); self.model.handle_key('ENTER'); self.settle()
        self.assertEqual(self.backend.calls[0][1]['log_level'],'error')
        self.assertEqual(self.backend.calls[0][1]['log_search'],'失败')

    def test_settings_reset_and_history_clear_are_separate_confirmations(self):
        self.model.handle_key('6'); self.model.handle_key('r')
        self.assertEqual(self.model.dialog['action'],'settings.reset')
        self.model.handle_key('ESC'); self.model.handle_key('c')
        self.assertEqual(self.model.dialog['action'],'stats.clear')
        self.assertEqual(self.backend.calls,[])

    def test_foreground_choice_waits_for_refresh_and_runs_once(self):
        gate=threading.Event()
        self.model._start('refresh',lambda: (gate.wait(2),self.backend.snapshot())[1],
                          self.model.page,self.model.context())
        self.model.dispatch('mode.menu')
        self.model.handle_key('DOWN'); self.model.handle_key('ENTER')
        self.assertIsNone(self.model.dialog)
        self.assertEqual(self.backend.calls,[])
        gate.set(); self.settle()
        self.assertEqual([c[:2] for c in self.backend.calls],[('mode.set',{'mode':'global'})])

    def test_quit_discards_action_waiting_behind_refresh(self):
        gate=threading.Event()
        self.model._start('refresh',lambda: (gate.wait(2),self.backend.snapshot())[1],
                          self.model.page,self.model.context())
        self.model.start_action('mode.set',{'mode':'global'})
        self.model.request_exit(); gate.set(); self.settle()
        self.assertEqual(self.backend.calls,[])

    def test_tun_confirmation_waits_for_refresh(self):
        self.model.data['tun']={'enabled':True,'pending':True,'remaining':60}
        self.backend.data['tun']=dict(self.model.data['tun'])
        gate=threading.Event()
        self.model._start('refresh',lambda: (gate.wait(2),self.backend.snapshot())[1],
                          self.model.page,self.model.context())
        self.model.handle_key('ENTER'); gate.set(); self.settle()
        self.assertEqual(self.backend.calls[0][0],'tun.confirm')

if __name__=='__main__': unittest.main()
