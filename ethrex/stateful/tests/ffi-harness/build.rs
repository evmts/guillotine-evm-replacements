fn main() {
    let bridge = std::env::var("STATEFUL_BRIDGE_OBJ")
        .expect("STATEFUL_BRIDGE_OBJ must point to compiled c-stateful bridge.o");
    println!("cargo::rerun-if-env-changed=STATEFUL_BRIDGE_OBJ");
    println!("cargo::rerun-if-changed={bridge}");
    println!("cargo::rustc-link-arg={bridge}");
}
