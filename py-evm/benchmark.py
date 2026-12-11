#!/usr/bin/env python3
import argparse
from contextlib import contextmanager
import ctypes
import hashlib
from importlib.metadata import version
import json
from pathlib import Path
import platform
import statistics
from time import perf_counter_ns

from eth.chains.base import Chain
from eth.db.atomic import AtomicDB
from eth.vm.forks.prague import PragueVM
from eth.vm.forks.prague.computation import PragueComputation
from eth.vm.forks.prague.state import PragueState

ACCOUNT = bytes.fromhex("0000000000000000000000000000000000001000")
SUPPORTED = {
    bytes.fromhex("5f356001015f5260205ff3"): 24,
    bytes.fromhex("5f356104005b90600101906001900380600557505f5260205ff3"): 38_935,
}
FIXTURES = Path(__file__).resolve().parents[1] / "fixtures" / "osaka.json"
CASES = ("add-one", "add-loop-1024")
WARMUP = 12
SAMPLES = 15


class Native:
    def __init__(self, path):
        library = ctypes.CDLL(str(path))
        library.prague_vm_create.restype = ctypes.c_void_p
        library.prague_vm_destroy.argtypes = (ctypes.c_void_p,)
        library.prague_vm_destroy.restype = None
        self.run = library.prague_vm_run
        self.run.argtypes = (ctypes.c_void_p, ctypes.c_char_p, ctypes.c_size_t,
                             ctypes.c_char_p, ctypes.c_size_t, ctypes.c_int64,
                             ctypes.POINTER(ctypes.c_char))
        self.run.restype = ctypes.c_int64
        self.library = library
        self.handle = library.prague_vm_create()
        if not self.handle:
            raise RuntimeError("Guillotine EVMC initialization failed")
        self.calls = 0
        self.output = ctypes.create_string_buffer(32)

    def execute(self, code, data, gas):
        left = self.run(self.handle, code, len(code), data, len(data), gas, self.output)
        if left < 0:
            raise RuntimeError("Guillotine EVMC did not complete the admitted frame")
        self.calls += 1
        return left, self.output.raw

    def close(self):
        self.library.prague_vm_destroy(self.handle)


class GuillotineComputation(PragueComputation):
    native = None

    @classmethod
    def apply_computation(cls, state, message, transaction_context, parent_computation=None):
        expected_gas = SUPPORTED.get(message.code)
        if (
            expected_gas is None
            or parent_computation is not None
            or message.depth != 0
            or message.is_create
            or message.is_delegation
            or message.is_static
            or message.code_address in cls._precompiles
            or not expected_gas <= message.gas < 1 << 63
            or cls.logger.show_debug2
        ):
            return super().apply_computation(state, message, transaction_context, parent_computation)

        with cls(state, message, transaction_context) as computation:
            computation.contracts_created = []
            left, output = cls.native.execute(message.code, message.data_as_bytes, message.gas)
            if message.gas - left != expected_gas:
                raise RuntimeError("Guillotine gas did not match the admitted frame")
            computation.extend_memory(0, len(output))
            computation.memory_write(0, len(output), output)
            computation.consume_gas(computation.get_gas_remaining() - left, "Guillotine bytecode")
            computation.output = output
            computation.code.program_counter = len(message.code)
        return computation


def make_vm(vm_type):
    chain_type = Chain.configure(vm_configuration=((0, vm_type),))
    genesis_state = {
        ACCOUNT: {"balance": 11, "nonce": 1, "storage": {7: 19}, "code": b""},
    }
    chain = chain_type.from_genesis(
        AtomicDB(), {"difficulty": 0, "gas_limit": 1_000_000, "timestamp": 1}, genesis_state
    )
    return chain.get_vm()


@contextmanager
def engines(path):
    native = Native(path)
    try:
        computation = GuillotineComputation.configure(native=native)
        state = PragueState.configure(computation_class=computation)
        replacement = PragueVM.configure(_state_class=state)
        yield make_vm(PragueVM), make_vm(replacement), native
    finally:
        native.close()


def call(vm, code, data, gas_limit):
    return vm.execute_bytecode(ACCOUNT, 0, gas_limit, ACCOUNT, ACCOUNT, 0, data, code)


def state_fingerprint(vm):
    state = vm.state
    return (state.state_root, state.get_balance(ACCOUNT), state.get_nonce(ACCOUNT),
            state.get_code(ACCOUNT), state.get_storage(ACCOUNT, 7))


def verify(vm, workload, code, data, gas_limit, initial_state):
    computation = call(vm, code, data, gas_limit)
    expected = bytes.fromhex(workload["output"])
    if (
        not computation.is_success
        or computation.output != expected
        or computation.memory_read_bytes(0, len(expected)) != expected
        or computation.get_gas_used() != workload["gas_used"]
        or computation.get_gas_refund() != 0
        or computation.get_log_entries()
        or state_fingerprint(vm) != initial_state
    ):
        raise RuntimeError(f"{workload['name']} failed output, gas, or state parity")


def measure(vm, code, data, gas_limit, batch, expected_gas):
    gas_used = 0
    start = perf_counter_ns()
    for _ in range(batch):
        gas_used += call(vm, code, data, gas_limit).get_gas_used()
    elapsed = perf_counter_ns() - start
    if gas_used != batch * expected_gas:
        raise RuntimeError("Measured calls produced a different gas total")
    return elapsed / batch


def compare(stock, replacement, native, workload, data, gas_limit, verify_only):
    code = bytes.fromhex(workload["code"])
    gas = workload["gas_used"]
    if SUPPORTED.get(code) != gas:
        raise RuntimeError(f"Unrecognized shared fixture {workload['name']}")
    initial_state = state_fingerprint(stock)
    before = native.calls
    verify(stock, workload, code, data, gas_limit, initial_state)
    verify(replacement, workload, code, data, gas_limit, initial_state)
    if native.calls != before + 1:
        raise RuntimeError("Guillotine did not execute the parity check")
    if verify_only:
        return {"workload": workload["name"], "gas_used": gas, "output": workload["output"]}

    batch = 4_000 if workload["name"] == "add-one" else 100
    candidates = (stock, replacement)
    samples = []
    for index in range(WARMUP + SAMPLES):
        order = (0, 1) if index % 2 == 0 else (1, 0)
        pair = [0.0, 0.0]
        for engine in order:
            pair[engine] = measure(candidates[engine], code, data, gas_limit, batch, gas)
        if index >= WARMUP:
            samples.append(pair)
    if native.calls != before + 1 + (WARMUP + SAMPLES) * batch:
        raise RuntimeError("Guillotine did not execute every replacement call")
    return {
        "workload": workload["name"],
        "gas_used": gas,
        "output": workload["output"],
        "batch_size": batch,
        "py_evm_ns": statistics.median(pair[0] for pair in samples),
        "guillotine_ns": statistics.median(pair[1] for pair in samples),
        "samples_ns": samples,
    }


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument("bridge", type=Path)
    parser.add_argument("evmc_library", type=Path)
    parser.add_argument("--verify", action="store_true")
    args = parser.parse_args()
    fixtures = json.loads(FIXTURES.read_text())
    data = bytes.fromhex(fixtures["calldata"])
    workloads = {workload["name"]: workload for workload in fixtures["workloads"]}
    with engines(args.bridge.resolve()) as (stock, replacement, native):
        results = [
            compare(stock, replacement, native, workloads[name], data, fixtures["gas_limit"], args.verify)
            for name in CASES
        ]
    print(json.dumps({
        "py_evm": version("py-evm"),
        "python": platform.python_version(),
        "platform": platform.platform(),
        "evmc_sha256": hashlib.sha256(args.evmc_library.read_bytes()).hexdigest(),
        "hardfork": "Prague",
        "warmup_batches_per_engine": WARMUP,
        "results": results,
    }, indent=2))


if __name__ == "__main__":
    main()
