import assert from 'node:assert/strict'
import { cpus, platform, release } from 'node:os'
import { caller, contract, createExample, fixture, gasLimit, workloads } from './guillotine.mjs'

const data = Buffer.from(fixture.calldata, 'hex')
const checkOnly = process.argv.includes('--check')
const engines = ['stock', 'tier-1', 'tier-2']
const warmup = 1_000
const callsPerSample = 1_000
const rounds = 12
const rows = []

for (const workload of workloads) {
  const scenarios = []
  try {
    for (const mode of engines) {
      const example = await createExample(workload.name, mode)
      scenarios.push({ mode, ...example, samples: [] })
    }
    const run = async ({ vm }) => {
      const { execResult } = await vm.evm.runCall({ caller, to: contract, data, gasLimit })
      return execResult
    }
    const verify = (result) => {
      assert.equal(result.exceptionError, undefined)
      assert.equal(result.executionGasUsed, BigInt(workload.gas_used))
      assert.equal(Buffer.from(result.returnValue).toString('hex'), workload.output)
      assert.equal(result.logs?.length ?? 0, 0)
    }
    for (const scenario of scenarios) {
      verify(await run(scenario))
      for (let i = 0; i < (checkOnly ? 4 : warmup); i++) await run(scenario)
    }

    if (!checkOnly) {
      // Every engine occupies every position equally often.
      for (let round = 0; round < rounds; round++) {
        for (let offset = 0; offset < scenarios.length; offset++) {
          const scenario = scenarios[(round + offset) % scenarios.length]
          const start = process.hrtime.bigint()
          let result
          for (let i = 0; i < callsPerSample; i++) result = await run(scenario)
          const elapsed = process.hrtime.bigint() - start
          verify(result)
          scenario.samples.push(Number(elapsed) / callsPerSample)
        }
      }
    }

    const states = []
    for (const scenario of scenarios) {
      verify(await run(scenario))
      const stateRoot = Buffer.from(await scenario.vm.stateManager.getStateRoot()).toString('hex')
      states.push(stateRoot)
      const jit = await scenario.native?.getJitStats()
      if (scenario.mode === 'tier-2') {
        assert.ok(jit?.nativeFrames > 0n, `${workload.name} never ran native code`)
        assert.equal(jit.compileFailures, 0n)
      }
      rows.push({
        workload: workload.name, mode: scenario.mode, state_root: stateRoot,
        gas_used: workload.gas_used, output: workload.output,
        transport: scenario.native?.runtime, jit,
        samples_ns_per_call: scenario.samples,
      })
    }
    assert.equal(new Set(states).size, 1, `${workload.name} state roots differ`)
  } finally {
    for (const scenario of scenarios) scenario.native?.dispose()
  }
}

console.log(JSON.stringify({
  runtime: process.versions, platform: platform(), release: release(), cpu: cpus()[0]?.model,
  calls_per_sample: checkOnly ? 0 : callsPerSample, warmup_calls: checkOnly ? 4 : warmup, rows,
}, (_, value) => typeof value === 'bigint' ? value.toString() : value, 2))
