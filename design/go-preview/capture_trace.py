"""Transcribe actual SSH View frames into grids for the project PNG renderer."""
import argparse
import json
import re
from datetime import datetime, timezone
from pathlib import Path

from capture_native import convert, masks, names, sizes
from render_tui_frames import clusters, cluster_width


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("--trace", required=True, type=Path)
    parser.add_argument("--output", required=True, type=Path)
    args = parser.parse_args()
    trace = json.loads(args.trace.read_text())
    frames, checks = [], []
    sgr = re.compile(r"\x1b\[[0-9;:]*m")
    for cols, rows in sizes:
        for page, name in enumerate(names):
            candidates = [r for r in trace["records"] if r["page"] == page
                          and (r["cols"], r["rows"]) == (cols, rows)
                          and not r["dialog"] and not r.get("quitting", False)
                          and sgr.sub("", r["ansi"]).strip() not in
                          {"界面已退出。", "Interface closed."}]
            if not candidates:
                raise ValueError(f"Missing actual SSH frame: {name} {cols}x{rows}")
            ready = [r for r in candidates if not r["busy"]]
            record = (ready or candidates)[-1]
            lines = record["ansi"].splitlines()
            widths = [sum(cluster_width(c) for c in clusters(sgr.sub("", line)))
                      for line in lines]
            if len(lines) > rows or any(w > cols for w in widths):
                raise ValueError(f"Frame exceeds terminal: {name} {cols}x{rows}")
            frames.append(convert(record["ansi"], f"{name}-{cols}x{rows}", cols, rows))
            checks.append({"page": name, "cols": cols, "rows": rows,
                           "view_rows": len(lines), "max_view_columns": max(widths, default=0),
                           "busy": record["busy"], "within_terminal": True})
    result = {"captured_at": datetime.now(timezone.utc).isoformat(),
              "description": "Synthetic terminal production Go View frames; terminal grid transcription, not client font screenshots.",
              "source_trace": args.trace.name, "fixture_origin": "Synthetic terminal live trace",
              "fixture_captured_at": datetime.now(timezone.utc).isoformat(), "palette_mode": "stitch-rgb",
              "term": "xterm-256color with OSC background and cursor responses",
              "attribute_masks": masks, "color_count": 256, "checks": checks,
              "frames": frames}
    args.output.write_text(json.dumps(result, ensure_ascii=False, indent=2) + "\n")
    print(f"Transcribed {len(frames)} actual SSH frames; all fit their terminal grids")


if __name__ == "__main__":
    main()
