"""Check that staged sources follow the pins and local edits, using stub build tools."""
import os
from pathlib import Path
import re
import subprocess
import sys
import tempfile
import unittest

STATEFUL = Path(__file__).resolve().parents[2]
PATCH = """--- a/src/engine.txt
+++ b/src/engine.txt
@@ -1 +1 @@
-pinned
+{}
"""
INJECT = """from pathlib import Path
import sys
target = Path(sys.argv[1]) / "adapter.txt"
if not target.exists():
    target.write_text("{}")
"""
TOOLS = {
    "uname": 'case "$1" in -s) echo Linux ;; -m) echo x86_64 ;; *) echo Linux x86_64 ;; esac',
    "dotnet": "exit 0",
    # Skip the final library load, but run inject.py for real.
    "python3": f'[ "$1" = - ] && exit 0\nexec "{sys.executable}" "$@"',
    "zig": """if [ "$1" = version ]; then echo 0.17.1; exit; fi
while [ "$#" -gt 0 ]; do
    if [ "$1" = --prefix ]; then
        mkdir -p "$2/lib"
        echo stub > "$2/lib/libguillotine_stateful.so"
    fi
    shift
done""",
}


class BuildInputs(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.root = Path(tmp.name)
        self.package = self.root / "stateful"
        tools = self.root / "bin"
        library = self.root / "build/native/lib/libguillotine_stateful.so"
        for path in (self.package / "native", self.package / "managed", tools, library.parent):
            path.mkdir(parents=True)
        library.write_text("stub")
        for name in ("stateful.zig", "nethermind_host_db.zig"):
            (self.package / "native" / name).write_text("// adapter\n")
        (self.package / "native/guillotine-stateful.patch").write_text(PATCH.format("first"))
        (self.package / "managed/inject.py").write_text(INJECT.format("first"))
        for name, body in TOOLS.items():
            (tools / name).write_text(f"#!/bin/bash\n{body}\n")
            (tools / name).chmod(0o700)

        repo = self.root / "repo"
        worktree = self.root / "worktree"
        self.env = {k: v for k, v in os.environ.items() if not k.startswith(("GIT_", "STATEFUL_"))}
        self.env.update(
            PATH=f"{tools}{os.pathsep}{os.environ['PATH']}",
            GIT_CONFIG_GLOBAL=os.devnull,
            GIT_CONFIG_NOSYSTEM="1",
            STATEFUL_BUILD_DIR=str(self.root / "build"),
            GUILLOTINE_SOURCE=str(worktree),
            NETHERMIND_SOURCE=str(worktree),
            SKIP_NATIVE="1",
            PUBLISH_NODE="0",
        )
        (repo / "src/Nethermind").mkdir(parents=True)
        for name in ("build.zig", "src/engine.txt", "src/Nethermind/engine.txt"):
            (repo / name).write_text("pinned\n")
        self.git(repo, "init", "-q")
        self.git(repo, "add", ".")
        self.git(repo, "commit", "-qm", "pinned")
        self.commit = self.git(repo, "rev-parse", "HEAD")
        self.git(repo, "worktree", "add", "--detach", str(worktree))
        (worktree / "sentinel.txt").write_text("not pinned\n")
        self.git(worktree, "add", ".")
        self.git(worktree, "commit", "-qm", "later")

    def git(self, directory, *args):
        identity = ["-c", "user.name=test", "-c", "user.email=test@example.invalid"]
        return subprocess.run(
            ["git", "-C", str(directory), *identity, *args],
            env=self.env, check=True, capture_output=True, text=True,
        ).stdout.strip()

    def build(self, script, engine):
        # Use the fixture commit as the pin and a package copy with small edits.
        text = (STATEFUL / script).read_text()
        pin = re.search(r'^\w+_COMMIT="([0-9a-f]{40})"', text, re.M)[1]
        copy = self.package / script
        copy.write_text(text.replace(pin, self.commit))
        subprocess.run(["bash", str(copy)], env=self.env, check=True, stdout=subprocess.DEVNULL)
        return self.root / "build" / f"{engine}-{self.commit}"

    def test_git_worktree_uses_the_pin(self):
        for script, engine in (("build-native.sh", "guillotine"), ("build-node.sh", "nethermind")):
            with self.subTest(script=script):
                tree = self.build(script, engine)
                self.assertTrue((tree / "build.zig").exists())
                self.assertFalse((tree / "sentinel.txt").exists())

    def test_changed_edits_restage_the_tree(self):
        cases = (
            ("build-native.sh", "guillotine", "native/guillotine-stateful.patch", PATCH, "src/engine.txt"),
            ("build-node.sh", "nethermind", "managed/inject.py", INJECT, "adapter.txt"),
        )
        for script, engine, edits, template, result in cases:
            with self.subTest(script=script):
                tree = self.build(script, engine)
                (tree / "cached").touch()
                self.build(script, engine)
                self.assertTrue((tree / "cached").exists())
                (self.package / edits).write_text(template.format("second"))
                self.build(script, engine)
                self.assertEqual((tree / result).read_text().strip(), "second")


if __name__ == "__main__":
    unittest.main()
