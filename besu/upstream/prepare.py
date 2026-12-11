#!/usr/bin/env python3
"""Stage Besu's exact fixture parameters and overlay its frame dispatch call."""
from pathlib import Path
import re
import sys

script, source, output = map(Path, sys.argv[1:])
output.mkdir(parents=True, exist_ok=True)
text = source.read_text()
stock = "      evm.runToHalt(frame, operationTracer);"
if text.count(stock) != 1:
    raise ValueError("Unexpected Besu frame execution entry point")
(output / source.name).write_text(text.replace(
    stock, "      GuillotineToolFrames.run(evm, frame, operationTracer);", 1
))

fixture_pattern = r"""# (divadd(?:_unr100)?)\n.*?--code=(0x[\da-f]+)\s+\\
\s*--sender=(0x[\da-f]+)\s+\\
\s*--receiver=(0x[\da-f]+)\s+\\
\s*--input=(0x[\da-f]+)\s+\\
\s*--genesis=evmtool-genesis\.json\s+\\
\s*--gas (\d+)\s+\\
\s*--repeat=(\d+)"""
cases = re.findall(fixture_pattern, script.read_text(), re.DOTALL)
if len(cases) != 2 or {record[-1] for record in cases} != {"10"}:
    raise ValueError("Upstream workload or repeat defaults changed")
for name, code, sender, receiver, calldata, gas, _ in cases:
    (output / f"{name}.fixture").write_text("\n".join((code, calldata, sender, receiver, gas)) + "\n")
