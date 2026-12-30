"""Selected Stitch tokens remain exact in rich-color output and safe in fallback."""
import unittest
from mihomo_terminal import get_rgb_palette, set_rgb_palette, _color
import mihomo_beginner_view as view

class Terminal:
 COLORS=256;COLOR_PAIRS=65536
 COLOR_WHITE=7;COLOR_BLACK=0;COLOR_BLUE=4;COLOR_CYAN=6;COLOR_GREEN=2;COLOR_RED=1;COLOR_YELLOW=3
 def __init__(self):self.pairs={}
 def has_colors(self):return True
 def start_color(self):pass
 def init_pair(self,n,fg,bg):self.pairs[n]=(fg,bg)
 def color_pair(self,n):return n<<8

class ThemeTests(unittest.TestCase):
 def tearDown(self):set_rgb_palette()
 def test_primary_secondary_and_panels_match_selected_source(self):
  t=Terminal();theme=view.init_theme({'theme':'dark','color_mode':'auto'},t)
  self.assertEqual(get_rgb_palette()[111],(173,198,255))
  self.assertEqual(get_rgb_palette()[78],(78,222,163))
  self.assertEqual(get_rgb_palette()[235],(29,32,37))
  self.assertEqual(_color(111,True),[38,2,173,198,255])
  self.assertEqual(t.pairs[8],(255,236))
  self.assertEqual(t.pairs[18],(22,78))
 def test_explicit_limited_color_mode_clears_rgb_override(self):
  view.init_theme({'color_mode':'auto'},Terminal())
  view.init_theme({'color_mode':'8'},Terminal())
  self.assertEqual(get_rgb_palette(),{})
 def test_monochrome_does_not_require_palette(self):
  theme=view.init_theme({'color_mode':'none'},Terminal())
  self.assertEqual(get_rgb_palette(),{})
  self.assertIn('success_badge',theme)

if __name__=='__main__':unittest.main()
