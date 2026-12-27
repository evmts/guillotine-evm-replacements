use std::{env, path::PathBuf};

fn main() {
    println!("cargo:rerun-if-changed=native.c");
    println!("cargo:rerun-if-env-changed=GUILLOTINE_INCLUDE");
    println!("cargo:rerun-if-env-changed=GUILLOTINE_LIB_DIR");
    let include = PathBuf::from(env::var_os("GUILLOTINE_INCLUDE").expect("set GUILLOTINE_INCLUDE"));
    println!("cargo:rerun-if-changed={}", include.display());
    let lib = env::var("GUILLOTINE_LIB_DIR").expect("set GUILLOTINE_LIB_DIR");
    cc::Build::new()
        .include(include)
        .file("native.c")
        .warnings_into_errors(true)
        .compile("guillotine_example");
    println!("cargo:rustc-link-search=native={lib}");
    println!("cargo:rustc-link-lib=dylib=guillotine_ffi");
}
