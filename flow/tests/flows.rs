use serde_json::{json, Value};
use std::fs;
use std::io::Write;
use std::os::unix::fs::{symlink, PermissionsExt};
use std::process::{Command, Output, Stdio};
use tempfile::{tempdir, TempDir};
fn launch(home: &TempDir, args: &[&str]) -> Command {
    let mut c = Command::new(env!("CARGO_BIN_EXE_relay-sh"));
    c.current_dir(home).env("HOME", home.path()).args(args);
    c
}
fn invoke(home: &TempDir, args: &[&str], data: &str) -> Output {
    let mut child = launch(home, args)
        .stdin(Stdio::piped())
        .stdout(Stdio::piped())
        .stderr(Stdio::piped())
        .spawn()
        .unwrap();
    let _ = child.stdin.take().unwrap().write_all(data.as_bytes());
    child.wait_with_output().unwrap()
}
fn ok(out: Output) -> Value {
    assert!(out.status.success(), "{out:?}");
    serde_json::from_slice(&out.stdout).unwrap()
}
fn fails(out: Output) {
    assert_eq!(out.status.code(), Some(1), "{out:?}");
    assert!(out.stdout.is_empty());
    assert!(!out.stderr.contains(&27));
}
#[test]
fn branches_are_immutable_and_checks_are_atomic() {
    let h = tempdir().unwrap();
    let rows = r#"[{"id":1,"n":4000},{"id":2,"n":2}]"#;
    ok(invoke(&h, &["json - | save base"], rows));
    ok(invoke(
        &h,
        &["from base | where n >= 1K | check n > 3 | save fast"],
        "",
    ));
    fails(invoke(&h, &["from fast | check n < 3 | save fast"], ""));
    fails(invoke(
        &h,
        &["from base | take 0 | check n > 0 | save bad"],
        "",
    ));
    let diff = ok(invoke(&h, &["diff base fast id"], ""));
    assert_eq!(diff[0]["change"], "removed");
    assert_eq!(diff[0]["key"], 2);
    assert_eq!(
        ok(invoke(&h, &["from #1"], "")),
        serde_json::from_str::<Value>(rows).unwrap()
    );
    assert_eq!(ok(invoke(&h, &["history | count"], ""))[0]["count"], 2);
    assert_eq!(
        fs::metadata(h.path().join(".relay-sh/history.sqlite"))
            .unwrap()
            .permissions()
            .mode()
            & 0o777,
        0o600
    );
}
#[test]
fn only_one_writer_can_advance_a_head() {
    let h = tempdir().unwrap();
    ok(invoke(&h, &["json - | save test"], r#"{"a":1}"#));
    let jobs: Vec<_> = (0..4)
        .map(|_| {
            launch(&h, &["from #1 | save test"])
                .stdout(Stdio::piped())
                .stderr(Stdio::piped())
                .spawn()
                .unwrap()
        })
        .collect();
    let mut wins = 0;
    for job in jobs {
        let out = job.wait_with_output().unwrap();
        if out.status.success() {
            wins += 1
        } else {
            assert!(
                String::from_utf8_lossy(&out.stderr).contains("advanced"),
                "{out:?}"
            )
        }
    }
    assert_eq!(wins, 1);
    assert_eq!(ok(invoke(&h, &["history"], ""))[0]["parent"], 1);
}
#[test]
fn unsafe_state_and_input_refused() {
    let h = tempdir().unwrap();
    let root = h.path().join(".relay-sh");
    let victim = h.path().join("victim");
    fs::write(&victim, "{}").unwrap();
    symlink(h.path(), &root).unwrap();
    fails(invoke(&h, &["history"], ""));
    fs::remove_file(&root).unwrap();
    fs::create_dir(&root).unwrap();
    fs::set_permissions(&root, fs::Permissions::from_mode(0o755)).unwrap();
    fails(invoke(&h, &["history"], ""));
    fs::set_permissions(&root, fs::Permissions::from_mode(0o700)).unwrap();
    symlink(&victim, root.join("history.sqlite")).unwrap();
    fails(invoke(&h, &["history"], ""));
    fails(invoke(&h, &["json .relay-sh/history.sqlite"], ""));
    assert_eq!(fs::read_to_string(victim).unwrap(), "{}");
}
#[test]
fn sort_extremes_and_quoted_types() {
    let h = tempdir().unwrap();
    let rows = r#"[{"n":0},{"n":9223372036854775808},{"n":-1}]"#;
    assert_eq!(ok(invoke(&h, &["json - | sort n"], rows))[0]["n"], -1);
    fails(invoke(
        &h,
        &["json - | sort n"],
        r#"[{"n":0},{"n":9223372036854775808},{"n":1.5}]"#,
    ));
    fails(invoke(&h, &["json - | check n == 1"], r#"{"n":"1"}"#));
    fails(invoke(
        &h,
        &[r#"json - | check n == "1K""#],
        r#"{"n":1000}"#,
    ));
    ok(invoke(
        &h,
        &[r#"json - | check p == "C:\temp|a""#],
        r#"{"p":"C:\\temp|a"}"#,
    ));
}
#[test]
fn invalid_queries_never_dispatch_or_send() {
    let h = tempdir().unwrap();
    let bin = h.path().join("adapter");
    fs::write(&bin, "#!/bin/sh\ntouch invoked\ncat\n").unwrap();
    fs::set_permissions(&bin, fs::Permissions::from_mode(0o700)).unwrap();
    for q in [
        "files | bogus",
        "files | save x",
        "files | check kind == impossible",
        "files |",
        "run touch executed",
        "files | where x == 'bad",
    ] {
        fails(invoke(&h, &["--ask", bin.to_str().unwrap(), "why", q], ""));
    }
    for host in ["-V", "bad user", "x;touch marker", "a@b", "x\n", "x..y"] {
        fails(invoke(&h, &["--on", host, "ps"], ""));
    }
    assert!(!h.path().join("invoked").exists());
    let reply = ok(invoke(
        &h,
        &[
            "--ask",
            bin.to_str().unwrap(),
            "$(touch executed)",
            "json - | select n",
        ],
        r#"{"n":1,"secret":"omit"}"#,
    ));
    let request: Value = serde_json::from_str(reply[0]["reply"].as_str().unwrap()).unwrap();
    assert_eq!(
        request,
        json!({"question":"$(touch executed)","rows":[{"n":1}]})
    );
    assert!(!h.path().join("executed").exists());
}
#[test]
fn controls_and_excess_input() {
    let h = tempdir().unwrap();
    let data = r#"{"x":"\u001b]52;abc\u0007\u202e\u009b"}"#;
    let out = invoke(&h, &["json -"], data);
    assert!(out.stdout.is_ascii() && !out.stdout.contains(&27));
    assert_eq!(ok(out)[0], serde_json::from_str::<Value>(data).unwrap());
    fails(invoke(&h, &["json -"], &"{}".repeat(10001)));
    fails(invoke(&h, &["json -"], &" ".repeat(2 * 1024 * 1024 + 1)));
    fails(invoke(&h, &["json -"], "[{},1]"));
}
#[test]
fn ambiguous_evidence_cannot_pass_or_persist() {
    let h = tempdir().unwrap();
    for data in [
        r#"{"ok":false,"\u006fk":true}"#,
        r#"{"ok":true,"nested":[{"n":1,"n":2}]}"#,
        r#"{"ok":true,"n":18446744073709551616}"#,
    ] {
        fails(invoke(
            &h,
            &["json - | check ok == true | save passed"],
            data,
        ));
    }
    assert_eq!(ok(invoke(&h, &["history | count"], ""))[0]["count"], 0);
}

#[test]
fn punctuation_in_strings_does_not_consume_structural_budget() {
    let h = tempdir().unwrap();
    let data = json!({"payload":format!("\"{}\\", ",:[]{}".repeat(50000))});
    assert_eq!(
        ok(invoke(&h, &["json - | count"], &data.to_string()))[0]["count"],
        1
    );
    let nested = format!(r#"{{"payload":[{}0]}}"#, "0,".repeat(180001));
    let out = invoke(&h, &["json - | count"], &nested);
    assert!(String::from_utf8_lossy(&out.stderr).contains("too many JSON elements"));
    fails(out);
}

#[test]
fn history_includes_older_snapshots() {
    let h = tempdir().unwrap();
    for i in 0..201 {
        ok(invoke(&h, &[&format!("json - | save b{i}")], "{}"));
    }
    assert_eq!(ok(invoke(&h, &["history | count"], ""))[0]["count"], 201);
}

#[test]
fn closed_output_pipe_does_not_report_committed_save_as_failed() {
    let h = tempdir().unwrap();
    fs::write(h.path().join("input"), r#"{"id":7}"#).unwrap();
    let (reader, writer) = std::os::unix::net::UnixStream::pair().unwrap();
    drop(reader);
    let fd: std::os::fd::OwnedFd = writer.into();
    let out = launch(&h, &["json input | save kept"])
        .stdout(Stdio::from(fd))
        .output()
        .unwrap();
    assert!(out.status.success(), "{out:?}");
    assert!(String::from_utf8_lossy(&out.stderr).contains("output pipe closed early"));
    assert_eq!(ok(invoke(&h, &["from kept"], ""))[0]["id"], 7);
}
