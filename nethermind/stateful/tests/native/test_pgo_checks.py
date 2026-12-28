"""Exercise the Linux build's ELF gates with long and interrupted tool output."""
from pathlib import Path
import re
import subprocess
import tempfile
import unittest

SCRIPT = Path(__file__).resolve().parents[2] / "build-linux-pgo-bolt.sh"


class PgoChecks(unittest.TestCase):
    def check_gate(self, mode, marker, status, accepted):
        # Run just the shell gate. Neither LLVM nor a profile is needed.
        script = SCRIPT.read_text()
        gate = script.split('# 3. Compile PGO-instrumented', 1)[1]
        if mode == "-SW":
            gate = gate[gate.index('        sections='):gate.index('        echo "Stage 1 complete:')]
        else:
            gate = gate[gate.index('        dynamic='):gate.index('        python3 - "$work/final')]
        with tempfile.TemporaryDirectory() as tmp:
            tool = Path(tmp) / "llvm-readelf"
            tool.write_text(f"""#!/bin/bash
test "$1" = "{mode}" || exit 2
echo '{marker}'
printf '%1048576s\\n' x
exit {status}
""")
            tool.chmod(0o700)
            result = subprocess.run(
                ["bash", "-euo", "pipefail", "-c", 'LLVM_BIN=$1; work=$1;\n' + gate, "_", tmp],
                capture_output=True, text=True,
            )
            self.assertEqual(result.returncode == 0, accepted, result.stderr)

    def test_profile_sections(self):
        self.check_gate("-SW", "__llvm_prf_cnts", 0, True)
        self.check_gate("-SW", ".text", 0, False)
        self.check_gate("-SW", "__llvm_prf_cnts", 7, False)

    def test_dynamic_dependencies(self):
        self.check_gate("-d", "libc.so", 0, True)
        self.check_gate("-d", "libLLVM.so", 0, False)
        self.check_gate("-d", "libc.so", 7, False)

    def test_new_input_discards_old_profiles(self):
        script = SCRIPT.read_text()
        prep = script.split("\n    pgo-bolt-prep)", 1)[1]
        prep = prep[prep.index('        cp "$work/pgo/lib/'):prep.index("        python3 -B ")]
        merge = script.split("\n    bolt-apply)", 1)[1]
        merge = merge[merge.index('        "$LLVM_BIN/merge-fdata"'):merge.index("        mkdir -p ")]
        with tempfile.TemporaryDirectory() as tmp:
            work = Path(tmp)
            (work / "pgo/lib").mkdir(parents=True)
            (work / "pgo/lib/libguillotine_stateful.so").write_text("new input")
            (work / "profile.old.fdata").write_text("old")
            for name, body in (
                ("llvm-bolt", "exit 0"),
                ("merge-fdata", 'printf "%s\\n" "$@" > "${@: -1}"'),
            ):
                tool = work / name
                tool.write_text(f"#!/bin/bash\n{body}\n")
                tool.chmod(0o700)
            setup = "LLVM_BIN=$1; work=$1; fdata_dir=$1; src_tree=$1/source\n"
            collect = 'printf new > "$work/profile.new.fdata"\n'
            subprocess.run(
                ["bash", "-euo", "pipefail", "-c", setup + prep + collect + merge, "_", tmp],
                check=True,
            )
            merged = (work / "direct.fdata").read_text()
        self.assertIn("profile.new.fdata", merged)
        self.assertNotIn("profile.old.fdata", merged)

    def test_documented_dependency_check(self):
        doc = (SCRIPT.parents[1] / "LINUX.md").read_text(encoding="utf-8")
        check = doc.split("zero runtime LLVM dependency:\n\n```bash\n", 1)[1]
        check = check.split("nm -gD", 1)[0]
        for output, status, accepted in (
            ("libc.so", 0, True),
            ("libLLVM.so", 0, False),
            ("", 1, False),
        ):
            with self.subTest(output=output), tempfile.TemporaryDirectory() as tmp:
                tool = Path(tmp) / "readelf"
                tool.write_text(f"#!/bin/bash\necho '{output}'\nexit {status}\n")
                tool.chmod(0o700)
                result = subprocess.run(
                    ["bash", "-c", 'PATH="$1:$PATH"; NODE_OUT_DIR=$1\n' + check, "_", tmp],
                    capture_output=True, text=True,
                )
                self.assertEqual(result.returncode == 0, accepted, result.stderr)

    def test_stats_table_matches_native_array(self):
        zig = (SCRIPT.parent / "native/stateful.zig").read_text(encoding="utf-8")
        count = 0
        for start in ("const options = [_]u64{\n", "const sample = [num_totals]u64{\n"):
            count += len(zig.split(start, 1)[1].split("\n    };", 1)[0].splitlines())
        readme = (SCRIPT.parent / "README.md").read_text(encoding="utf-8")
        rows = re.findall(r"^\| (\d+) \| `", readme, re.M)
        self.assertEqual([int(row) for row in rows], list(range(count)))


if __name__ == "__main__":
    unittest.main()
