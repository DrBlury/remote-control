//! File-system operations and file transfers.

use std::fs;
use std::io::{self, Read, Write};
use std::path::{Component, Path, PathBuf};
use std::sync::atomic::{AtomicU64, Ordering};
use std::time::SystemTime;

use anyhow::Result;
use chrono::{DateTime, Datelike, Timelike, Utc};
use serde::{Deserialize, Serialize};
use serde_json::{Value, json};
use tokio::io::{AsyncReadExt, AsyncWriteExt};
use tokio_util::sync::CancellationToken;

use super::{CHUNK_SIZE, FrameSender, Inbound, SessionIo};

/// Listings stop after this many entries.
const MAX_ENTRIES: usize = 20_000;

/// A failed operation, reported to the operator.
#[derive(Debug, Clone, PartialEq, Eq)]
pub struct FileError {
    pub code: &'static str,
    pub message: String,
}

impl FileError {
    fn new(code: &'static str, message: impl Into<String>) -> Self {
        Self {
            code,
            message: message.into(),
        }
    }

    pub(crate) fn internal() -> Self {
        Self::new("io", "the file operation failed unexpectedly")
    }

    pub(crate) fn disabled() -> Self {
        Self::new("unsupported", "file access is disabled on this agent")
    }

    fn invalid(message: impl Into<String>) -> Self {
        Self::new("invalid_argument", message)
    }

    fn io(path: &Path, err: io::Error) -> Self {
        let code = match err.kind() {
            io::ErrorKind::NotFound => "not_found",
            io::ErrorKind::PermissionDenied => "permission_denied",
            io::ErrorKind::AlreadyExists => "already_exists",
            io::ErrorKind::InvalidInput | io::ErrorKind::InvalidFilename => "invalid_argument",
            io::ErrorKind::NotADirectory | io::ErrorKind::IsADirectory => "invalid_argument",
            io::ErrorKind::DirectoryNotEmpty => "already_exists",
            _ => "io",
        };
        let reason = match err.kind() {
            io::ErrorKind::NotFound => "no such file or directory".to_string(),
            io::ErrorKind::PermissionDenied => "permission denied".to_string(),
            io::ErrorKind::AlreadyExists => "already exists".to_string(),
            _ => err.to_string(),
        };
        Self::new(code, format!("{}: {reason}", show_path(path)))
    }
}

type FileResult<T> = std::result::Result<T, FileError>;

fn parse<T: for<'de> Deserialize<'de>>(params: &str) -> FileResult<T> {
    super::parse_params(params).map_err(FileError::invalid)
}

/// Runs a file request. Blocking: call it from `spawn_blocking`.
pub fn handle_request(op: &str, params: &str) -> FileResult<Value> {
    match op {
        "list" => list(parse(params)?),
        "stat" => stat(parse(params)?),
        "mkdir" => mkdir(parse(params)?),
        "rename" => rename(parse(params)?),
        "move" => transfer(parse(params)?, Transfer::Move),
        "copy" => transfer(parse(params)?, Transfer::Copy),
        "delete" => delete(parse(params)?),
        _ => Err(FileError::new(
            "unsupported",
            format!("unknown file operation {op:?}"),
        )),
    }
}

/// An absolute path from the operator. Relative paths are refused because
/// they would depend on the agent's working directory.
fn absolute(raw: &str) -> FileResult<PathBuf> {
    let path = PathBuf::from(raw.trim());
    if raw.trim().is_empty() {
        return Err(FileError::invalid("path is required"));
    }
    if !path.is_absolute() {
        return Err(FileError::invalid(format!("{raw}: path must be absolute")));
    }
    Ok(path)
}

/// Shows paths without Windows' verbatim `\\?\` prefix.
fn show_path(path: &Path) -> String {
    let text = path.to_string_lossy();
    match text.strip_prefix(r"\\?\") {
        Some(rest) if !rest.starts_with("UNC\\") => rest.to_string(),
        _ => text.into_owned(),
    }
}

fn is_root(path: &Path) -> bool {
    path.parent().is_none()
}

pub(crate) fn home_dir() -> PathBuf {
    if let Some(home) = super::terminal::home_dir() {
        return home;
    }
    #[cfg(unix)]
    {
        // SAFETY: getpwuid returns a pointer to static storage or null.
        unsafe {
            let pw = libc::getpwuid(libc::getuid());
            if !pw.is_null() && !(*pw).pw_dir.is_null() {
                let dir = std::ffi::CStr::from_ptr((*pw).pw_dir);
                return PathBuf::from(dir.to_string_lossy().into_owned());
            }
        }
    }
    PathBuf::from(std::path::MAIN_SEPARATOR_STR)
}

fn roots() -> Vec<String> {
    #[cfg(windows)]
    {
        (b'A'..=b'Z')
            .map(|letter| format!("{}:\\", letter as char))
            .filter(|root| Path::new(root).exists())
            .collect()
    }
    #[cfg(not(windows))]
    {
        vec!["/".to_string()]
    }
}

#[derive(Debug, Serialize)]
pub struct Entry {
    name: String,
    path: String,
    kind: &'static str,
    size: u64,
    #[serde(skip_serializing_if = "Option::is_none")]
    modified: Option<DateTime<Utc>>,
    #[serde(skip_serializing_if = "Option::is_none")]
    mode: Option<String>,
    hidden: bool,
    /// For symbolic links: what the link points to.
    #[serde(skip_serializing_if = "Option::is_none")]
    target_kind: Option<&'static str>,
    #[serde(skip_serializing_if = "Option::is_none")]
    link_target: Option<String>,
}

fn kind_of(file_type: fs::FileType) -> &'static str {
    if file_type.is_symlink() {
        "symlink"
    } else if file_type.is_dir() {
        "dir"
    } else if file_type.is_file() {
        "file"
    } else {
        "other"
    }
}

#[cfg(unix)]
fn mode_string(meta: &fs::Metadata) -> Option<String> {
    use std::os::unix::fs::PermissionsExt;
    let mode = meta.permissions().mode();
    let flags = [
        (0o400, 'r'),
        (0o200, 'w'),
        (0o100, 'x'),
        (0o040, 'r'),
        (0o020, 'w'),
        (0o010, 'x'),
        (0o004, 'r'),
        (0o002, 'w'),
        (0o001, 'x'),
    ];
    Some(
        flags
            .iter()
            .map(|(bit, c)| if mode & bit != 0 { *c } else { '-' })
            .collect(),
    )
}

#[cfg(not(unix))]
fn mode_string(meta: &fs::Metadata) -> Option<String> {
    Some(
        if meta.permissions().readonly() {
            "r-"
        } else {
            "rw"
        }
        .to_string(),
    )
}

fn is_hidden(name: &str, meta: &fs::Metadata) -> bool {
    #[cfg(windows)]
    {
        use std::os::windows::fs::MetadataExt;
        const FILE_ATTRIBUTE_HIDDEN: u32 = 0x2;
        if meta.file_attributes() & FILE_ATTRIBUTE_HIDDEN != 0 {
            return true;
        }
    }
    let _ = meta;
    name.starts_with('.')
}

fn describe(path: &Path, name: String) -> FileResult<Entry> {
    let meta = fs::symlink_metadata(path).map_err(|err| FileError::io(path, err))?;
    let kind = kind_of(meta.file_type());
    let (target_kind, link_target, size) = if kind == "symlink" {
        let target = fs::read_link(path).ok().map(|t| show_path(&t));
        match fs::metadata(path) {
            Ok(target_meta) => (
                Some(kind_of(target_meta.file_type())),
                target,
                if target_meta.is_file() {
                    target_meta.len()
                } else {
                    0
                },
            ),
            Err(_) => (Some("missing"), target, 0),
        }
    } else {
        (None, None, if meta.is_file() { meta.len() } else { 0 })
    };
    Ok(Entry {
        hidden: is_hidden(&name, &meta),
        path: show_path(path),
        name,
        kind,
        size,
        modified: meta.modified().ok().map(DateTime::<Utc>::from),
        mode: mode_string(&meta),
        target_kind,
        link_target,
    })
}

#[derive(Deserialize)]
struct PathParams {
    #[serde(default)]
    path: String,
}

fn list(params: PathParams) -> FileResult<Value> {
    let requested = if params.path.trim().is_empty() {
        home_dir()
    } else {
        absolute(&params.path)?
    };
    let dir = fs::canonicalize(&requested).map_err(|err| FileError::io(&requested, err))?;
    let meta = fs::metadata(&dir).map_err(|err| FileError::io(&dir, err))?;
    if !meta.is_dir() {
        return Err(FileError::invalid(format!(
            "{}: not a directory",
            show_path(&dir)
        )));
    }

    let mut entries = Vec::new();
    let mut truncated = false;
    for entry in fs::read_dir(&dir).map_err(|err| FileError::io(&dir, err))? {
        if entries.len() >= MAX_ENTRIES {
            truncated = true;
            break;
        }
        let Ok(entry) = entry else { continue };
        let name = entry.file_name().to_string_lossy().into_owned();
        if let Ok(described) = describe(&entry.path(), name) {
            entries.push(described);
        }
    }
    entries.sort_by_cached_key(|e| e.name.to_lowercase());

    Ok(json!({
        "path": show_path(&dir),
        "parent": dir.parent().map(show_path),
        "separator": std::path::MAIN_SEPARATOR_STR,
        "home": show_path(&home_dir()),
        "roots": roots(),
        "entries": entries,
        "truncated": truncated,
    }))
}

fn stat(params: PathParams) -> FileResult<Value> {
    let path = absolute(&params.path)?;
    let name = path
        .file_name()
        .map(|n| n.to_string_lossy().into_owned())
        .unwrap_or_else(|| show_path(&path));
    Ok(json!({ "entry": describe(&path, name)? }))
}

fn mkdir(params: PathParams) -> FileResult<Value> {
    let path = absolute(&params.path)?;
    fs::create_dir(&path).map_err(|err| FileError::io(&path, err))?;
    Ok(json!({ "path": show_path(&path) }))
}

/// Checks a single file name from the operator.
fn valid_name(name: &str) -> FileResult<&str> {
    let name = name.trim();
    let mut components = Path::new(name).components();
    match (components.next(), components.next()) {
        (Some(Component::Normal(_)), None) if !name.contains(['/', '\\']) => Ok(name),
        _ => Err(FileError::invalid(format!("{name:?} is not a valid name"))),
    }
}

#[derive(Deserialize)]
struct RenameParams {
    path: String,
    name: String,
}

fn rename(params: RenameParams) -> FileResult<Value> {
    let path = absolute(&params.path)?;
    let name = valid_name(&params.name)?;
    let parent = path
        .parent()
        .ok_or_else(|| FileError::invalid("cannot rename a filesystem root"))?;
    let target = parent.join(name);
    if target == path {
        return Ok(json!({ "path": show_path(&target) }));
    }
    // fs::rename silently replaces files on Unix.
    if fs::symlink_metadata(&target).is_ok() {
        return Err(FileError::new(
            "already_exists",
            format!("{}: already exists", show_path(&target)),
        ));
    }
    fs::rename(&path, &target).map_err(|err| FileError::io(&path, err))?;
    Ok(json!({ "path": show_path(&target) }))
}

#[derive(Deserialize)]
struct TransferParams {
    paths: Vec<String>,
    destination: String,
}

#[derive(Clone, Copy, PartialEq)]
enum Transfer {
    Move,
    Copy,
}

fn transfer(params: TransferParams, mode: Transfer) -> FileResult<Value> {
    let destination = absolute(&params.destination)?;
    let meta = fs::metadata(&destination).map_err(|err| FileError::io(&destination, err))?;
    if !meta.is_dir() {
        return Err(FileError::invalid(format!(
            "{}: not a directory",
            show_path(&destination)
        )));
    }
    let destination_real = fs::canonicalize(&destination).unwrap_or(destination.clone());

    let mut results = Vec::new();
    for raw in &params.paths {
        let source = absolute(raw)?;
        let name = source
            .file_name()
            .ok_or_else(|| FileError::invalid(format!("{raw}: cannot copy or move a root")))?
            .to_owned();
        let source_meta =
            fs::symlink_metadata(&source).map_err(|err| FileError::io(&source, err))?;
        if source_meta.is_dir() {
            let source_real = fs::canonicalize(&source).unwrap_or(source.clone());
            if destination_real.starts_with(&source_real) {
                return Err(FileError::invalid(format!(
                    "{}: cannot {} a folder into itself",
                    show_path(&source),
                    if mode == Transfer::Move {
                        "move"
                    } else {
                        "copy"
                    }
                )));
            }
        }

        let mut target = destination.join(&name);
        match mode {
            Transfer::Move => {
                if source.parent() == Some(destination.as_path()) {
                    results.push(show_path(&source));
                    continue;
                }
                if fs::symlink_metadata(&target).is_ok() {
                    return Err(FileError::new(
                        "already_exists",
                        format!("{}: already exists", show_path(&target)),
                    ));
                }
                if let Err(err) = fs::rename(&source, &target) {
                    if !is_cross_device(&err) {
                        return Err(FileError::io(&source, err));
                    }
                    copy_recursive(&source, &target)?;
                    remove(&source)?;
                }
            }
            Transfer::Copy => {
                target = unique_target(&destination, &name.to_string_lossy());
                copy_recursive(&source, &target)?;
            }
        }
        results.push(show_path(&target));
    }
    Ok(json!({ "paths": results }))
}

fn is_cross_device(err: &io::Error) -> bool {
    err.kind() == io::ErrorKind::CrossesDevices
}

/// A free name in `dir`, adding " copy", " copy 2", ... before the extension.
fn unique_target(dir: &Path, name: &str) -> PathBuf {
    let candidate = dir.join(name);
    if fs::symlink_metadata(&candidate).is_err() {
        return candidate;
    }
    let (stem, ext) = match name.rfind('.') {
        Some(i) if i > 0 => (&name[..i], &name[i..]),
        _ => (name, ""),
    };
    for n in 1.. {
        let suffix = if n == 1 {
            " copy".to_string()
        } else {
            format!(" copy {n}")
        };
        let candidate = dir.join(format!("{stem}{suffix}{ext}"));
        if fs::symlink_metadata(&candidate).is_err() {
            return candidate;
        }
    }
    unreachable!()
}

fn copy_recursive(source: &Path, target: &Path) -> FileResult<()> {
    let meta = fs::symlink_metadata(source).map_err(|err| FileError::io(source, err))?;
    if meta.file_type().is_symlink() {
        #[cfg(unix)]
        {
            let link = fs::read_link(source).map_err(|err| FileError::io(source, err))?;
            std::os::unix::fs::symlink(&link, target).map_err(|err| FileError::io(target, err))?;
            return Ok(());
        }
        #[cfg(not(unix))]
        {
            fs::copy(source, target).map_err(|err| FileError::io(source, err))?;
            return Ok(());
        }
    }
    if meta.is_dir() {
        fs::create_dir(target).map_err(|err| FileError::io(target, err))?;
        for entry in fs::read_dir(source).map_err(|err| FileError::io(source, err))? {
            let entry = entry.map_err(|err| FileError::io(source, err))?;
            copy_recursive(&entry.path(), &target.join(entry.file_name()))?;
        }
        return Ok(());
    }
    fs::copy(source, target).map_err(|err| FileError::io(source, err))?;
    Ok(())
}

fn remove(path: &Path) -> FileResult<()> {
    let meta = fs::symlink_metadata(path).map_err(|err| FileError::io(path, err))?;
    let result = if meta.is_dir() {
        fs::remove_dir_all(path)
    } else {
        fs::remove_file(path)
    };
    result.map_err(|err| FileError::io(path, err))
}

#[derive(Deserialize)]
struct DeleteParams {
    paths: Vec<String>,
}

fn delete(params: DeleteParams) -> FileResult<Value> {
    let paths = params
        .paths
        .iter()
        .map(|raw| absolute(raw))
        .collect::<FileResult<Vec<_>>>()?;
    for path in &paths {
        if is_root(path) {
            return Err(FileError::invalid(format!(
                "{}: refusing to delete a filesystem root",
                show_path(path)
            )));
        }
    }
    let mut deleted = 0;
    for path in &paths {
        remove(path)?;
        deleted += 1;
    }
    Ok(json!({ "deleted": deleted }))
}

// ---- uploads ----

#[derive(Debug, Deserialize)]
pub struct UploadParams {
    path: String,
    #[serde(default)]
    overwrite: bool,
    #[serde(default)]
    mkdirs: bool,
}

static TEMP_COUNTER: AtomicU64 = AtomicU64::new(0);

fn temp_name(name: &str) -> String {
    let nanos = SystemTime::now()
        .duration_since(SystemTime::UNIX_EPOCH)
        .map(|d| d.as_nanos())
        .unwrap_or_default();
    let n = TEMP_COUNTER.fetch_add(1, Ordering::Relaxed);
    format!(
        ".{name}.upload-{:x}{:x}{n:x}",
        std::process::id(),
        nanos & 0xffff_ffff
    )
}

struct PreparedUpload {
    destination: PathBuf,
    temp: PathBuf,
    file: fs::File,
}

fn prepare_upload(params: &UploadParams) -> FileResult<PreparedUpload> {
    let destination = absolute(&params.path)?;
    let name = destination
        .file_name()
        .ok_or_else(|| FileError::invalid("the destination needs a file name"))?
        .to_string_lossy()
        .into_owned();
    let parent = destination
        .parent()
        .ok_or_else(|| FileError::invalid("the destination needs a folder"))?;
    if params.mkdirs {
        fs::create_dir_all(parent).map_err(|err| FileError::io(parent, err))?;
    }
    match fs::metadata(&destination) {
        Ok(meta) if meta.is_dir() => {
            return Err(FileError::invalid(format!(
                "{}: is a folder",
                show_path(&destination)
            )));
        }
        Ok(_) if !params.overwrite => {
            return Err(FileError::new(
                "already_exists",
                format!("{}: already exists", show_path(&destination)),
            ));
        }
        _ => {}
    }
    let temp = parent.join(temp_name(&name));
    let file = fs::File::create_new(&temp).map_err(|err| FileError::io(parent, err))?;
    Ok(PreparedUpload {
        destination,
        temp,
        file,
    })
}

/// Moves a finished upload into place. Without overwrite, a hard link makes
/// the final step fail instead of replacing a file that appeared meanwhile.
fn persist(temp: &Path, destination: &Path, overwrite: bool) -> FileResult<()> {
    if overwrite {
        return fs::rename(temp, destination).map_err(|err| FileError::io(destination, err));
    }
    match fs::hard_link(temp, destination) {
        Ok(()) => {
            let _ = fs::remove_file(temp);
            Ok(())
        }
        Err(err) if err.kind() == io::ErrorKind::AlreadyExists => {
            Err(FileError::io(destination, err))
        }
        Err(_) => {
            // The filesystem may not support hard links.
            if fs::symlink_metadata(destination).is_ok() {
                return Err(FileError::new(
                    "already_exists",
                    format!("{}: already exists", show_path(destination)),
                ));
            }
            fs::rename(temp, destination).map_err(|err| FileError::io(destination, err))
        }
    }
}

pub async fn run_upload(
    params: UploadParams,
    io: &mut SessionIo,
    cancel: CancellationToken,
) -> Result<()> {
    let prepared = {
        let params_path = params.path.clone();
        let overwrite = params.overwrite;
        let mkdirs = params.mkdirs;
        tokio::task::spawn_blocking(move || {
            prepare_upload(&UploadParams {
                path: params_path,
                overwrite,
                mkdirs,
            })
        })
        .await?
    };
    let PreparedUpload {
        destination,
        temp,
        file,
    } = match prepared {
        Ok(prepared) => prepared,
        Err(err) => {
            io.out.fail(err.code, err.message).await;
            return Ok(());
        }
    };

    let mut file = tokio::fs::File::from_std(file);
    let mut written: u64 = 0;
    let completed = loop {
        tokio::select! {
            message = io.recv() => match message {
                Some(Inbound::Data(bytes)) => {
                    if let Err(err) = file.write_all(&bytes).await {
                        let err = FileError::io(&destination, err);
                        let _ = tokio::fs::remove_file(&temp).await;
                        io.out.fail(err.code, err.message).await;
                        return Ok(());
                    }
                    written += bytes.len() as u64;
                }
                Some(Inbound::Control(_)) => {}
                Some(Inbound::End(end)) => break end.reason == "complete",
                None => break false,
            },
            _ = cancel.cancelled() => break false,
        }
    };
    if !completed {
        drop(file);
        let _ = tokio::fs::remove_file(&temp).await;
        tracing::info!(path = %show_path(&destination), "upload aborted");
        return Ok(());
    }

    let synced = async {
        file.flush().await?;
        file.sync_all().await
    }
    .await;
    drop(file);
    if let Err(err) = synced {
        let err = FileError::io(&destination, err);
        let _ = tokio::fs::remove_file(&temp).await;
        io.out.fail(err.code, err.message).await;
        return Ok(());
    }

    let overwrite = params.overwrite;
    let (temp_path, dest_path) = (temp.clone(), destination.clone());
    let persisted =
        tokio::task::spawn_blocking(move || persist(&temp_path, &dest_path, overwrite)).await?;
    if let Err(err) = persisted {
        let _ = tokio::fs::remove_file(&temp).await;
        io.out.fail(err.code, err.message).await;
        return Ok(());
    }
    tracing::info!(path = %show_path(&destination), bytes = written, "upload complete");
    io.out
        .control(&json!({ "type": "result", "path": show_path(&destination), "size": written }))
        .await;
    io.out.complete().await;
    Ok(())
}

// ---- downloads ----

#[derive(Debug, Deserialize)]
pub struct DownloadParams {
    paths: Vec<String>,
}

#[derive(Serialize)]
struct DownloadMeta<'a> {
    r#type: &'static str,
    name: &'a str,
    size: i64,
    zip: bool,
}

pub async fn run_download(
    params: DownloadParams,
    io: &mut SessionIo,
    cancel: CancellationToken,
) -> Result<()> {
    let mut paths = Vec::new();
    for raw in &params.paths {
        match absolute(raw).and_then(|path| {
            fs::symlink_metadata(&path)
                .map(|_| path.clone())
                .map_err(|err| FileError::io(&path, err))
        }) {
            Ok(path) => paths.push(path),
            Err(err) => {
                io.out.fail(err.code, err.message).await;
                return Ok(());
            }
        }
    }
    if paths.is_empty() {
        io.out.fail("invalid_argument", "nothing to download").await;
        return Ok(());
    }

    if paths.len() == 1
        && fs::metadata(&paths[0])
            .map(|m| m.is_file())
            .unwrap_or(false)
    {
        return send_file(&paths[0], io, cancel).await;
    }
    send_zip(paths, io, cancel).await
}

async fn send_file(path: &Path, io: &SessionIo, cancel: CancellationToken) -> Result<()> {
    let mut file = match tokio::fs::File::open(path).await {
        Ok(file) => file,
        Err(err) => {
            let err = FileError::io(path, err);
            io.out.fail(err.code, err.message).await;
            return Ok(());
        }
    };
    let size = file.metadata().await.map(|m| m.len() as i64).unwrap_or(-1);
    let name = path
        .file_name()
        .map(|n| n.to_string_lossy().into_owned())
        .unwrap_or_else(|| "download".into());
    if !io
        .out
        .control(&DownloadMeta {
            r#type: "meta",
            name: &name,
            size,
            zip: false,
        })
        .await
    {
        return Ok(());
    }

    let mut sent: i64 = 0;
    loop {
        let mut buf = vec![0u8; CHUNK_SIZE];
        let n = tokio::select! {
            read = file.read(&mut buf) => match read {
                Ok(n) => n,
                Err(err) => {
                    let err = FileError::io(path, err);
                    io.out.fail(err.code, err.message).await;
                    return Ok(());
                }
            },
            _ = cancel.cancelled() => return Ok(()),
        };
        if n == 0 {
            break;
        }
        buf.truncate(n);
        sent += n as i64;
        if !io.out.data(buf).await {
            return Ok(());
        }
    }
    if size >= 0 && sent != size {
        // The file changed while it was read; a mismatched length would
        // corrupt the download.
        io.out
            .fail(
                "io",
                format!("{}: file changed during download", show_path(path)),
            )
            .await;
        return Ok(());
    }
    tracing::info!(path = %show_path(path), bytes = sent, "download complete");
    io.out.complete().await;
    Ok(())
}

fn zip_name(paths: &[PathBuf]) -> String {
    let base = if paths.len() == 1 {
        paths[0]
            .file_name()
            .map(|n| n.to_string_lossy().into_owned())
    } else {
        paths[0]
            .parent()
            .and_then(|p| p.file_name())
            .map(|n| n.to_string_lossy().into_owned())
    };
    format!("{}.zip", base.unwrap_or_else(|| "download".into()))
}

async fn send_zip(paths: Vec<PathBuf>, io: &SessionIo, cancel: CancellationToken) -> Result<()> {
    let name = zip_name(&paths);
    if !io
        .out
        .control(&DownloadMeta {
            r#type: "meta",
            name: &name,
            size: -1,
            zip: true,
        })
        .await
    {
        return Ok(());
    }
    let out = io.out.clone();
    let stop = cancel.clone();
    let written = tokio::task::spawn_blocking(move || write_zip(&paths, out, stop)).await?;
    match written {
        Ok(stats) => {
            tracing::info!(
                name,
                files = stats.files,
                skipped = stats.skipped,
                "zip download complete"
            );
            io.out.complete().await;
        }
        Err(err) if err.kind() == io::ErrorKind::BrokenPipe => {}
        Err(err) => {
            io.out.fail("io", format!("create zip: {err}")).await;
        }
    }
    Ok(())
}

/// Buffers zip output into data frames.
struct FrameWriter {
    out: FrameSender,
    buf: Vec<u8>,
    cancel: CancellationToken,
}

impl FrameWriter {
    fn flush_frame(&mut self) -> io::Result<()> {
        if self.buf.is_empty() {
            return Ok(());
        }
        if self.cancel.is_cancelled() {
            return Err(io::ErrorKind::BrokenPipe.into());
        }
        let chunk = std::mem::replace(&mut self.buf, Vec::with_capacity(CHUNK_SIZE));
        if self.out.blocking_data(chunk) {
            Ok(())
        } else {
            Err(io::ErrorKind::BrokenPipe.into())
        }
    }
}

impl Write for FrameWriter {
    fn write(&mut self, data: &[u8]) -> io::Result<usize> {
        let room = CHUNK_SIZE - self.buf.len();
        let n = data.len().min(room);
        self.buf.extend_from_slice(&data[..n]);
        if self.buf.len() >= CHUNK_SIZE {
            self.flush_frame()?;
        }
        Ok(n)
    }

    fn flush(&mut self) -> io::Result<()> {
        Ok(())
    }
}

#[derive(Default)]
struct ZipStats {
    files: usize,
    skipped: usize,
}

/// Formats that do not compress further are stored as they are.
fn already_compressed(path: &Path) -> bool {
    const EXTENSIONS: &[&str] = &[
        "zip", "gz", "tgz", "bz2", "xz", "zst", "7z", "rar", "jpg", "jpeg", "png", "gif", "webp",
        "heic", "mp3", "mp4", "m4a", "mov", "mkv", "webm", "avi", "pdf", "docx", "xlsx", "pptx",
        "jar", "apk", "dmg", "iso",
    ];
    path.extension()
        .and_then(|e| e.to_str())
        .map(|e| EXTENSIONS.contains(&e.to_ascii_lowercase().as_str()))
        .unwrap_or(false)
}

fn zip_time(meta: &fs::Metadata) -> Option<zip::DateTime> {
    let modified: DateTime<Utc> = meta.modified().ok()?.into();
    zip::DateTime::from_date_and_time(
        u16::try_from(modified.year()).ok()?,
        modified.month() as u8,
        modified.day() as u8,
        modified.hour() as u8,
        modified.minute() as u8,
        modified.second() as u8,
    )
    .ok()
}

fn write_zip(
    paths: &[PathBuf],
    out: FrameSender,
    cancel: CancellationToken,
) -> io::Result<ZipStats> {
    use zip::write::SimpleFileOptions;

    let mut writer = FrameWriter {
        out,
        buf: Vec::with_capacity(CHUNK_SIZE),
        cancel,
    };
    let mut stats = ZipStats::default();
    {
        let mut zip = zip::ZipWriter::new_stream(&mut writer);
        let mut stack: Vec<(PathBuf, String)> = paths
            .iter()
            .filter_map(|p| {
                p.file_name()
                    .map(|n| (p.clone(), n.to_string_lossy().into_owned()))
            })
            .collect();
        stack.reverse();
        let mut buf = vec![0u8; 64 * 1024];

        while let Some((path, name)) = stack.pop() {
            let Ok(meta) = fs::symlink_metadata(&path) else {
                stats.skipped += 1;
                continue;
            };
            let mut options = SimpleFileOptions::default();
            if let Some(time) = zip_time(&meta) {
                options = options.last_modified_time(time);
            }
            #[cfg(unix)]
            {
                use std::os::unix::fs::PermissionsExt;
                options = options.unix_permissions(meta.permissions().mode() & 0o7777);
            }

            if meta.file_type().is_symlink() {
                if let Ok(target) = fs::read_link(&path) {
                    zip.add_symlink(name, target.to_string_lossy(), options)
                        .map_err(io::Error::other)?;
                }
                continue;
            }
            if meta.is_dir() {
                zip.add_directory(format!("{name}/"), options)
                    .map_err(io::Error::other)?;
                let Ok(children) = fs::read_dir(&path) else {
                    stats.skipped += 1;
                    continue;
                };
                let mut children: Vec<_> = children.flatten().collect();
                children.sort_by_key(|c| std::cmp::Reverse(c.file_name()));
                for child in children {
                    stack.push((
                        child.path(),
                        format!("{name}/{}", child.file_name().to_string_lossy()),
                    ));
                }
                continue;
            }
            if !meta.is_file() {
                continue;
            }
            let Ok(mut file) = fs::File::open(&path) else {
                stats.skipped += 1;
                tracing::warn!(path = %show_path(&path), "skipped unreadable file in zip");
                continue;
            };
            options = if already_compressed(&path) {
                options.compression_method(zip::CompressionMethod::Stored)
            } else {
                options
                    .compression_method(zip::CompressionMethod::Deflated)
                    .compression_level(Some(1))
            };
            options = options.large_file(meta.len() >= u32::MAX as u64);
            zip.start_file(name, options).map_err(io::Error::other)?;
            loop {
                let n = file.read(&mut buf)?;
                if n == 0 {
                    break;
                }
                zip.write_all(&buf[..n])?;
            }
            stats.files += 1;
        }
        zip.finish().map_err(io::Error::other)?;
    }
    writer.flush_frame()?;
    Ok(stats)
}

#[cfg(test)]
mod tests {
    use super::*;

    fn tree() -> tempfile::TempDir {
        let dir = tempfile::tempdir().unwrap();
        fs::create_dir(dir.path().join("docs")).unwrap();
        fs::write(dir.path().join("docs/a.txt"), "alpha").unwrap();
        fs::write(dir.path().join(".hidden"), "h").unwrap();
        fs::write(dir.path().join("report.pdf"), "pdf").unwrap();
        dir
    }

    fn call(op: &str, params: Value) -> FileResult<Value> {
        handle_request(op, &params.to_string())
    }

    #[test]
    fn lists_directories_with_metadata() {
        let dir = tree();
        let result = call("list", json!({ "path": dir.path() })).unwrap();
        let entries = result["entries"].as_array().unwrap();
        let names: Vec<_> = entries
            .iter()
            .map(|e| e["name"].as_str().unwrap())
            .collect();
        assert_eq!(names, vec![".hidden", "docs", "report.pdf"]);
        assert_eq!(entries[0]["hidden"], true);
        assert_eq!(entries[1]["kind"], "dir");
        assert_eq!(entries[2]["size"], 3);
        assert!(result["parent"].is_string());
    }

    #[test]
    fn reports_errors_with_codes() {
        let dir = tree();
        let missing = call("list", json!({ "path": dir.path().join("nope") })).unwrap_err();
        assert_eq!(missing.code, "not_found");
        assert_eq!(
            call("list", json!({ "path": "relative" }))
                .unwrap_err()
                .code,
            "invalid_argument"
        );
        assert_eq!(call("chmod", json!({})).unwrap_err().code, "unsupported");
        let file = call("list", json!({ "path": dir.path().join("report.pdf") })).unwrap_err();
        assert_eq!(file.code, "invalid_argument");
    }

    #[test]
    fn mkdir_rename_copy_move_delete() {
        let dir = tree();
        let root = dir.path();
        call("mkdir", json!({ "path": root.join("new") })).unwrap();
        assert_eq!(
            call("mkdir", json!({ "path": root.join("new") }))
                .unwrap_err()
                .code,
            "already_exists"
        );

        call(
            "rename",
            json!({ "path": root.join("report.pdf"), "name": "q1.pdf" }),
        )
        .unwrap();
        assert!(root.join("q1.pdf").exists());
        assert_eq!(
            call(
                "rename",
                json!({ "path": root.join("q1.pdf"), "name": "../escape" })
            )
            .unwrap_err()
            .code,
            "invalid_argument"
        );
        assert_eq!(
            call(
                "rename",
                json!({ "path": root.join("q1.pdf"), "name": "docs" })
            )
            .unwrap_err()
            .code,
            "already_exists"
        );

        // Copying into the same folder picks a free name.
        let copied = call(
            "copy",
            json!({ "paths": [root.join("q1.pdf")], "destination": root }),
        )
        .unwrap();
        assert!(
            copied["paths"][0]
                .as_str()
                .unwrap()
                .ends_with("q1 copy.pdf")
        );
        call(
            "copy",
            json!({ "paths": [root.join("q1.pdf")], "destination": root }),
        )
        .unwrap();
        assert!(root.join("q1 copy 2.pdf").exists());
        call(
            "copy",
            json!({ "paths": [root.join("docs")], "destination": root.join("new") }),
        )
        .unwrap();
        assert_eq!(
            fs::read_to_string(root.join("new/docs/a.txt")).unwrap(),
            "alpha"
        );
        assert_eq!(
            call(
                "copy",
                json!({ "paths": [root.join("new")], "destination": root.join("new/docs") })
            )
            .unwrap_err()
            .code,
            "invalid_argument"
        );

        call(
            "move",
            json!({ "paths": [root.join("q1.pdf")], "destination": root.join("new") }),
        )
        .unwrap();
        assert!(!root.join("q1.pdf").exists() && root.join("new/q1.pdf").exists());
        assert_eq!(
            call(
                "move",
                json!({ "paths": [root.join("q1 copy.pdf")], "destination": root.join("missing") })
            )
            .unwrap_err()
            .code,
            "not_found"
        );

        let deleted = call(
            "delete",
            json!({ "paths": [root.join("new"), root.join(".hidden")] }),
        )
        .unwrap();
        assert_eq!(deleted["deleted"], 2);
        assert!(!root.join("new").exists());
        assert_eq!(
            call("delete", json!({ "paths": ["/"] })).unwrap_err().code,
            "invalid_argument"
        );
    }

    #[test]
    fn uploads_land_atomically_and_respect_overwrite() {
        let dir = tree();
        let dest = dir.path().join("sub/dir/upload.bin");
        let params = |overwrite| UploadParams {
            path: dest.to_string_lossy().into_owned(),
            overwrite,
            mkdirs: true,
        };
        let mut upload = prepare_upload(&params(false)).unwrap();
        upload.file.write_all(b"first").unwrap();
        persist(&upload.temp, &upload.destination, false).unwrap();
        assert_eq!(fs::read(&dest).unwrap(), b"first");
        assert!(!upload.temp.exists());

        assert_eq!(
            prepare_upload(&params(false)).err().unwrap().code,
            "already_exists"
        );
        let mut replace = prepare_upload(&params(true)).unwrap();
        replace.file.write_all(b"second").unwrap();
        persist(&replace.temp, &replace.destination, true).unwrap();
        assert_eq!(fs::read(&dest).unwrap(), b"second");

        // Only the destination remains: no leftover temporary files.
        let leftovers: Vec<_> = fs::read_dir(dest.parent().unwrap())
            .unwrap()
            .flatten()
            .collect();
        assert_eq!(leftovers.len(), 1);
    }

    #[test]
    fn zip_archives_folders() {
        let dir = tree();
        let (tx, mut rx) = tokio::sync::mpsc::channel(64);
        let out = FrameSender(tx);
        let stats = write_zip(
            &[dir.path().join("docs"), dir.path().join("report.pdf")],
            out,
            CancellationToken::new(),
        )
        .unwrap();
        assert_eq!(stats.files, 2);
        let mut bytes = Vec::new();
        while let Ok(frame) = rx.try_recv() {
            if let Some(crate::pb::session_frame::Payload::Data(data)) = frame.payload {
                bytes.extend(data);
            }
        }
        assert_eq!(&bytes[..2], b"PK");
        assert_eq!(zip_name(&[dir.path().join("docs")]), "docs.zip");
    }
}
