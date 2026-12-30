use super::*;
use std::os::unix::{fs::OpenOptionsExt, io::AsRawFd};
use std::process::{Command, Stdio};
use std::time::Duration;

pub fn regular(path: &str) -> Result<fs::File> {
    let f = fs::OpenOptions::new()
        .read(true)
        .custom_flags(libc::O_NONBLOCK | libc::O_NOFOLLOW)
        .open(path)?;
    ensure!(f.metadata()?.is_file(), "expected regular input file");
    Ok(f)
}
pub fn files(dir: &str) -> Result<Rows> {
    let mut rows = vec![];
    for entry in fs::read_dir(dir)? {
        ensure!(rows.len() < MAX_ROWS, "too many entries");
        let entry = entry?;
        let name = entry
            .file_name()
            .into_string()
            .map_err(|_| anyhow::anyhow!("filename is not UTF-8"))?;
        let meta = fs::symlink_metadata(entry.path())?;
        let kind = if meta.is_symlink() {
            "link"
        } else if meta.is_file() {
            "file"
        } else if meta.is_dir() {
            "dir"
        } else {
            "other"
        };
        rows.push(json!({"name":name,"kind":kind,"bytes":meta.len()}));
    }
    rows.sort_by(|a, b| a["name"].as_str().cmp(&b["name"].as_str()));
    Ok(rows)
}
fn index(rows: Rows, key: &str) -> Result<BTreeMap<String, Value>> {
    let mut map = BTreeMap::new();
    for row in rows {
        let k = row.get(key).context("missing comparison key")?;
        ensure!(
            k.is_string() || k.is_u64() || k.is_i64(),
            "key must be a string or integer"
        );
        ensure!(
            map.insert(k.to_string(), row).is_none(),
            "duplicate comparison key"
        )
    }
    Ok(map)
}
pub fn diff(a: store::Snapshot, b: store::Snapshot, key: &str) -> Result<Rows> {
    let mut left = index(a.rows, key)?;
    let mut right = index(b.rows, key)?;
    let keys: BTreeSet<_> = left.keys().chain(right.keys()).cloned().collect();
    let mut out = vec![];
    for k in keys {
        let before = left.remove(&k);
        let after = right.remove(&k);
        if before == after {
            continue;
        }
        let change = if before.is_none() {
            "added"
        } else if after.is_none() {
            "removed"
        } else {
            "changed"
        };
        ensure!(out.len() < MAX_ROWS, "too many differences");
        out.push(json!({"change":change,"key":serde_json::from_str::<Value>(&k)?,"before":before,"after":after,"left":a.id,"right":b.id}));
    }
    Ok(out)
}

// Drain without waiting forever on a child or an inherited stdout pipe.
fn capture(cmd: &mut Command, deadline: Duration) -> Result<String> {
    let mut child = cmd.stderr(Stdio::null()).stdout(Stdio::piped()).spawn()?;
    let result = (|| -> Result<String> {
        let mut pipe = child.stdout.take().context("missing stdout")?;
        let fd = pipe.as_raw_fd();
        // SAFETY: fd is the live, exclusively owned read end of this pipe.
        unsafe {
            let flags = libc::fcntl(fd, libc::F_GETFL);
            if flags < 0 || libc::fcntl(fd, libc::F_SETFL, flags | libc::O_NONBLOCK) < 0 {
                return Err(io::Error::last_os_error().into());
            }
        }
        let start = Instant::now();
        let mut bytes = vec![];
        let mut buf = [0; 8192];
        loop {
            ensure!(start.elapsed() < deadline, "child timed out");
            match pipe.read(&mut buf) {
                Ok(0) => {
                    if let Some(status) = child.try_wait()? {
                        ensure!(status.success(), "child failed ({status})");
                        return Ok(String::from_utf8(bytes)?);
                    }
                }
                Ok(n) => {
                    ensure!(bytes.len() + n <= LIMIT, "child output too large");
                    bytes.extend_from_slice(&buf[..n]);
                    continue;
                }
                Err(e) if e.kind() == io::ErrorKind::WouldBlock => (),
                Err(e) => return Err(e.into()),
            }
            std::thread::sleep(Duration::from_millis(8))
        }
    })();
    if result.is_err() {
        let _ = child.kill();
        let _ = child.wait();
    }
    result
}
fn host_ok(host: &str) -> bool {
    host.len() <= 253
        && host.split('.').all(|label| {
            !label.is_empty()
                && label.len() <= 63
                && !label.starts_with('-')
                && !label.ends_with('-')
                && label
                    .bytes()
                    .all(|b| b.is_ascii_alphanumeric() || b == b'-')
        })
}
pub fn ps(host: Option<&str>) -> Result<Rows> {
    let mut cmd = if let Some(host) = host {
        ensure!(host_ok(host), "expected a DNS name or SSH alias");
        let mut ssh = Command::new("/usr/bin/ssh");
        ssh.args([
            "-nT",
            "-a",
            "-x",
            "-oBatchMode=yes",
            "-oStrictHostKeyChecking=yes",
            "-oClearAllForwardings=yes",
            "-oPermitLocalCommand=no",
            "-oControlMaster=no",
            "-oControlPath=none",
            "-oConnectTimeout=6",
            "-oRemoteCommand=none",
            "--",
            host,
            "LC_ALL=C /bin/ps -A -o pid=,rss=,comm=",
        ]);
        ssh
    } else {
        let mut ps = Command::new("/bin/ps");
        ps.args(["-A", "-o", "pid=,rss=,comm="]).env("LC_ALL", "C");
        ps
    };
    let raw = capture(cmd.stdin(Stdio::null()), Duration::from_secs(12))?;
    let mut out = vec![];
    for line in raw.lines() {
        let (pid, rest) = line
            .trim_start()
            .split_once(char::is_whitespace)
            .context("invalid process row")?;
        let (rss, name) = rest
            .trim_start()
            .split_once(char::is_whitespace)
            .context("invalid process row")?;
        ensure!(out.len() < MAX_ROWS, "too many processes");
        out.push(json!({"pid":pid.parse::<u32>()?,"rss_kb":rss.parse::<u64>()?,"name":name.trim_start()}));
    }
    Ok(out)
}
pub fn ask(exe: &str, question: &str, rows: Rows) -> Result<Rows> {
    ensure!(
        Path::new(exe).is_absolute() && !question.trim().is_empty(),
        "specify a trusted absolute adapter and a question"
    );
    let payload = serde_json::to_vec(&json!({"question":question,"rows":rows}))?;
    ensure!(payload.len() <= LIMIT, "request too large");
    use std::io::{Seek, SeekFrom};
    let mut input = tempfile::tempfile()?;
    input.write_all(&payload)?;
    input.seek(SeekFrom::Start(0))?;
    let mut child = Command::new(exe);
    let text = capture(child.stdin(input), Duration::from_secs(90))?;
    Ok(vec![json!({"reply":text.trim_end()})])
}
