use bytes::Bytes;
use ethrex_levm::{
    call_frame::CallFrame,
    errors::{InternalError, VMError},
};
use std::{ffi::c_void, ptr::NonNull};

unsafe extern "C" {
    fn guillotine_init();
    fn example_create(code: *const u8, len: usize, jit: bool) -> *mut c_void;
    fn example_destroy(vm: *mut c_void);
    fn example_execute(
        vm: *mut c_void,
        input: *const u8,
        input_len: usize,
        gas: u64,
        output: *mut u8,
        gas_left: *mut u64,
    ) -> bool;
    fn example_verify_jit(vm: *mut c_void) -> bool;
}

pub struct Native(NonNull<c_void>);

impl Native {
    pub fn init() {
        // Called once at process startup, before creating either engine.
        unsafe { guillotine_init() }
    }

    pub fn new(code: &[u8], jit: bool) -> Result<Self, Box<dyn std::error::Error>> {
        // The shim copies code into the new handle before returning.
        let handle = unsafe { example_create(code.as_ptr(), code.len(), jit) };
        Ok(Self(
            NonNull::new(handle).ok_or("could not configure native engine")?,
        ))
    }

    pub fn run(
        &mut self,
        frame: &CallFrame,
        code: &[u8],
        expected_gas: u64,
        expected: &[u8],
    ) -> Result<(u64, Bytes), VMError> {
        if frame.bytecode.code() != code {
            return Err(InternalError::Custom("unregistered fixture frame".into()).into());
        }
        let gas = u64::try_from(frame.gas_remaining).map_err(|_| InternalError::TypeConversion)?;
        let mut output = [0; 32];
        let mut gas_left = 0;
        // The shim borrows these buffers through the call and frees its native result.
        let success = frame.calldata.with_slice(|input| {
            let tokens: u64 = input
                .iter()
                .map(|byte| if *byte == 0 { 1 } else { 4 })
                .sum();
            let intrinsic = 21_000 + 4 * tokens;
            let floor = 21_000 + 10 * tokens;
            if intrinsic + expected_gas <= floor {
                return false;
            }
            let Some(total_gas) = gas.checked_add(intrinsic) else {
                return false;
            };
            unsafe {
                example_execute(
                    self.0.as_ptr(),
                    input.as_ptr(),
                    input.len(),
                    total_gas,
                    output.as_mut_ptr(),
                    &mut gas_left,
                )
            }
        })?;
        if !success || gas.checked_sub(gas_left) != Some(expected_gas) || output != expected {
            return Err(
                InternalError::Custom("Guillotine result failed fixture parity".into()).into(),
            );
        }
        Ok((gas_left, Bytes::copy_from_slice(&output)))
    }

    pub fn verify_jit(&self) -> bool {
        // The handle remains live until Drop.
        unsafe { example_verify_jit(self.0.as_ptr()) }
    }
}

impl Drop for Native {
    fn drop(&mut self) {
        // The handle is uniquely owned and released once.
        unsafe { example_destroy(self.0.as_ptr()) }
    }
}
