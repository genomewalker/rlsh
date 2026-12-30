use super::*;
use std::cmp::Ordering;

pub struct Stage {
    words: Vec<String>,
    literal: Option<Value>,
}
impl std::ops::Deref for Stage {
    type Target = [String];
    fn deref(&self) -> &Self::Target {
        &self.words
    }
}
fn stage(words: Vec<String>, quoted: bool) -> Result<Stage> {
    let literal = if words.len() == 4 && matches!(words[0].as_str(), "where" | "check") {
        let s = &words[3];
        Some(if quoted {
            Value::String(s.clone())
        } else if s.ends_with(['K', 'M', 'G']) && s[..s.len() - 1].parse::<i64>().is_ok() {
            let scale = match s.as_bytes().last() {
                Some(b'K') => 1000,
                Some(b'M') => 1000000,
                _ => 1000000000,
            };
            json!(s[..s.len() - 1]
                .parse::<i64>()?
                .checked_mul(scale)
                .context("number out of range")?)
        } else {
            match serde_json::from_str::<Value>(s) {
                Ok(v) if v.is_boolean() || v.is_number() || v.is_null() => v,
                _ => Value::String(s.clone()),
            }
        })
    } else {
        None
    };
    Ok(Stage { words, literal })
}

// No interpolation, expansion, substitutions or implicit command fallback.
pub fn parse(input: &str) -> Result<Vec<Stage>> {
    ensure!(
        input.len() <= 8192 && !input.chars().any(char::is_control),
        "expected a single line up to 8192 bytes"
    );
    let mut stages = vec![];
    let mut words = vec![];
    let mut token = String::new();
    let mut quote = None;
    let mut quoted = false;
    let mut started = false;
    let mut chars = input.chars().peekable();
    while let Some(c) = chars.next() {
        if Some(c) == quote {
            quote = None;
            continue;
        }
        if c == '\\' && quote != Some('\'') {
            if quote == Some('"') && !matches!(chars.peek(), Some('"' | '\\')) {
                token.push(c)
            } else {
                token.push(chars.next().context("missing escaped character")?);
            }
            quoted |= words.len() == 3;
            started = true;
        } else if quote.is_some() {
            token.push(c)
        } else if matches!(c, '\'' | '"') {
            quoted |= words.len() == 3;
            quote = Some(c);
            started = true
        } else if c == '|' || c.is_whitespace() {
            if started {
                words.push(std::mem::take(&mut token));
                started = false
            }
            if c == '|' {
                ensure!(!words.is_empty(), "empty stage");
                stages.push(stage(std::mem::take(&mut words), quoted)?);
                quoted = false;
            }
        } else {
            started = true;
            token.push(c)
        }
    }
    ensure!(quote.is_none(), "unclosed quote");
    if started {
        words.push(token)
    }
    ensure!(
        !words.is_empty() && stages.len() < 32,
        "empty or excessive stages"
    );
    stages.push(stage(words, quoted)?);
    Ok(stages)
}
fn compare(a: &Value, b: &Value) -> Result<Ordering> {
    if let (Some(x), Some(y)) = (a.as_i64(), b.as_i64()) {
        return Ok(x.cmp(&y));
    }
    if let (Some(x), Some(y)) = (a.as_u64(), b.as_u64()) {
        return Ok(x.cmp(&y));
    }
    if a.is_i64() && b.is_u64() {
        return Ok(Ordering::Less);
    }
    if a.is_u64() && b.is_i64() {
        return Ok(Ordering::Greater);
    }
    if a.is_number() && b.is_number() {
        let x = a.as_f64().context("number out of range")?;
        let y = b.as_f64().context("number out of range")?;
        ensure!(
            x.abs() < 9007199254740992. && y.abs() < 9007199254740992.,
            "ambiguous numeric comparison"
        );
        return x.partial_cmp(&y).context("not comparable");
    }
    match (a, b) {
        (Value::String(x), Value::String(y)) => Ok(x.cmp(y)),
        (Value::Bool(x), Value::Bool(y)) => Ok(x.cmp(y)),
        (Value::Null, Value::Null) => Ok(Ordering::Equal),
        _ => bail!("expected comparable values of one type"),
    }
}
fn test(a: &Value, op: &str, b: &Value) -> Result<bool> {
    let order = compare(a, b)?;
    Ok(match op {
        "==" => order.is_eq(),
        "!=" => order.is_ne(),
        "<" => order.is_lt(),
        "<=" => order.is_le(),
        ">" => order.is_gt(),
        ">=" => order.is_ge(),
        _ => bail!("expected == != < <= > >="),
    })
}
pub fn validate(stages: &[Stage]) -> Result<()> {
    for (i, s) in stages.iter().enumerate() {
        match (s[0].as_str(), s.len()) {
            ("where" | "check", 4)
                if ["==", "!=", "<", "<=", ">", ">="].contains(&s[2].as_str()) => {}
            ("sort", 2) | ("count", 1) => {}
            ("sort", 3) if s[2] == "desc" => {}
            ("select", n) if (2..=33).contains(&n) => {}
            ("take", 2) => {
                s[1].parse::<usize>()?;
            }
            ("save", 2) if i + 1 == stages.len() => store::name(&s[1])?,
            _ => bail!("unknown or malformed stage {}", s[0]),
        }
    }
    Ok(())
}
pub fn apply(rows: &mut Rows, s: &Stage) -> Result<()> {
    match s[0].as_str() {
        "count" => *rows = vec![json!({"count":rows.len()})],
        "take" => rows.truncate(s[1].parse()?),
        "where" | "check" => {
            let check = s[0] == "check";
            ensure!(!check || !rows.is_empty(), "check has no observations");
            let mut out = vec![];
            for (i, r) in rows.drain(..).enumerate() {
                if test(
                    r.get(&s[1]).context("missing field")?,
                    &s[2],
                    s.literal.as_ref().context("missing value")?,
                )? {
                    out.push(r)
                } else if check {
                    bail!("check failed on row {}", i + 1)
                }
            }
            *rows = out;
        }
        "sort" => {
            let key = &s[1];
            let mut float = false;
            let mut wide = false;
            for r in rows.iter() {
                let v = r.get(key).context("missing sort field")?;
                compare(v, &rows[0][key])?;
                float |= v.is_f64();
                wide |= v.as_f64().is_some_and(|x| x.abs() >= 9007199254740992.);
            }
            ensure!(!(float && wide), "ambiguous numeric sort");
            rows.sort_by(|a, b| {
                let order = compare(&a[key], &b[key]).expect("validated sort");
                if s.len() == 3 {
                    order.reverse()
                } else {
                    order
                }
            });
        }
        "select" => {
            for row in rows {
                let obj = row.as_object_mut().context("expected record")?;
                ensure!(
                    s[1..].iter().all(|k| obj.contains_key(k)),
                    "missing projected field"
                );
                obj.retain(|k, _| s[1..].contains(k))
            }
        }
        _ => bail!("unsupported stage"),
    }
    Ok(())
}
