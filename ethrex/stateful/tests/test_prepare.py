"""Exercise the preparation scripts on a small synthetic release tree."""
import hashlib
import json
import os
from pathlib import Path
import shutil
import subprocess
import tempfile
import unittest
import unittest.mock

STATEFUL = Path(__file__).resolve().parents[1]
BUILD = "cmd/ethrex/build.rs"
VM = "crates/vm/levm/src/vm.rs"
FILES = {"Cargo.lock": "lock\n", "Cargo.toml": "[workspace]\n",
         BUILD: "fn main() {}\n", VM: "struct Vm;\n"}
BUILD_PATCH = f"""\
diff --git a/{BUILD} b/{BUILD}
--- a/{BUILD}
+++ b/{BUILD}
@@ -1 +1,2 @@
 fn main() {{}}
+// cargo::rustc-link-arg=bridge.display()
"""
VM_PATCH = f"""\
diff --git a/{VM} b/{VM}
--- a/{VM}
+++ b/{VM}
@@ -1 +1,2 @@
 struct Vm;
+include!("stateful.rs");
"""


class PrepareChecks(unittest.TestCase):
    def setUp(self):
        temp = tempfile.TemporaryDirectory()
        self.addCleanup(temp.cleanup)
        self.root = Path(temp.name).resolve()
        self.stateful = self.root / "package/ethrex/stateful"
        self.source = self.root / "source"
        self.out = self.root / "out"
        (self.stateful / "tests").mkdir(parents=True)
        for name in ("prepare.sh", "tests/build-workloads.sh"):
            shutil.copyfile(STATEFUL / name, self.stateful / name)
            (self.stateful / name).chmod(0o755)
        self.write(self.root / "package/c-stateful/clean.c", "int bridge;\n")
        self.write(self.stateful / "stateful.rs", "// adapter\n")
        self.write(self.stateful / "ethrex.patch", BUILD_PATCH + VM_PATCH)
        blobs = {}
        for name, text in FILES.items():
            self.write(self.source / name, text)
            data = text.encode()
            blobs[name] = hashlib.sha1(f"blob {len(data)}\0".encode() + data).hexdigest()
        self.write(self.stateful / "pins.json",
                   json.dumps({"ethrex": {"version": "test", "commit": "unused", "blobs": blobs}}))

    def write(self, path, text):
        path.parent.mkdir(parents=True, exist_ok=True)
        path.write_text(text)

    def run_script(self, name, out):
        env = {k: v for k, v in os.environ.items() if not k.startswith("GIT_")}
        return subprocess.run(["bash", self.stateful / name, self.source, out],
                              env=env, capture_output=True, text=True)

    def assert_prepared(self, result):
        self.assertEqual(result.returncode, 0, result.stderr)
        self.assertIn('include!("stateful.rs");', (self.out / VM).read_text())
        self.assertIn("// cargo::rustc-link-arg=bridge.display()", (self.out / BUILD).read_text())
        self.assertTrue((self.out / "bridge.o").is_file())

    def test_prepare_inside_git_worktree(self):
        subprocess.run(["git", "init", "-q", self.root], check=True)
        self.assert_prepared(self.run_script("prepare.sh", self.out))

    def test_skipped_patch_target_is_an_error(self):
        self.write(self.stateful / "ethrex.patch", BUILD_PATCH)
        result = self.run_script("prepare.sh", self.out)
        self.assertNotEqual(result.returncode, 0)
        self.assertIn(VM, result.stderr)
        self.assertFalse(self.out.exists())

    def test_skipped_build_target_is_an_error(self):
        self.write(self.stateful / "ethrex.patch", VM_PATCH)
        result = self.run_script("prepare.sh", self.out)
        self.assertNotEqual(result.returncode, 0)
        self.assertIn(BUILD, result.stderr)
        self.assertFalse(self.out.exists())

    def test_failed_prepare_can_be_retried(self):
        self.write(self.source / "Cargo.toml", "wrong\n")
        self.assertNotEqual(self.run_script("prepare.sh", self.out).returncode, 0)
        self.assertFalse(self.out.exists())
        self.write(self.source / "Cargo.toml", FILES["Cargo.toml"])
        self.assert_prepared(self.run_script("prepare.sh", self.out))

    def test_existing_output_is_preserved(self):
        self.write(self.out / "keep", "data")
        self.assertEqual(self.run_script("prepare.sh", self.out).returncode, 2)
        self.assertEqual((self.out / "keep").read_text(), "data")

    def test_rejected_workload_output_is_not_created(self):
        out = self.source / "out"
        result = self.run_script("tests/build-workloads.sh", out)
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("outside the source directory", result.stderr)
        self.assertFalse(out.exists())

    def test_symlink_into_source_is_rejected_before_creation(self):
        alias = self.root / "alias"
        alias.symlink_to(self.source, target_is_directory=True)
        for script in ("prepare.sh", "tests/build-workloads.sh"):
            with self.subTest(script=script):
                result = self.run_script(script, alias / "out")
                self.assertNotEqual(result.returncode, 0)
                self.assertIn("outside the source directory", result.stderr)
                self.assertFalse((self.source / "out").exists())

    def test_compiler_failure_does_not_block_retry(self):
        with unittest.mock.patch.dict(os.environ, CC="false"):
            self.assertNotEqual(self.run_script("prepare.sh", self.out).returncode, 0)
        self.assertFalse(self.out.exists())
        self.assert_prepared(self.run_script("prepare.sh", self.out))

    def test_failed_workload_prepare_removes_output(self):
        self.write(self.source / "Cargo.toml", "wrong\n")
        result = self.run_script("tests/build-workloads.sh", self.out)
        self.assertNotEqual(result.returncode, 0)
        self.assertIn("Cargo.toml", result.stderr)
        self.assertFalse(self.out.exists())


if __name__ == "__main__":
    unittest.main()
