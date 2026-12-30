"""Explicit terminal coordinates preserve alignment across client renderers."""
import curses
import unittest
from unittest import mock

from mihomo_terminal import TerminalScreen, _write_stdout


class Native:
    def __init__(self, rows=4, cols=12):
        self.rows, self.cols = rows, cols
        self.untouched = 0
        self.leave = None
        self.input = 'q'
    def getmaxyx(self): return self.rows, self.cols
    def leaveok(self, value): self.leave = value
    def untouchwin(self): self.untouched += 1
    def get_wch(self): return self.input


class TerminalTests(unittest.TestCase):
    def setUp(self):
        self.native = Native()
        self.writes = []
        self.screen = TerminalScreen(self.native, self.writes.append)

    def test_ascii_runs_and_unicode_have_independent_absolute_positions(self):
        self.screen.addstr(0, 0, 'ABC中DEF')
        self.screen.refresh()
        output = self.writes[0]
        self.assertIn(b'\x1b[1;1H', output)
        self.assertIn(b'ABC', output)
        self.assertIn(b'\x1b[1;4H', output)
        self.assertIn('中'.encode(), output)
        self.assertIn(b'\x1b[1;6H', output)
        self.assertIn(b'DEF', output)
        self.assertNotRegex(output, rb'\x1b\[[0-9;]*[CDGXP@Kbd]')

    def test_each_non_ascii_cluster_is_anchored_and_combining_stays_attached(self):
        self.screen.addstr(1, 1, '中─e\u0301文')
        self.screen.refresh()
        output = self.writes[0]
        for column in [2, 4, 5, 6]: self.assertIn(('\x1b[2;%dH' % column).encode(), output)
        self.assertIn('e\u0301'.encode(), output)

    def test_overwriting_a_wide_continuation_erases_owner(self):
        self.screen.addstr(0, 2, '中')
        self.screen.addstr(0, 3, 'X')
        self.assertEqual(self.screen.instr(0, 0).decode(), '   X        ')
        self.assertNotIn('中'.encode(), self.screen.instr(0, 0))

    def test_overwriting_wide_owner_clears_its_continuation(self):
        self.screen.addstr(0, 2, '中')
        self.screen.addstr(0, 2, 'A')
        self.assertEqual(self.screen.instr(0, 0).decode(), '  A         ')

    def test_overlapping_two_wide_cells_removes_both_owners(self):
        self.screen.addstr(0, 1, '中文')
        self.screen.addstr(0, 2, '界')
        self.assertEqual(self.screen.instr(0, 0).decode(), '  界        ')

    def test_last_column_reserved_and_clipping_never_splits_wide_char(self):
        self.screen.addstr(0, 10, '中')
        self.assertEqual(self.screen.instr(0, 0).decode(), ' '*12)
        self.screen.addstr(0, 9, '中X')
        self.assertEqual(self.screen.instr(0, 0).decode(), ' '*9+'中'+' ')
        self.screen.addstr(0, 11, 'X')
        self.assertNotIn(b'X', self.screen.instr(0, 0))

    def test_unchanged_frames_are_not_sent_again(self):
        for _ in range(3):
            self.screen.erase()
            self.screen.addstr(0, 0, 'same')
            self.screen.refresh()
        self.assertEqual(len(self.writes), 1)

    def test_resize_clears_screen_once_and_uses_new_dimensions(self):
        self.screen.refresh()
        self.native.rows, self.native.cols = 2, 8
        self.assertEqual(self.screen.getmaxyx(), (2, 8))
        self.screen.addstr(1, 0, 'new')
        self.screen.refresh()
        self.assertIn(b'\x1b[2J', self.writes[-1])
        self.assertIn(b'\x1b[2;1H', self.writes[-1])
        self.assertNotIn(b'\x1b[3;', self.writes[-1])
        self.screen.addstr(1, 0, 'next')
        self.screen.refresh()
        self.assertNotIn(b'\x1b[2J', self.writes[-1])

    def test_invalidate_forces_clear_and_complete_frame(self):
        self.screen.refresh(); self.screen.invalidate(); self.screen.refresh()
        self.assertEqual(len(self.writes), 2)
        self.assertIn(b'\x1b[2J', self.writes[-1])

    def test_background_theme_changes_blank_attributes_and_sgr(self):
        attr = (3 << 8) | curses.A_BOLD
        self.screen.bkgd(' ', attr)
        self.assertEqual(self.screen.inch(0, 0) & curses.A_ATTRIBUTES, attr)
        with mock.patch('mihomo_terminal.curses.pair_content', return_value=(111, 233)):
            self.screen.refresh()
        self.assertIn(b'38;5;111', self.writes[0])
        self.assertIn(b'48;5;233', self.writes[0])
        self.assertIn(b';1', self.writes[0])
        self.assertEqual(self.screen.getbkgd(), ord(' ') | attr)

    def test_styled_ascii_runs_use_original_color_pairs(self):
        self.screen.addstr(0, 0, 'blue', (2 << 8))
        self.screen.addstr(0, 4, 'active', (3 << 8) | curses.A_REVERSE)
        with mock.patch('mihomo_terminal.curses.pair_content', side_effect=lambda n: (111,233) if n==2 else (78,24) if n==3 else (-1,-1)):
            self.screen.refresh()
        out=self.writes[0]
        self.assertIn(b'38;5;111',out);self.assertIn(b'38;5;78',out)
        self.assertIn(b';7',out)

    def test_input_delegates_without_native_refresh(self):
        self.screen.refresh()
        self.assertEqual(self.screen.get_wch(), 'q')
        self.assertTrue(self.native.leave)
        self.assertGreaterEqual(self.native.untouched, 2)

    def test_terminal_escape_input_never_reaches_writer(self):
        self.screen.addstr(0, 0, 'A\x1b[2JB\nC')
        self.screen.refresh()
        self.assertNotIn(b'A\x1b[2JB', self.writes[0])
        self.assertNotIn(b'\n', self.writes[0])

    def test_clear_invalidates_even_when_next_frame_is_identical(self):
        self.screen.refresh(); self.screen.clear(); self.screen.refresh()
        self.assertEqual(len(self.writes), 2)
        self.assertIn(b'\x1b[2J', self.writes[-1])

    def test_default_writer_completes_partial_writes_and_interruption(self):
        chunks=[]
        def write(fd, data):
            if not chunks:
                chunks.append(b'')
                raise InterruptedError()
            value=bytes(data[:2]);chunks.append(value);return len(value)
        with mock.patch('mihomo_terminal.os.write', side_effect=write):
            _write_stdout(b'abcdef')
        self.assertEqual(b''.join(chunks), b'abcdef')

    def test_default_writer_rejects_non_advancing_write(self):
        with mock.patch('mihomo_terminal.os.write', return_value=0):
            with self.assertRaises(OSError): _write_stdout(b'x')

    def test_background_inheritance_preserves_explicit_color(self):
        base=(3 << 8)|curses.A_BOLD
        self.screen.bkgd(' ',base)
        self.screen.addstr(0,0,'A')
        self.screen.addstr(0,1,'B',(2 << 8))
        self.assertEqual(self.screen.inch(0,0)&curses.A_ATTRIBUTES,base)
        self.assertEqual(self.screen.inch(0,1)&curses.A_ATTRIBUTES,(2 << 8)|curses.A_BOLD)

    def test_instr_cell_limit_does_not_split_wide_or_combining_char(self):
        self.screen.addstr(0,0,'中e\u0301X')
        self.assertEqual(self.screen.instr(0,0,1),b'')
        self.assertEqual(self.screen.instr(0,0,2),'中'.encode())
        self.assertEqual(self.screen.instr(0,0,3),'中e\u0301'.encode())

    def test_failed_writer_does_not_cache_unsent_frame(self):
        calls=[]
        def fail_once(data):
            calls.append(data)
            if len(calls)==1:raise OSError('synthetic')
        screen=TerminalScreen(self.native, fail_once)
        with self.assertRaises(OSError):screen.refresh()
        screen.refresh()
        self.assertEqual(len(calls),2)

if __name__ == '__main__': unittest.main()
