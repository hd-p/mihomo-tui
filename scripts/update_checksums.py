"""Refresh the organized source/artifact manifest, excluding development caches."""
import hashlib
import subprocess
from pathlib import Path

root = Path(__file__).resolve().parents[1]
names = subprocess.check_output(["git", "ls-files", "-co", "--exclude-standard"],
                                cwd=root, text=True).splitlines()
files = [root / name for name in sorted(set(names))
         if (root / name).is_file() and not (root / name).is_symlink()
         and name != "SHA256SUMS" and not name.endswith(".pyc")]
lines = []
for path in sorted(files):
    digest = hashlib.sha256()
    with path.open("rb") as source:
        for chunk in iter(lambda: source.read(1024 * 1024), b""):
            digest.update(chunk)
    lines.append(digest.hexdigest() + "  " + str(path.relative_to(root)))
(root / "SHA256SUMS").write_text("\n".join(lines) + "\n")
print(f"Updated checksums for {len(lines)} source and reference artifacts")
