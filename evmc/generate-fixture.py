import json
from pathlib import Path

fixture = json.loads(
    (Path(__file__).resolve().parents[1] / "fixtures" / "osaka.json").read_text()
)
assert fixture["hardfork"] == "Osaka"


def bytes_literal(value):
    return "{" + ", ".join(hex(byte) for byte in bytes.fromhex(value)) + "}"


print(f'const int64_t gas_limit = {fixture["gas_limit"]};')
print(f'const uint8_t calldata[] = {bytes_literal(fixture["calldata"])};')
for index, workload in enumerate(fixture["workloads"]):
    print(f'const uint8_t code_{index}[] = {bytes_literal(workload["code"])};')
print("const struct workload workloads[] = {")
for index, workload in enumerate(fixture["workloads"]):
    print(
        f'    {{{json.dumps(workload["name"])}, code_{index}, sizeof(code_{index}), '
        f'{workload["gas_used"]}, {bytes_literal(workload["output"])}}},'
    )
print("};")
