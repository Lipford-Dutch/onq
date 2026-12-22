fn main() {
    // The bundled `onq` goes in resources/bin/ before a release build (it is
    // gitignored). Make sure the folder exists so a build without it, such as
    // `cargo test`, still finds every resource tauri.conf.json names.
    std::fs::create_dir_all("resources/bin").expect("create resources/bin");
    tauri_build::build()
}
