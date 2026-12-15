use serde_json::{Value, json};
use sha2::{Digest, Sha256};
use std::{fs, process::Command};
use tempfile::TempDir;
use uuid::Uuid;

fn repository() -> TempDir {
    let dir = tempfile::tempdir().unwrap();
    let app = dir.path().join("server");
    assert!(
        Command::new("git")
            .args(["init", "-q"])
            .arg(&app)
            .status()
            .unwrap()
            .success()
    );
    fs::write(app.join(".gitignore"), ".env\n.env.local\n").unwrap();
    dir
}

fn stopped(dir: &TempDir, args: &[&str]) -> String {
    let result = Command::new(env!("CARGO_BIN_EXE_stormedo"))
        .args(args)
        .current_dir(dir.path().join("server"))
        .env_remove("STORMEDO_TOKEN")
        .env("HOME", dir.path())
        .env("USERPROFILE", dir.path())
        .output()
        .unwrap();
    assert!(!result.status.success());
    assert!(result.stderr.is_empty());
    let report: Value = serde_json::from_slice(&result.stdout).unwrap();
    assert_eq!(report["status"], "error");
    assert!(!report.to_string().contains("fixture-private"));
    report["instruction"].as_str().unwrap().to_string()
}

#[test]
fn tracked_duplicate_and_linked_files_fail_before_approval() {
    let dir = repository();
    let app = dir.path().join("server");
    let file = app.join(".env");
    fs::write(
        &file,
        "STORMEDO_TOKEN=fixture-private\nSTORMEDO_TOKEN=other\n",
    )
    .unwrap();
    assert!(stopped(&dir, &["init"]).contains("ambiguous"));
    fs::write(&file, "STORMEDO_TOKEN=fixture-private\n").unwrap();
    let link = app.join(".env.local");
    fs::hard_link(&file, &link).unwrap();
    assert!(stopped(&dir, &["init"]).contains("untracked"));
    fs::remove_file(&link).unwrap();
    #[cfg(unix)]
    {
        std::os::unix::fs::symlink(&file, &link).unwrap();
        assert!(stopped(&dir, &["init"]).contains("untracked"));
        fs::remove_file(&link).unwrap();
    }
    assert!(
        Command::new("git")
            .args(["add", "-f", ".env"])
            .current_dir(&app)
            .status()
            .unwrap()
            .success()
    );
    assert!(stopped(&dir, &["init"]).contains("rotate"));
    assert_eq!(
        fs::read_to_string(file).unwrap(),
        "STORMEDO_TOKEN=fixture-private\n"
    );
}

#[test]
fn pending_setup_and_live_lock_block_replacement() {
    let dir = repository();
    let app = dir.path().join("server");
    let folder = dir.path().join(".stormedo");
    fs::create_dir(&folder).unwrap();
    #[cfg(unix)]
    {
        use std::os::unix::fs::PermissionsExt;
        fs::set_permissions(&folder, fs::Permissions::from_mode(0o700)).unwrap();
    }
    let cwd = fs::canonicalize(&app).unwrap();
    let cwd = cwd.to_str().unwrap().trim_start_matches(r"\\?\");
    let stem = folder.join(hex::encode(Sha256::digest(cwd.as_bytes())));
    let id = Uuid::new_v4().to_string();
    let file = stem.with_extension("json");
    fs::write(&file, json!({"id":id,"cwd":cwd}).to_string()).unwrap();
    assert!(stopped(&dir, &["init"]).contains(&id[..8]));
    let lock = fs::OpenOptions::new()
        .read(true)
        .write(true)
        .open(stem.with_extension("lock"))
        .unwrap();
    lock.try_lock().unwrap();
    assert!(stopped(&dir, &["init", "--reconciled"]).contains("active"));
    assert!(file.exists());
}

#[test]
fn test_delivery_needs_explicit_confirmation() {
    assert!(stopped(&repository(), &["test"]).contains("approval"));
}
