import { mock, spyOn, test } from 'bun:test'
import assert from 'node:assert/strict'
import * as fs from 'node:fs'

// Run with `bun test --isolate guillotine.test.mjs` to scope the dependency
// doubles to this file. Only createExample installs the interpreter under test.
const address = (hex) => ({ toString: () => hex })
mock.module('@ethereumjs/common', () => ({
  Common: class {}, Hardfork: { Osaka: 'osaka' }, Mainnet: {},
}))
mock.module('@ethereumjs/evm', () => ({ createEVM: async () => ({}) }))
mock.module('@ethereumjs/statemanager', () => ({
  MerkleStateManager: class {
    async putCode(to, code) { this.installed = [to.toString(), code] }
  },
}))
mock.module('@ethereumjs/util', () => ({
  createAddressFromString: address,
  equalsBytes: (a, b) => Buffer.from(a).equals(Buffer.from(b)),
}))
const createVM = mock(async (options) => options)
mock.module('@ethereumjs/vm', () => ({ createVM }))

class NativeHandle {
  calls = []
  disposals = 0
  constructor(options) { this.options = options }
  async getExecutionOptions() { return this.options }
  async setCode(to, code) { this.installed = [to, code] }
  async call(request) {
    this.calls.push(request)
    return this.reply
  }
  dispose() { this.disposals++ }
}
const createNative = mock(async (_, options) => new NativeHandle(options))
mock.module('./build/guillotine.mjs', () => ({
  Address: { fromHex: (hex) => hex },
  Bytes: { fromBytes: (bytes) => Buffer.from(bytes) },
  U256: { zero: () => 0n },
  GuillotineEvm: { create: createNative },
}))

const { createExample, fixture, workloads } = await import('./guillotine.mjs')
const contract = '0x0000000000000000000000000000000000001010'
const caller = '0x00000000000000000000000000000000000000a0'
const gasLimit = BigInt(fixture.gas_limit)
const data = Buffer.from(fixture.calldata, 'hex')
const intrinsic = 21_000n + 4n * 31n + 16n // 31 zero bytes and one nonzero byte
const names = ['add-chain-64', 'add-loop-1024']

function frame(code, input, limit) {
  return {
    depth: 0, value: 0n, to: address(contract), caller: address(caller),
    gasLimit: limit, isCreate: false, isStatic: false, gasRefund: 77n,
    code: Uint8Array.from(code), data: Uint8Array.from(input),
  }
}

const output = Uint8Array.of(0xde, 0xad) // distinguish forwarding from a fixture lookup
const log = [new Uint8Array(20), [], new Uint8Array()]
function successReply(gasLeft, bytes = output) {
  return { success: true, logs: [], gasLeft, output: { toBytes: () => bytes } }
}

test.serial('stock setup and rejected selections never allocate a native handle', async () => {
  const before = createNative.mock.calls.length
  assert.deepEqual(workloads.map(({ name }) => name), names)
  for (const mode of ['stock', 'tier-1', 'tier-2']) {
    await assert.rejects(createExample('add-one', mode), /Unknown fixture add-one/)
  }
  await assert.rejects(createExample(names[0], 'tier-0'), /Invalid engine tier-0/)
  const { vm } = await createExample(names[0])
  assert.equal(vm.evm.runInterpreter, undefined)
  assert.equal(createNative.mock.calls.length, before)
})

test.serial('a JIT mode mismatch releases the handle before installing code', async () => {
  for (const mode of ['tier-1', 'tier-2']) {
    const handle = new NativeHandle({ enableJit: mode === 'tier-1' })
    createNative.mockResolvedValueOnce(handle)
    await assert.rejects(createExample(names[0], mode), /Cannot configure engine/)
    assert.equal(handle.installed, undefined)
    assert.equal(handle.disposals, 1)
  }
})

test.serial('a host VM setup failure releases the initialized handle and propagates the cause', async () => {
  const handle = new NativeHandle({ enableJit: true })
  const failure = new Error('host setup failed')
  createNative.mockResolvedValueOnce(handle)
  createVM.mockRejectedValueOnce(failure)
  await assert.rejects(createExample(names[0], 'tier-2'), (error) => error === failure)
  assert.equal(handle.disposals, 1)
})

test.serial('calldata determines both the strict gas floor and the native allowance', async () => {
  // The adapter reads once at module initialization. Give each import a
  // fresh fixture without modifying the on-disk Osaka workloads.
  const chain = fixture.workloads.find(({ name }) => name === 'add-chain-64')
  const candidates = Array.from({ length: 98 }, (_, gas_used) => ({ gas_used }))
  candidates.push(chain)
  const read = spyOn(fs, 'readFileSync')
  try {
    for (let length = 0; length <= 4; length++) {
      for (let mask = 0; mask < 2 ** length; mask++) {
        const bytes = Buffer.alloc(length)
        for (let i = 0; i < length; i++) {
          if (mask & (1 << i)) bytes[i] = 255
        }
        const calldata = bytes.toString('hex')
        read.mockReturnValueOnce(JSON.stringify({ calldata, gas_limit: 1000, workloads: candidates }))
        const adapter = await import(`./guillotine.mjs?calldata=${calldata}`)

        // Model the extra cost directly per byte: 10 - 4 for a zero,
        // 40 - 16 otherwise. Gas 0..97 includes the largest premium + 1.
        const nonzero = bytes.filter(Boolean).length
        const premium = 6 * (length - nonzero) + 24 * nonzero
        assert.deepEqual(adapter.workloads, candidates.slice(premium + 1), `calldata 0x${calldata}`)

        // The chain fits every floor here. Only ordinary intrinsic gas
        // should be added to the frame limit, even for all-nonzero data.
        const { vm, native } = await adapter.createExample(chain.name, 'tier-1')
        native.reply = successReply(1000n - BigInt(chain.gas_used))
        await vm.evm.runInterpreter(frame(Buffer.from(chain.code, 'hex'), bytes, 1000n))
        const allowance = 21_000 + 4 * (length - nonzero) + 16 * nonzero
        assert.equal(native.calls[0].gas, BigInt(1000 + allowance), `calldata 0x${calldata}`)
        assert.deepEqual(native.calls[0].input, bytes)
      }
    }
  } finally {
    read.mockRestore()
  }
})

function flipLastByte(bytes) {
  const copy = Uint8Array.from(bytes)
  copy[copy.length - 1] ^= 1
  return copy
}

for (const name of names) {
  const entry = fixture.workloads.find((workload) => workload.name === name)
  const code = Buffer.from(entry.code, 'hex')
  const used = BigInt(entry.gas_used)
  const message = frame(code, data, gasLimit)
  const reply = successReply(gasLimit - used)

  for (const mode of ['tier-1', 'tier-2']) {
    test(`${name} ${mode} forwards only the unmodified frame across all 1,024 combinations`, async () => {
      const { vm, native } = await createExample(name, mode)
      assert.deepEqual(vm.stateManager.installed, [contract, code])
      assert.deepEqual(native.installed, [contract, code])
      assert.equal(native.options.enableJit, mode === 'tier-2')
      assert.equal(native.disposals, 0)
      native.reply = reply

      // Each bit independently substitutes one invalid field. Only the
      // empty subset represents the registered call.
      const changes = Object.entries({
        depth: 1, value: 1n, to: address(caller), caller: address(contract),
        gasLimit: gasLimit - 1n, isCreate: true, isStatic: true,
        code: flipLastByte(code), data: flipLastByte(data), initialLogs: [log],
      })
      for (let mask = 0; mask < 2 ** changes.length; mask++) {
        const edits = changes.filter((_, bit) => mask & (1 << bit))
        const { initialLogs = [], ...fields } = Object.fromEntries(edits)
        const run = () => vm.evm.runInterpreter({ ...message, ...fields }, { initialLogs })
        const label = edits.map(([key]) => key).join(', ')
        if (mask === 0) {
          assert.deepEqual(await run(), {
            executionGasUsed: used, gas: gasLimit - used, gasRefund: 77n, returnValue: output,
          })
          assert.deepEqual(native.calls, [{
            caller, to: contract, gas: gasLimit + intrinsic, value: 0n, input: data,
          }])
        } else {
          await assert.rejects(run, /outside this example’s fixture contract/, label)
          assert.equal(native.calls.length, 1, label)
        }
      }
    })
  }

  test(`${name} rejects malformed frames before calling the native handle`, async () => {
    const { vm, native } = await createExample(name, 'tier-2')
    native.reply = reply
    for (const fields of [
      { to: undefined }, { caller: undefined }, { gasLimit: gasLimit + 1n },
      { code: Array.from(code) }, { code: code.subarray(1) }, { data: data.subarray(1) },
    ]) {
      await assert.rejects(
        vm.evm.runInterpreter({ ...message, ...fields }),
        /outside this example’s fixture contract/,
        Object.keys(fields)[0],
      )
    }
    assert.equal(native.calls.length, 0)
  })

  test(`${name} checks success, logs and both sides of exact frame gas on each call`, async () => {
    const { vm, native } = await createExample(name, 'tier-1')
    native.reply = successReply(reply.gasLeft, new Uint8Array())
    const first = await vm.evm.runInterpreter({ ...message, gasRefund: 0n })
    assert.equal(first.gasRefund, 0n)
    assert.equal(first.returnValue.length, 0)
    for (const success of [false, true]) {
      for (const logs of [[log], []]) {
        for (const delta of [-1n, 1n, 0n]) {
          native.reply = { ...reply, success, logs, gasLeft: reply.gasLeft + delta }
          const run = () => vm.evm.runInterpreter(message)
          if (!success || logs.length) {
            await assert.rejects(run, /Native fixture execution failed/)
          } else if (delta !== 0n) {
            await assert.rejects(run, /Native frame gas mismatch/)
          } else {
            const result = await run()
            assert.equal(result.executionGasUsed, used)
            assert.equal(result.gasRefund, message.gasRefund)
            assert.deepEqual(result.returnValue, output)
          }
        }
      }
    }
    assert.equal(native.calls.length, 13)
  })
}
