"""Deterministic terminal-cell output, independent of ncurses cursor shortcuts.

Curses still owns input and terminal lifecycle. This adapter owns its drawn
cells and emits absolute cursor positions; one client glyph's advance cannot
move a later border or background. No service or configuration is accessed.
"""
import curses
from dataclasses import dataclass
import os
import unicodedata

from mihomo_six_page import _VISUALS

_RGB_PALETTE = {}


def set_rgb_palette(palette=None):
    """Private output color tokens; never change the client's global palette."""
    global _RGB_PALETTE
    _RGB_PALETTE = {int(k): tuple(int(c) for c in v) for k,v in (palette or {}).items()}


def get_rgb_palette():
    return dict(_RGB_PALETTE)


@dataclass(frozen=True)
class Cell:
    text: str = ' '
    attr: int = 0
    width: int = 1
    owner: int = -1


def _write_stdout(data):
    pending = memoryview(data)
    while pending:
        try:
            written = os.write(1, pending)
        except InterruptedError:
            continue
        if written <= 0:
            raise OSError('Terminal output did not advance')
        pending = pending[written:]


def _color(number, foreground):
    if number in _RGB_PALETTE:
        return [38 if foreground else 48, 2, *_RGB_PALETTE[number]]
    if number < 0:
        return [39 if foreground else 49]
    if number < 8:
        return [(30 if foreground else 40) + number]
    if number < 16:
        return [(90 if foreground else 100) + number - 8]
    return [38 if foreground else 48, 5, min(number, 255)]


def _sgr(attribute):
    # The fallback keeps injected, non-TTY tests meaningful. Live curses uses
    # its own color-pair functions and does not depend on this representation.
    try:
        pair = curses.pair_number(attribute)
    except curses.error:
        mask = curses.A_COLOR
        shift = (mask & -mask).bit_length() - 1 if mask else 0
        pair = (attribute & mask) >> shift
    try:
        fg, bg = curses.pair_content(pair)
    except curses.error:
        fg, bg = -1, -1
    values = [0]
    for mask, value in ((curses.A_BOLD, 1), (curses.A_DIM, 2),
                        (curses.A_UNDERLINE, 4), (curses.A_BLINK, 5),
                        (curses.A_REVERSE | curses.A_STANDOUT, 7),
                        (curses.A_INVIS, 8)):
        if attribute & mask:
            values.append(value)
    values.extend(_color(fg, True))
    values.extend(_color(bg, False))
    return ('\x1b[' + ';'.join(map(str, values)) + 'm').encode('ascii')


class TerminalScreen:
    """A curses-like cell grid with bounded, explicit-coordinate presentation.

    writer is a callable accepting one bytes frame. Native input, keypad and
    timeout methods are delegated. The final column stays untouched to avoid
    terminal autowrap. invalidate() schedules a clear and complete redraw.
    """
    def __init__(self, native, writer=None):
        self.native = native
        self.writer = writer or _write_stdout
        self._bg_text, self._bg_attr = ' ', 0
        self._rows, self._cols = -1, -1
        self._grid = []
        self._last_frame = None
        self._clear = True
        self._sync_size()
        for method, value in (('leaveok', True), ('idcok', False), ('idlok', False)):
            function = getattr(native, method, None)
            if function:
                try:
                    function(value)
                except curses.error:
                    pass
        self._untouch()

    def __getattr__(self, name):
        return getattr(self.native, name)

    def _blank(self):
        return Cell(self._bg_text, self._bg_attr)

    def _sync_size(self):
        rows, cols = self.native.getmaxyx()
        rows, cols = max(0, rows), max(0, cols)
        if (rows, cols) != (self._rows, self._cols):
            self._rows, self._cols = rows, cols
            self._grid = [[self._blank() for _ in range(cols)] for _ in range(rows)]
            self._last_frame, self._clear = None, True

    def getmaxyx(self):
        self._sync_size()
        return self._rows, self._cols

    def invalidate(self):
        self._last_frame, self._clear = None, True
        self._untouch()

    def erase(self):
        self._sync_size()
        self._grid = [[self._blank() for _ in range(self._cols)] for _ in range(self._rows)]

    def clear(self):
        self.erase()
        self.invalidate()

    def bkgd(self, char=' ', attr=0):
        old_text, old_attr = self._bg_text, self._bg_attr
        char = str(char)
        if len(char) != 1 or not char.isprintable() or _VISUALS.cell_width(char) != 1:
            char = ' '
        self._bg_text, self._bg_attr = char, int(attr)
        for row in self._grid:
            for column, cell in enumerate(row):
                if cell.text == old_text and cell.width == 1 and cell.attr == old_attr:
                    row[column] = self._blank()

    def getbkgd(self):
        return ord(self._bg_text) | self._bg_attr

    def _erase_owner(self, row, column):
        cell = row[column]
        start = cell.owner if cell.width == 0 else column
        if not 0 <= start < len(row):
            row[column] = self._blank()
            return
        width = max(1, row[start].width)
        for index in range(start, min(len(row), start + width)):
            row[index] = self._blank()

    def addstr(self, y, x, text, attr=0):
        self._sync_size()
        if not 0 <= y < self._rows or not 0 <= x < self._cols - 1:
            return
        if isinstance(text, bytes):
            text = text.decode('utf-8', errors='replace')
        # Never let backend text inject cursor controls into the output stream.
        text = ''.join(c for c in str(text) if c.isprintable()
                       and unicodedata.category(c) not in {'Cc', 'Cs'})
        effective_attr = int(attr) | (self._bg_attr & ~curses.A_COLOR if int(attr) & curses.A_COLOR else self._bg_attr)
        row = self._grid[y]
        for cluster in _VISUALS._clusters(text):
            width = _VISUALS._cluster_width(cluster)
            if width <= 0:
                continue
            if x + width > self._cols - 1:
                break
            for index in range(x, x + width):
                self._erase_owner(row, index)
            row[x] = Cell(cluster, effective_attr, width)
            for index in range(x + 1, x + width):
                row[index] = Cell('', effective_attr, 0, x)
            x += width

    def instr(self, y=0, x=0, n=-1):
        self._sync_size()
        if not 0 <= y < self._rows or not 0 <= x < self._cols:
            raise curses.error('Coordinates outside terminal')
        end = self._cols if n is None or n < 0 else min(self._cols, x + n)
        return ''.join(cell.text for index, cell in enumerate(self._grid[y][x:end], x)
                       if cell.width != 0 and index + cell.width <= end).encode('utf-8')

    def inch(self, y=0, x=0):
        self._sync_size()
        if not 0 <= y < self._rows or not 0 <= x < self._cols:
            raise curses.error('Coordinates outside terminal')
        cell = self._grid[y][x]
        char = cell.text[0] if cell.text else ' '
        return cell.attr | (ord(char) & curses.A_CHARTEXT)

    def _untouch(self):
        function = getattr(self.native, 'untouchwin', None)
        if function:
            try:
                function()
            except curses.error:
                pass

    def get_wch(self, *args, **kwargs):
        self._untouch()
        return self.native.get_wch(*args, **kwargs)

    def refresh(self):
        self._sync_size()
        frame = (self._rows, self._cols,
                 tuple(tuple(row[:-1]) for row in self._grid))
        if frame == self._last_frame and not self._clear:
            self._untouch()
            return
        output = bytearray(b'\x1b[2J' if self._clear else b'')
        current_attr = None
        for y, row in enumerate(self._grid):
            x = 0
            while x < self._cols - 1:
                cell = row[x]
                if cell.width == 0:
                    x += 1
                    continue
                if x + cell.width > self._cols - 1:
                    x += 1
                    continue
                end, text = x + cell.width, cell.text
                # ASCII has deterministic one-cell advances. Each non-ASCII
                # cluster gets its own position even when its style is equal.
                if cell.width == 1 and len(cell.text) == 1 and cell.text.isascii():
                    while end < self._cols - 1:
                        following = row[end]
                        if (following.width != 1 or following.attr != cell.attr
                                or len(following.text) != 1 or not following.text.isascii()):
                            break
                        text += following.text
                        end += 1
                output.extend(('\x1b[%d;%dH' % (y + 1, x + 1)).encode('ascii'))
                if current_attr != cell.attr:
                    output.extend(_sgr(cell.attr))
                    current_attr = cell.attr
                output.extend(text.encode('utf-8'))
                x = end
        output.extend(b'\x1b[0m\x1b[1;1H')
        self.writer(bytes(output))
        self._last_frame, self._clear = frame, False
        self._untouch()
