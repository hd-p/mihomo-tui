"""SSH frame transcription must keep an active page after the terminal exits."""
import json
from pathlib import Path
import subprocess
import sys
import tempfile
import unittest


SCRIPT = Path(__file__).resolve().parent / "design/go-preview/capture_trace.py"


class GoPreviewTests(unittest.TestCase):
    def capture(self, exit_frame):
        records = [
            {"page": page, "cols": cols, "rows": rows, "busy": "", "dialog": {},
             "ansi": "subscriptions ready\n" if page == 2 else "active page\n"}
            for cols, rows in [(120, 36), (110, 28), (80, 24), (60, 15),
                               (40, 10), (160, 45), (200, 70)]
            for page in range(6)
        ]
        records.append({"page": 2, "cols": 120, "rows": 36, "busy": "",
                        "dialog": {}, **exit_frame})
        with tempfile.TemporaryDirectory() as directory:
            trace = Path(directory) / "trace.json"
            output = Path(directory) / "frames.json"
            trace.write_text(json.dumps({"records": records}))
            subprocess.run([sys.executable, str(SCRIPT), "--trace", str(trace),
                            "--output", str(output)], check=True, capture_output=True)
            return json.loads(output.read_text())

    def assert_active_subscriptions(self, result):
        frame = next(frame for frame in result["frames"]
                     if frame["name"] == "subscriptions-120x36")
        self.assertEqual(frame["lines"][0].strip(), "subscriptions ready")
        self.assertEqual(len(result["frames"]), 42)

    def test_skips_explicit_quitting_frame(self):
        self.assert_active_subscriptions(self.capture({"quitting": True,
                                                      "ansi": "closing screen\n"}))

    def test_skips_legacy_exit_frame_after_stripping_ansi(self):
        for message in ["界面已退出。", "Interface closed."]:
            with self.subTest(message=message):
                self.assert_active_subscriptions(self.capture({
                    "ansi": "\x1b[38;2;225;226;233m " + message + " \x1b[0m\n"}))


if __name__ == "__main__":
    unittest.main()
