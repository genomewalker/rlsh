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
    'Start here': [('install','Installation'),('guide','Check an API release'),('modes','Choose a shell')],
    'Shell reference': [('work','Goals and attempts'),('flow','Flow queries'),('native','Native scripts'),('daily','Interactive Zsh'),('startup','Profiles and short runs')],
    'Remote work': [('timeline','Goal history in Relay'),('jobs','Recover a job'),('remote','SSH and adapters'),('handoff','Chitta handoffs'),('agents','Supervise an agent')],
    'Local state': [('plan','Bounded automation'),('storage','Storage and recovery'),('scratch','Scratch files')]
}
parts = re.split(r'(?m)(?=^## )',source)
names = 'intro why install modes native jobs agents guide daily work flow remote storage handoff startup timeline plan scratch'.split()
assert len(parts) == len(names)
sections = dict(zip(names,parts))
sections['why'] = parts[0] + parts[1]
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
    '1-set-up-a-small-experiment': 'guide.html#ten-minute-walkthrough',
    '2-explore-a-failure-and-recover-a-command': 'guide.html#record-a-test-run',
    '3-work-with-rows': 'guide.html#check-the-contract',
    '4-resume': 'guide.html#resume-in-a-fresh-shell',
})
ordered = [item for group in pages.values() for item in group]
for i,(name,title) in enumerate(ordered+[('index','Relay Shell')]):
    nav = ''
    for label, group in pages.items():
        nav += '<strong>'+label+'</strong>'
        for key,text in group:
            current = ' aria-current="page"' if key==name else ''
            nav += f'<a href="{key}.html"{current}>{text}</a>'
    if name == 'index':
        body = (root / 'tools/home.html').read_text().replace('{{nav}}',nav)
    else:
        body = markdown.markdown(sections[name], extensions=['fenced_code','sane_lists','toc'])
        body = re.sub('href="#([^"]+)"',lambda m:'href="'+urls[m[1]]+'"',body)
        body = body.replace('<h2 ', '<h1 ',1).replace('</h2>', '</h1>',1)
        if name == 'guide':
            body=body.replace('Ten-minute walkthrough</h1>',title+'</h1>').replace('<h3 id="check-an-api-release">Check an API release</h3>', '<span id="check-an-api-release"></span>')
        toc = re.findall(r'<h3 id="([^"]+)">(.+?)</h3>',body)
        if toc:
            nav = nav.replace('aria-current="page">'+title+'</a>', 'aria-current="page">'+title+'</a>'+''.join(f'<a class="sub" href="#{key}">{text}</a>' for key,text in toc))
        links = ''.join(f'<a href="{k}.html">{t}</a>' for k,t in ordered[i+1:i+2])
        body = '<div class="layout"><nav>'+nav+'</nav><article>'+body+'<footer><a href="#top">Back to top</a>'+links+'</footer></article></div>'
    page = template.replace('{{title}}',title).replace('{{body}}',body)
    page = page.replace('{{redirect}}',json.dumps(urls if name=='index' else {}))
    (root/'docs'/(name+'.html')).write_text(page)
(root/'docs/search.js').write_text('const entries = '+json.dumps(search)+';\n')
