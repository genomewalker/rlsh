use anyhow::{bail, ensure, Context, Result};
use serde_json::{json, Value};
use std::collections::{BTreeMap, BTreeSet};
use std::io::{self, IsTerminal, Read, Write};
use std::path::Path;
use std::time::Instant;
use std::{env, fs};
mod display;
mod query;
mod sources;
mod store;
mod strict;

type Rows = Vec<Value>;
const LIMIT: usize = 2 * 1024 * 1024;
const MAX_ROWS: usize = 10000;
const HELP: &str = r#"Relay  /  structured shell
  files [DIR] | sort bytes desc | take 5 | save base
  from base | where bytes > 1K | save large
  diff base large name                 compare by unique name
  history | take 5                     from #12 reads a fixed revision
  ps | where rss_kb > 100K             process names only
  json FILE                            object, array or JSON lines, - for stdin
  select FIELD ...   sort FIELD [desc]   take N   count
  where FIELD OP VALUE   check FIELD OP VALUE   save BRANCH
  Operators  == != < <= > >=     K M G are decimal. Check requires a nonempty match on every row.

  relay-sh --json 'files | count'        emit JSON
  relay-sh --on HOST 'ps | take 3'       SSH, fixed ps only
  relay-sh --ask /absolute/adapter 'question' 'from base | select bytes'
  The trusted adapter receives JSON on stdin. Its text reply is data only.
  Save records the expression, directory and results locally. Keep secrets out.
  No shell expansion. Use exit or Ctrl-D to leave."#;

fn bounded(r: impl Read) -> Result<String> {
    let mut s = String::new();
    r.take((LIMIT + 1) as u64).read_to_string(&mut s)?;
    ensure!(s.len() <= LIMIT, "input exceeds 2 MiB");
    Ok(s)
}
fn parse_rows(s: &str) -> Result<Rows> {
    ensure!(s.len() <= LIMIT, "input too large");
    // Bound node fan-out before constructing a DOM, including nested arrays.
    let mut quoted = false;
    let mut escaped = false;
    let mut nodes = 0;
    for byte in s.bytes() {
        match byte {
            _ if escaped => escaped = false,
            b'\\' if quoted => escaped = true,
            b'"' => quoted = !quoted,
            b',' | b'[' | b'{' | b':' if !quoted => nodes += 1,
            _ => {}
        }
    }
    ensure!(nodes <= 180000, "too many JSON elements");
    let mut rows = Vec::new();
    for item in serde_json::Deserializer::from_str(s).into_iter::<strict::Unique>() {
        match item?.0 {
            Value::Array(a) => rows.extend(a),
            v => rows.push(v),
        }
        ensure!(rows.len() <= MAX_ROWS, "too many rows");
    }
    ensure!(rows.iter().all(Value::is_object), "expected object rows");
    Ok(rows)
}

#[derive(Default)]
struct Options<'a> {
    host: Option<&'a str>,
    ask: Option<(&'a str, &'a str)>,
    json: bool,
    interactive: bool,
}
fn execute(line: &str, opt: &Options) -> Result<()> {
    let start = Instant::now();
    let stages = query::parse(line)?;
    let (src, steps) = stages.split_first().context("missing source")?;
    query::validate(steps)?;
    let saving = steps.last().is_some_and(|s| s[0] == "save");
    ensure!(
        !saving || opt.ask.is_none(),
        "save separately before asking"
    );
    if opt.host.is_some() {
        ensure!(
            src.len() == 1 && src[0] == "ps",
            "remote mode permits only ps"
        )
    }
    let mut parent = None;
    let mut rows = match (src[0].as_str(), src.len()) {
        ("files", 1 | 2) => sources::files(src.get(1).map_or(".", String::as_str))?,
        ("ps", 1) => sources::ps(opt.host)?,
        ("json", 2) if src[1] == "-" => {
            ensure!(
                !opt.interactive && !io::stdin().is_terminal(),
                "pipe JSON to stdin"
            );
            parse_rows(&bounded(io::stdin().lock())?)?
        }
        ("json", 2) => parse_rows(&bounded(sources::regular(&src[1])?)?)?,
        ("history", 1) => store::Store::open()?.log()?,
        ("from", 2) => {
            let snap = store::Store::open()?.load(&src[1])?;
            parent = Some(snap.id);
            snap.rows
        }
        ("diff", 4) => {
            ensure!(src[1] != src[2], "choose two different references");
            let mut store = store::Store::open()?;
            let (left, right) = store.pair(&src[1], &src[2])?;
            parent = Some(left.id);
            sources::diff(left, right, &src[3])?
        }
        _ => bail!("unknown or malformed source, see help"),
    };
    for s in steps {
        if s[0] == "save" {
            let expr = if let Some(h) = opt.host {
                format!("--on {h} {line}")
            } else {
                line.to_owned()
            };
            let id = store::Store::open()?.commit(
                &s[1],
                parent,
                &expr,
                start.elapsed().as_millis() as i64,
                &rows,
            )?;
            eprintln!("saved {}  #{}", s[1], id);
        } else {
            query::apply(&mut rows, s)?;
        }
    }
    if let Some((adapter, question)) = opt.ask {
        rows = sources::ask(adapter, question, rows)?;
    }
    match display::render(&rows, opt.json) {
        Err(err)
            if saving
                && err
                    .downcast_ref::<io::Error>()
                    .is_some_and(|e| e.kind() == io::ErrorKind::BrokenPipe) =>
        {
            eprintln!("snapshot committed, output pipe closed early");
            Ok(())
        }
        result => result,
    }
}
fn run() -> Result<()> {
    let args = env::args_os()
        .skip(1)
        .map(|a| {
            a.into_string()
                .map_err(|_| anyhow::anyhow!("expected UTF-8 arguments"))
        })
        .collect::<Result<Vec<_>>>()?;
    let mut args = args.as_slice();
    let mut opt = Options::default();
    if args.is_empty() {
        ensure!(io::stdin().is_terminal(), "provide a quoted pipeline");
        opt.interactive = true;
        println!("Relay  /  structured shell    ·    help for examples    ·    exit to return");
        loop {
            print!("flow ❯ ");
            io::stdout().flush()?;
            let mut line = String::new();
            if io::stdin().read_line(&mut line)? == 0 {
                break;
            }
            match line.trim() {
                "" => continue,
                "exit" => break,
                "help" => println!("{HELP}"),
                expr => {
                    if let Err(err) = execute(expr, &opt) {
                        report(err)
                    }
                }
            }
        }
        return Ok(());
    }
    if args[0] == "--json" {
        opt.json = true;
        args = &args[1..]
    }
    match args {
        [help] if matches!(help.as_str(), "help" | "-h" | "--help") => {
            println!("{HELP}");
            Ok(())
        }
        [expr] => execute(expr, &opt),
        [flag, host, expr] if flag == "--on" => {
            opt.host = Some(host);
            execute(expr, &opt)
        }
        [flag, adapter, question, expr] if flag == "--ask" => {
            opt.ask = Some((adapter, question));
            execute(expr, &opt)
        }
        _ => bail!("use one quoted pipeline, see relay-sh help"),
    }
}
fn report(e: anyhow::Error) {
    eprintln!("relay-sh: {}", display::clean(&e.to_string(), 300))
}
fn main() {
    if let Err(e) = run() {
        report(e);
        std::process::exit(1)
    }
}
