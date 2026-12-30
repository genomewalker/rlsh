use super::*;

pub fn clean(s: &str, limit: usize) -> String {
    let mut out = String::new();
    for (i, c) in s.chars().enumerate() {
        if i >= limit {
            out.push('…');
            break;
        }
        if c.is_control()
            || matches!(c,'\u{61c}'|'\u{200b}'..='\u{200f}'|'\u{2028}'..='\u{202e}'|'\u{2060}'..='\u{206f}'|'\u{feff}')
        {
            out.extend(c.escape_unicode())
        } else {
            out.push(c)
        }
    }
    out
}
fn cell(v: &Value) -> String {
    match v {
        Value::String(s) => clean(s, 52),
        _ => clean(&v.to_string(), 52),
    }
}
pub fn render(rows: &Rows, json: bool) -> Result<()> {
    let mut out = io::stdout().lock();
    if json || !out.is_terminal() {
        let raw = serde_json::to_string(rows)?;
        // Escape non-ASCII formatting characters while retaining valid JSON.
        for c in raw.chars() {
            if !c.is_ascii() || c.is_control() {
                for unit in c.encode_utf16(&mut [0; 2]) {
                    write!(out, "\\u{unit:04x}")?
                }
            } else {
                write!(out, "{c}")?
            }
        }
        writeln!(out)?;
        return Ok(());
    }
    if let [r] = rows.as_slice() {
        if let Some(reply) = r
            .get("reply")
            .and_then(Value::as_str)
            .filter(|_| r.as_object().unwrap().len() == 1)
        {
            writeln!(out, "{}", clean(reply, 4096))?;
            return Ok(());
        }
    }
    let shown = &rows[..rows.len().min(30)];
    let mut keys = vec![];
    for row in shown {
        for k in row.as_object().context("invalid row")?.keys() {
            if keys.len() == 8 {
                break;
            }
            if !keys.contains(&k) {
                keys.push(k)
            }
        }
    }
    let mut lines = vec![keys.iter().map(|k| clean(k, 32)).collect::<Vec<_>>()];
    for row in shown {
        lines.push(
            keys.iter()
                .map(|k| row.get(*k).map_or("·".to_owned(), cell))
                .collect(),
        )
    }
    let widths: Vec<_> = (0..keys.len())
        .map(|i| {
            lines
                .iter()
                .map(|l| l[i].chars().count())
                .max()
                .unwrap_or(0)
        })
        .collect();
    for line in lines {
        for (v, w) in line.iter().zip(&widths) {
            write!(out, "{v:w$}  ")?
        }
        writeln!(out)?;
    }
    writeln!(
        out,
        "{} rows  ·  preview up to 30 rows, 8 fields  ·  --json for full values",
        rows.len()
    )?;
    Ok(())
}
