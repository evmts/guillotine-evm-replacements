// SPDX-License-Identifier: MIT
pragma solidity 0.8.34;

contract ComputeTest {
    // 1,024 increments of the input word. The fixture is shared with the Reth example.
    bytes private constant RUNTIME = hex"5f356104005b90600101906001900380600557505f5260205ff3";
    address private target;

    function setUp() public {
        bytes memory initcode = bytes.concat(hex"601a600a5f39601a5ff3", RUNTIME);
        address deployed;
        assembly ("memory-safe") {
            deployed := create(0, add(initcode, 32), mload(initcode))
        }
        require(deployed != address(0) && deployed.code.length == RUNTIME.length);
        target = deployed;
    }

    function test_compute() public view {
        address callee = target;
        for (uint256 input = 0; input < 4096; ++input) {
            uint256 gasUsed;
            uint256 output;
            assembly ("memory-safe") {
                mstore(0, input)
                let beforeGas := gas()
                if iszero(staticcall(100000, callee, 0, 32, 0, 32)) { revert(0, 0) }
                gasUsed := sub(beforeGas, gas())
                output := mload(0)
            }
            require(output == input + 1024);
            require(gasUsed > 38935 && gasUsed < 41935);
        }
    }
}
