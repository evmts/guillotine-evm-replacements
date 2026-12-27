"""Check that the example build script tracks the Guillotine headers."""
import os
from pathlib import Path
import shutil
import subprocess
import tempfile
import time
import unittest

BUILD = Path(__file__).resolve().parents[1] / "build.rs"
MANIFEST = '[package]\nname = "{}"\nversion = "0.1.0"\nedition = "2024"\n'
CC_STUB = """\
use std::{env, fs::OpenOptions, io::Write, path::Path};

pub struct Build;

impl Build {
    pub fn new() -> Self { Self }
    pub fn include(&mut self, _: impl AsRef<Path>) -> &mut Self { self }
    pub fn file(&mut self, _: impl AsRef<Path>) -> &mut Self { self }
    pub fn warnings_into_errors(&mut self, _: bool) -> &mut Self { self }
    pub fn compile(&self, _: &str) {
        let path = env::var_os("COMPILE_LOG").unwrap();
        let mut log = OpenOptions::new().create(true).append(true).open(path).unwrap();
        writeln!(log, "compiled").unwrap();
    }
}
"""


class BuildChecks(unittest.TestCase):
    @unittest.skipUnless(shutil.which("cargo"), "requires cargo")
    def test_header_change_reruns_build_script(self):
        with tempfile.TemporaryDirectory() as temp:
            root = Path(temp).resolve()
            header = root / "include/guillotine.h"
            log = root / "compiled.log"
            for name, text in {
                "Cargo.toml": MANIFEST.format("probe") + '[build-dependencies]\ncc = { path = "cc" }\n',
                "build.rs": BUILD.read_text(),
                "native.c": "",
                "src/lib.rs": "",
                "include/guillotine.h": "// old\n",
                "cc/Cargo.toml": MANIFEST.format("cc"),
                "cc/src/lib.rs": CC_STUB,
            }.items():
                path = root / name
                path.parent.mkdir(parents=True, exist_ok=True)
                path.write_text(text)
            env = dict(os.environ, CARGO_TARGET_DIR=str(root / "target"), COMPILE_LOG=str(log),
                       GUILLOTINE_INCLUDE=str(header.parent), GUILLOTINE_LIB_DIR=str(root))

            def compiles():
                subprocess.run(["cargo", "build", "--offline", "--quiet"], cwd=root, env=env, check=True)
                return len(log.read_text().splitlines())

            self.assertEqual(compiles(), 1)
            self.assertEqual(compiles(), 1)
            header.write_text("// new\n")
            future = time.time() + 60
            os.utime(header, (future, future))
            self.assertEqual(compiles(), 2)


if __name__ == "__main__":
    unittest.main()
