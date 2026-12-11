import { readFileSync } from 'node:fs'
import { Common, Hardfork, Mainnet } from '@ethereumjs/common'
import { createEVM } from '@ethereumjs/evm'
import { MerkleStateManager } from '@ethereumjs/statemanager'
import { createAddressFromString, equalsBytes } from '@ethereumjs/util'
import { createVM } from '@ethereumjs/vm'
import { Address, Bytes, GuillotineEvm, U256 } from './build/guillotine.mjs'

export const contract = createAddressFromString('0x0000000000000000000000000000000000001010')
export const caller = createAddressFromString('0x00000000000000000000000000000000000000a0')
const contractHex = contract.toString()
const callerHex = caller.toString()
export const fixture = JSON.parse(readFileSync(new URL('../fixtures/osaka.json', import.meta.url)))
export const gasLimit = BigInt(fixture.gas_limit)
const calldata = Buffer.from(fixture.calldata, 'hex')
const calldataTokens = calldata.reduce((tokens, byte) => tokens + (byte === 0 ? 1n : 4n), 0n)
const intrinsicGas = 21_000n + 4n * calldataTokens
const floorGas = 21_000n + 10n * calldataTokens
export const workloads = fixture.workloads.filter((entry) => BigInt(entry.gas_used) + intrinsicGas > floorGas)

// This example accepts exactly one registered, stateless fixture. EthereumJS
// still owns the call envelope, state manager and journal. The native VM owns
// a separate copy of the runtime code and never sees the EthereumJS state.
export async function createExample(workload, mode = 'stock') {
  if (!['stock', 'tier-1', 'tier-2'].includes(mode)) throw new Error(`Invalid engine ${mode}`)
  const entry = workloads.find(({ name }) => name === workload)
  if (!entry) throw new Error(`Unknown fixture ${workload}`)
  const code = Buffer.from(entry.code, 'hex')
  const common = new Common({ chain: Mainnet, hardfork: Hardfork.Osaka })
  const stateManager = new MerkleStateManager({ common })
  const evm = await createEVM({ common, stateManager })
  await stateManager.putCode(contract, code)
  if (mode === 'stock') return { vm: await createVM({ common, evm, stateManager }) }

  const native = await GuillotineEvm.create({}, {
    enableFusion: true,
    enableColdTier0: false,
    enableJit: mode === 'tier-2',
    jitHotThreshold: 2,
  })
  try {
    const options = await native.getExecutionOptions()
    if (options.enableJit !== (mode === 'tier-2')) throw new Error(`Cannot configure engine ${mode}`)
    const nativeContract = Address.fromHex(contractHex)
    const nativeCaller = Address.fromHex(callerHex)
    await native.setCode(nativeContract, Bytes.fromBytes(code))

    evm.runInterpreter = async (message, opts) => {
      if (message.depth !== 0 || message.value !== 0n || message.to?.toString() !== contractHex ||
          message.caller?.toString() !== callerHex || message.gasLimit !== gasLimit ||
          message.isCreate || message.isStatic || opts?.initialLogs?.length ||
          !(message.code instanceof Uint8Array) || !equalsBytes(message.code, code) ||
          !equalsBytes(message.data, calldata)) {
        throw new Error('Message is outside this example’s fixture contract')
      }

      const result = await native.call({
        caller: nativeCaller, to: nativeContract, gas: message.gasLimit + intrinsicGas,
        value: U256.zero(), input: Bytes.fromBytes(message.data),
      })
      if (!result.success || result.logs.length !== 0) throw new Error('Native fixture execution failed')
      if (message.gasLimit - result.gasLeft !== BigInt(entry.gas_used)) {
        throw new Error(`Native frame gas mismatch for ${workload}`)
      }
      return {
        executionGasUsed: message.gasLimit - result.gasLeft,
        gas: result.gasLeft,
        gasRefund: message.gasRefund,
        returnValue: result.output.toBytes(),
      }
    }

    return { vm: await createVM({ common, evm, stateManager }), native }
  } catch (error) {
    native.dispose()
    throw error
  }
}
