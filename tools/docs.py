"""Generate the offline manual with Python-Markdown 3.8.2."""
from pathlib import Path
import markdown
from markdown.extensions.toc import TocExtension

root = Path(__file__).resolve().parents[1]
source = (root / "cmd/relay-shell/manual.md").read_text()
md = markdown.Markdown(extensions=["fenced_code", "sane_lists", TocExtension(toc_depth="2-3")])
body = md.convert(source)
template = (root / "tools/manual.html").read_text()
(root / "docs/index.html").write_text(template.replace("{{nav}}", md.toc).replace("{{body}}", body))
