fn main() {
    println!("cargo:rerun-if-env-changed=OPENSHELL_VM_RUNTIME_COMPRESSED_DIR");
    println!(
        "cargo:rustc-env=KUBE_VM_RUNTIME_EMBEDDED={}",
        if std::env::var_os("OPENSHELL_VM_RUNTIME_COMPRESSED_DIR").is_some() {
            "1"
        } else {
            "0"
        }
    );
}
