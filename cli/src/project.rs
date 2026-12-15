use crate::{KEYS, Result};
use serde_json::{Value, json};
use sha2::{Digest, Sha256};
use std::{
    env,
    fs::{self, File, OpenOptions},
    io::{ErrorKind, Read, Write},
    path::{Path, PathBuf},
    process::Command,
};
use tempfile::NamedTempFile;
use uuid::Uuid;

const UNSAFE: &str = "Use a writable, untracked .env or .env.local file ignored by Git in your server directory. For manual setup visit https://app.stormedo.com/dashboard/api-keys.";
const CONFLICT: &str =
    "Resolve ambiguous STORMEDO_TOKEN settings before continuing. No files changed.";
const STATE: &str =
    "Check permissions and incomplete setup records in your private ~/.stormedo directory.";
const LIMIT: u64 = 1024 * 1024;

#[derive(PartialEq)]
pub struct Project {
    pub path: String,
    pub key: Option<String>,
    content: Option<String>,
}

fn git(args: &[&str]) -> Result<String> {
    let output = Command::new("git")
        .args(args)
        .output()
        .map_err(|_| UNSAFE)?;
    if !output.status.success() {
        return Err(UNSAFE.into());
    }
    Ok(String::from_utf8(output.stdout)
        .map_err(|_| UNSAFE)?
        .trim_end()
        .to_string())
}

fn safe(path: &str) -> bool {
    // check-ignore excludes tracked files unless --no-index is supplied.
    git(&["ls-files", "--", path]).is_ok_and(|v| v.is_empty())
        && git(&["check-ignore", "-q", "--", path]).is_ok()
}

#[cfg(windows)]
fn single_link(file: &File) -> bool {
    use std::os::windows::io::AsRawHandle;
    use windows_sys::Win32::Storage::FileSystem::{
        BY_HANDLE_FILE_INFORMATION, GetFileInformationByHandle,
    };
    let mut info = BY_HANDLE_FILE_INFORMATION::default();
    // The file owns the handle for this call, and info is writable.
    unsafe {
        GetFileInformationByHandle(file.as_raw_handle(), &mut info) != 0 && info.nNumberOfLinks == 1
    }
}

fn read(path: &Path) -> Result<Option<String>> {
    let meta = match path.symlink_metadata() {
        Ok(meta) => meta,
        Err(e) if e.kind() == ErrorKind::NotFound => return Ok(None),
        _ => return Err(UNSAFE.into()),
    };
    if !meta.is_file() || meta.len() > LIMIT {
        return Err(UNSAFE.into());
    }
    let mut options = OpenOptions::new();
    options.read(true);
    #[cfg(unix)]
    {
        use std::os::unix::fs::OpenOptionsExt;
        options.custom_flags(rustix::fs::OFlags::NOFOLLOW.bits() as i32);
    }
    let file = options.open(path).map_err(|_| UNSAFE)?;
    #[cfg(unix)]
    {
        use std::os::unix::fs::MetadataExt;
        if file.metadata().map_err(|_| UNSAFE)?.nlink() != 1 {
            return Err(UNSAFE.into());
        }
    }
    #[cfg(windows)]
    if !single_link(&file) {
        return Err(UNSAFE.into());
    }
    let mut text = String::new();
    file.take(LIMIT + 1)
        .read_to_string(&mut text)
        .map_err(|_| UNSAFE)?;
    if text.len() as u64 > LIMIT || text.contains('\0') {
        return Err(UNSAFE.into());
    }
    Ok(Some(text))
}

fn key_in(text: &str) -> Result<Option<String>> {
    let mut key = None;
    for item in dotenvy::from_read_iter(text.trim_start_matches('\u{feff}').as_bytes()) {
        let (name, value) = item.map_err(|_| CONFLICT)?;
        if name == "STORMEDO_TOKEN" && key.replace(value).is_some() {
            return Err(CONFLICT.into());
        }
    }
    Ok(key)
}

fn preferred(target: Option<&str>) -> Result<&str> {
    let package = match read(Path::new("package.json"))? {
        Some(text) => {
            serde_json::from_str::<Value>(&text).map_err(|_| "Check the server package.json.")?
        }
        None => Value::Null,
    };
    let has = |name: &str| {
        package["dependencies"].get(name).is_some()
            || package["devDependencies"].get(name).is_some()
    };
    let server = ["next", "nuxt", "@sveltejs/kit", "express", "fastify"]
        .iter()
        .any(|name| has(name));
    if has("react-scripts") || (has("vite") && !server) {
        return Err(
            "Run setup in the server application. Never expose STORMEDO_TOKEN to browser code."
                .into(),
        );
    }
    if package.get("workspaces").is_some() && !server {
        return Err("Select a server application directory inside this workspace first.".into());
    }
    Ok(target.unwrap_or(if has("next") { ".env.local" } else { ".env" }))
}

pub fn inspect(target: Option<&str>) -> Result<Project> {
    if let Some(key) = env::var_os("STORMEDO_TOKEN") {
        return Ok(Project {
            path: "environment".into(),
            key: Some(key.into_string().map_err(|_| CONFLICT)?),
            content: None,
        });
    }
    let mut files = Vec::new();
    for path in [".env.local", ".env"] {
        let content = read(Path::new(path))?;
        let key = key_in(content.as_deref().unwrap_or_default())?;
        files.push(Project {
            path: path.into(),
            key,
            content,
        });
    }
    if let Some(index) = files.iter().position(|file| file.key.is_some()) {
        let current = files.remove(index);
        if files.iter().any(|file| file.key.is_some())
            || target.is_some_and(|path| path != current.path)
        {
            return Err(CONFLICT.into());
        }
        if !safe(&current.path) {
            return Err(format!(
                "Check Git history and rotate exposed keys. {UNSAFE}"
            ));
        }
        return Ok(current);
    }
    let preferred = preferred(target)?;
    files.sort_by_key(|file| file.path != preferred);
    let file = files
        .into_iter()
        .find(|file| (target.is_none() || file.path == preferred) && safe(&file.path))
        .ok_or(UNSAFE)?;
    if file.content.is_some() {
        OpenOptions::new()
            .write(true)
            .open(&file.path)
            .map_err(|_| UNSAFE)?;
    }
    // Verify both directories are writable before approval. Never stage a secret in the worktree.
    NamedTempFile::new_in(".").map_err(|_| UNSAFE)?;
    staging_file()?;
    Ok(file)
}

fn staging_file() -> Result<NamedTempFile> {
    let dir = git(&["rev-parse", "--absolute-git-dir"])?;
    let temp = NamedTempFile::new_in(dir).map_err(|_| UNSAFE)?;
    #[cfg(unix)]
    {
        use std::os::unix::fs::MetadataExt;
        if temp.as_file().metadata().map_err(|_| UNSAFE)?.dev()
            != fs::metadata(".").map_err(|_| UNSAFE)?.dev()
        {
            return Err(UNSAFE.into());
        }
    }
    Ok(temp)
}

impl Project {
    pub fn install(&self, key: &str) -> Result<()> {
        let mut text = self.content.clone().unwrap_or_default();
        let newline = if text.contains("\r\n") { "\r\n" } else { "\n" };
        if !text.is_empty() && !text.ends_with('\n') {
            text.push_str(newline)
        }
        text.push_str(&format!("STORMEDO_TOKEN={key}{newline}"));
        if key_in(&text)?.as_deref() != Some(key) || text.len() as u64 > LIMIT {
            return Err(CONFLICT.into());
        }
        let mut temp = staging_file()?;
        temp.write_all(text.as_bytes()).map_err(|_| UNSAFE)?;
        temp.as_file().sync_all().map_err(|_| UNSAFE)?;
        if &inspect(Some(&self.path))? != self {
            return Err(CONFLICT.into());
        }
        if self.content.is_none() {
            temp.persist_noclobber(&self.path).map_err(|_| UNSAFE)?;
        } else {
            temp.persist(&self.path).map_err(|_| UNSAFE)?;
        }
        Ok(())
    }
}

pub struct Pending {
    pub id: Uuid,
    path: PathBuf,
    _lock: File,
}

impl Pending {
    pub fn lock(reconciled: bool) -> Result<Self> {
        let home = env::home_dir()
            .ok_or(STATE)?
            .canonicalize()
            .map_err(|_| STATE)?;
        let folder = home.join(".stormedo");
        let root = PathBuf::from(git(&["rev-parse", "--show-toplevel"])?)
            .canonicalize()
            .map_err(|_| STATE)?;
        if folder.starts_with(root) {
            return Err(STATE.into());
        }
        #[cfg(unix)]
        let builder = {
            let mut builder = fs::DirBuilder::new();
            use std::os::unix::fs::DirBuilderExt;
            builder.mode(0o700);
            builder
        };
        #[cfg(not(unix))]
        let builder = fs::DirBuilder::new();
        if let Err(e) = builder.create(&folder)
            && e.kind() != ErrorKind::AlreadyExists
        {
            return Err(STATE.into());
        }
        let meta = folder.symlink_metadata().map_err(|_| STATE)?;
        if !meta.is_dir() || folder.canonicalize().map_err(|_| STATE)? != folder {
            return Err(STATE.into());
        }
        #[cfg(unix)]
        {
            use std::os::unix::fs::MetadataExt;
            if meta.mode() & 0o077 != 0 || meta.uid() != rustix::process::geteuid().as_raw() {
                return Err(STATE.into());
            }
        }
        let cwd = env::current_dir().map_err(|_| STATE)?;
        let stem = folder.join(hex::encode(Sha256::digest(
            cwd.to_str().ok_or(STATE)?.as_bytes(),
        )));
        let lock = OpenOptions::new()
            .create(true)
            .read(true)
            .write(true)
            .truncate(false)
            .open(stem.with_extension("lock"))
            .map_err(|_| STATE)?;
        lock.try_lock()
            .map_err(|_| "Another setup process is active.")?;
        let mut pending = Self {
            id: Uuid::new_v4(),
            path: stem.with_extension("json"),
            _lock: lock,
        };
        if let Some(old) = read(&pending.path)? {
            let record: Value = serde_json::from_str(&old).map_err(|_| STATE)?;
            let id = Uuid::parse_str(record["id"].as_str().ok_or(STATE)?).map_err(|_| STATE)?;
            if !reconciled {
                pending.id = id;
                return Err(pending.recovery());
            }
            pending.clear()?;
        }
        Ok(pending)
    }

    pub fn start(&self) -> Result<()> {
        let mut file =
            NamedTempFile::new_in(self.path.parent().ok_or(STATE)?).map_err(|_| STATE)?;
        let record = json!({"id":self.id.to_string(),"cwd":env::current_dir().map_err(|_|STATE)?});
        file.write_all(record.to_string().as_bytes())
            .map_err(|_| STATE)?;
        file.as_file().sync_all().map_err(|_| STATE)?;
        file.persist_noclobber(&self.path).map_err(|_| STATE)?;
        Ok(())
    }

    pub fn clear(&self) -> Result<()> {
        fs::remove_file(&self.path).map_err(|_| STATE.into())
    }
    pub fn recovery(&self) -> String {
        format!(
            "Check for Stormedo CLI · {} under {KEYS}. Recover it in server configuration or revoke it there. Only after confirming no active key remains, run init --reconciled to start a new approval.",
            &self.id.to_string()[..8]
        )
    }
}
