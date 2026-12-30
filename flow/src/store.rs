use super::*;
use rusqlite::{params, Connection, OpenFlags, OptionalExtension, TransactionBehavior};
use std::os::unix::fs::{DirBuilderExt, MetadataExt};

pub struct Store(Connection);
pub struct Snapshot {
    pub id: i64,
    pub rows: Rows,
}
pub fn name(s: &str) -> Result<()> {
    ensure!(
        !s.is_empty()
            && s.len() <= 63
            && s.bytes()
                .all(|c| c.is_ascii_alphanumeric() || matches!(c, b'-' | b'_' | b'.')),
        "use a short branch name with letters, digits, dot, dash or underscore"
    );
    Ok(())
}
impl Store {
    pub fn open() -> Result<Self> {
        let home = std::env::var_os("HOME").context("HOME required")?;
        let root = Path::new(&home).join(".relay-sh");
        ensure!(root.is_absolute(), "HOME must be absolute");
        let uid = unsafe { libc::geteuid() };
        for dir in [root.parent().unwrap(), root.as_path()] {
            if dir == root {
                match fs::DirBuilder::new().mode(0o700).create(dir) {
                    Err(e) if e.kind() != io::ErrorKind::AlreadyExists => return Err(e.into()),
                    _ => {}
                }
            }
            let m = fs::symlink_metadata(dir)?;
            let mask = if dir == root { 0o077 } else { 0o022 };
            ensure!(
                m.is_dir() && m.uid() == uid && m.mode() & mask == 0,
                "unsafe home or state directory"
            );
        }
        // macOS /var is itself a symlink. Resolve trusted ancestors only
        // after checking HOME and our state directory with lstat.
        let path = root.canonicalize()?.join("history.sqlite");
        match fs::symlink_metadata(&path) {
            Ok(m) => ensure!(
                m.is_file() && m.nlink() == 1 && m.uid() == uid && m.mode() & 0o077 == 0,
                "unsafe journal file"
            ),
            Err(e) if e.kind() == io::ErrorKind::NotFound => {}
            Err(e) => return Err(e.into()),
        }
        // A private mode from the first open, independent of the caller's umask.
        use std::os::unix::fs::OpenOptionsExt;
        match fs::OpenOptions::new()
            .write(true)
            .create_new(true)
            .mode(0o600)
            .open(&path)
        {
            Err(e) if e.kind() != io::ErrorKind::AlreadyExists => return Err(e.into()),
            _ => (),
        }
        let conn = Connection::open_with_flags(
            path,
            OpenFlags::SQLITE_OPEN_READ_WRITE | OpenFlags::SQLITE_OPEN_NOFOLLOW,
        )?;
        conn.busy_timeout(std::time::Duration::from_secs(3))?;
        conn.execute_batch(
            "PRAGMA trusted_schema=OFF; PRAGMA foreign_keys=ON;
          CREATE TABLE IF NOT EXISTS snapshots(
            id INTEGER PRIMARY KEY, parent INTEGER REFERENCES snapshots(id),
            branch TEXT NOT NULL, created TEXT DEFAULT CURRENT_TIMESTAMP,
            cwd TEXT NOT NULL, expression TEXT NOT NULL, elapsed_ms INTEGER NOT NULL,
            data TEXT NOT NULL, n INTEGER NOT NULL);
          CREATE INDEX IF NOT EXISTS by_branch ON snapshots(branch,id);",
        )?;
        Ok(Self(conn))
    }
    pub fn pair(&mut self, left: &str, right: &str) -> Result<(Snapshot, Snapshot)> {
        let tx = self.0.transaction()?;
        let pair = (Self::get(&tx, left)?, Self::get(&tx, right)?);
        tx.commit()?;
        Ok(pair)
    }
    pub fn load(&self, r: &str) -> Result<Snapshot> {
        Self::get(&self.0, r)
    }
    fn get(conn: &Connection, r: &str) -> Result<Snapshot> {
        let (sql, key) = if let Some(id) = r.strip_prefix('#') {
            let id: i64 = id.parse()?;
            ("SELECT id,data FROM snapshots WHERE id=?1", id.to_string())
        } else {
            name(r)?;
            (
                "SELECT id,data FROM snapshots WHERE branch=?1 ORDER BY id DESC LIMIT 1",
                r.to_owned(),
            )
        };
        let (id, raw): (i64, String) = conn
            .query_row(sql, [key], |row| Ok((row.get(0)?, row.get(1)?)))
            .optional()?
            .context("unknown snapshot")?;
        Ok(Snapshot {
            id,
            rows: parse_rows(&raw)?,
        })
    }
    pub fn commit(
        &mut self,
        branch: &str,
        parent: Option<i64>,
        expr: &str,
        elapsed: i64,
        rows: &Rows,
    ) -> Result<i64> {
        name(branch)?;
        let data = serde_json::to_string(rows)?;
        parse_rows(&data).context("result cannot be reopened as a snapshot")?;
        let cwd = std::env::current_dir()?;
        let tx = self
            .0
            .transaction_with_behavior(TransactionBehavior::Immediate)?;
        let head: Option<i64> = tx.query_row(
            "SELECT max(id) FROM snapshots WHERE branch=?1",
            [branch],
            |r| r.get(0),
        )?;
        ensure!(
            head.is_none() || head == parent,
            "branch already exists or advanced; start from its current head or save a new branch"
        );
        tx.execute("INSERT INTO snapshots(parent,branch,cwd,expression,elapsed_ms,data,n) VALUES (?,?,?,?,?,?,?)",params![parent,branch,cwd.to_str().context("non-UTF8 directory")?,expr,elapsed,data,rows.len()])?;
        let id = tx.last_insert_rowid();
        tx.commit()?;
        Ok(id)
    }
    pub fn log(&self) -> Result<Rows> {
        let mut st=self.0.prepare("SELECT id,parent,branch,created,n,elapsed_ms,expression,cwd FROM snapshots ORDER BY id DESC LIMIT ?1")?;
        let rows: Rows = st
            .query_map([MAX_ROWS as i64 + 1], |r| {
                Ok(json!({
                    "id":r.get::<_,i64>(0)?, "parent":r.get::<_,Option<i64>>(1)?,
                    "branch":r.get::<_,String>(2)?, "utc":r.get::<_,String>(3)?,
                    "rows":r.get::<_,i64>(4)?, "ms":r.get::<_,i64>(5)?,
                    "query":r.get::<_,String>(6)?, "cwd":r.get::<_,String>(7)?
                }))
            })?
            .collect::<rusqlite::Result<_>>()?;
        ensure!(rows.len() <= MAX_ROWS, "history exceeds {MAX_ROWS} rows");
        Ok(rows)
    }
}
