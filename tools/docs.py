"""Build the standalone guide and reference with Python-Markdown 3.8.2."""
import re
from pathlib import Path
import json
import markdown
from markdown.extensions.toc import slugify

root = Path(__file__).resolve().parents[1]
source = (root / 'cmd/relay-shell/manual.md').read_text()
template = (root / 'tools/manual.html').read_text()
pages = {
    'Manual': [('index','rlsh'),('install','Installation'),('guide','Comparing JSON snapshots'),('modes','Choose a shell')],
    'Shell reference': [('work','Goals and attempts'),('flow','Flow queries'),('native','Native scripts'),('daily','Interactive Zsh'),('startup','Profiles and short runs')],
    'Remote work': [('timeline','Goal history in Relay'),('jobs','Recover a job'),('remote','SSH and adapters'),('handoff','Chitta handoffs'),('agents','Supervise an agent')],
    'Local state': [('plan','Bounded automation'),('storage','Storage and recovery'),('scratch','Scratch files')]
}
parts = re.split(r'(?m)(?=^## )',source)
names = 'intro why install modes native jobs agents guide daily work flow remote storage handoff startup timeline plan scratch'.split()
assert len(parts) == len(names)
sections = dict(zip(names,parts))
sections['why'] = parts[0].split('\n',1)[1] + parts[1]
urls = {}
search = []
for name, part in sections.items():
    path = 'index' if name in ('intro','why') else name
    for heading in re.findall(r'(?m)^#{2,3} (.+)$',part):
        slug = slugify(heading,'-')
        urls[slug] = path+'.html#'+slug
    if name != 'intro':
        search.append([path+'.html',re.search(r'(?m)^## (.+)$',part)[1],part.lower()])
urls.update({
    'ten-minute-walkthrough': 'guide.html#ten-minute-walkthrough',
    'check-an-api-release': 'guide.html#check-an-api-release',
    '1-set-up-a-small-experiment': 'guide.html#ten-minute-walkthrough',
    '2-explore-a-failure-and-recover-a-command': 'guide.html#record-a-test-run',
    '3-work-with-rows': 'guide.html#check-the-contract',
    '4-resume': 'guide.html#resume-in-a-fresh-shell',
})
ordered = [item for group in pages.values() for item in group]
for i,(name,title) in enumerate(ordered):
    nav = ''
    for label, group in pages.items():
        nav += '<strong>'+label+'</strong>'
        for key,text in group:
            current = ' aria-current="page"' if key==name else ''
            nav += f'<a href="{key}.html"{current}>{text}</a>'
    part = sections['why' if name == 'index' else name]
    body = markdown.markdown(part, extensions=['fenced_code','sane_lists','toc'])
    body = re.sub('href="#([^"]+)"',lambda m:'href="'+urls[m[1]]+'"',body)
    if name == 'index':
        body = '<h1 id="rlsh-relay-shell">rlsh</h1><span id="why-use-relay-shell"></span>' + body
    else:
        body = body.replace('<h2 ', '<h1 ',1).replace('</h2>', '</h1>',1)
        body = body.replace('<h3 ', '<h2 ').replace('</h3>', '</h2>')
    if name == 'guide':
        body = '<span id="ten-minute-walkthrough"></span><span id="check-an-api-release"></span>' + body
    toc = re.findall(r'<h2 id="([^"]+)">(.+?)</h2>',body)
    if toc:
        nav = nav.replace('aria-current="page">'+title+'</a>', 'aria-current="page">'+title+'</a>'+''.join(f'<a class="sub" href="#{key}">{text}</a>' for key,text in toc))
    links = ''.join(f'<a href="{k}.html">{t}</a>' for k,t in ordered[i+1:i+2])
    body = '<main class="layout"><nav>'+nav+'</nav><article>'+body+'<footer><a href="#top">Back to top</a>'+links+'</footer></article></main>'
    page = template.replace('{{title}}',title).replace('{{body}}',body)
    page = page.replace('{{redirect}}',json.dumps(urls if name=='index' else {}))
    (root/'docs'/(name+'.html')).write_text(page)
(root/'docs/search.js').write_text('const entries = '+json.dumps(search)+';\n')
