"""Compare parameter values after real terminal edits with local Zsh."""
import errno, os, pty, select, signal, subprocess, sys, tempfile, time
from pathlib import Path

cases = [
    # Replacing a widget does not require rebinding the default Tab key.
    ("a='print app'; _main_complete() { compadd apple; }; zle -C expand-or-complete .expand-or-complete _main_complete", "a", "\t"),
    ("touch apple; a='print app'; _main_complete() { return 1; }; zle -C expand-or-complete .expand-or-complete _main_complete", "a", "\t"),
    (r"a=(one 'two words' 'x\y')", "a", r" new\ word"),
    ("a=(x '' y)", "a", "   "),
    ("a=()", "a", ""),
    ("a=keep", "a", "\x10!"),
    ("a=keep", "a", "\x1b[A!"),
    ("a=old", "-h a", "\x10"),
    ("a=next", "-h a", "\x10\x10"),
    ("a=repeated", "a", "1"),
    ("a=repeated", "a", "2"),
    ("a=probe", "-h a", "\x10\x10\x10"),
    ("a=probe", "-h a", "\x1b[A\x1b[A\x1b[A\x1b[B"),
    ("a=abc", "a", "\x02\x04"),
    ("a=abc", "-e a", "\x02\x04"),
    ("a=(first second)", "'a[-1]'", " two"),
    ("a=(first)", "'a[3]'", "third"),
    ("a=abc", "'a[2]'", "long"),
    ("typeset -A a=(k 'space here')", "'a[k]'", "!"),
    ("typeset -A a=(k 'space here')", "'a[new key]'", "new value"),
    ("typeset -A a=(x y)", "a", r" a\ b c\ d"),
    ("", "-cA a", "k v k updated"),
    ("a=foo", "-ca a", " bar"),
    ("a=(a b)", "-cA a", " k v"),
    ("typeset -A a=(k v)", "-ca a", " w"),
    ("", "-ca a", r"""a\q "a b" c\ d e\\f"""),
    ("", "-ca a", "    "),
    ("", "-ca a", "a b\\"),
    ("IFS=:; a=('a:b' 'c d')", "a", ":more"),
    ("IFS=:", "-ca a", ":a::b:"),
    ("", "-ca a", r"\foo x\foo a \q"),
    ("", "-ca a", r" \ \ b a\ b \ "),
    ("", "-ca a", "\\\\ \\\\"),
    ("", "-ca a", "a \\"),
    ("IFS=': '", "-ca a", r"a \:b : \q a:\:"),
    ("IFS=': '", "-ca a", r"\::a  \  :b"),
    ("IFS=': '", "-ca a", "a:\\"),
    ("IFS=''", "-ca a", "\\x\\"),
    ("IFS='  '", "-ca a", r"a \q"),
    ("IFS='é '", "-ca a", r"a\ébéé"),
    ("IFS='\\'", "-ca a", r"\\\a\b"),
    ("", "-cA a", r"key \value k \ "),
    ("IFS=': '", "-ca a", " a : b :: c "),
    ("IFS=''; a=(a b)", "a", " c"),
    ("a=(a b)", "a", " $(touch\\ bad)"),
]

history_widget = ("f(){ %s; print -r -- $? $CURSOR >>trace; }; "
                  "zle -N navigate f; bindkey '^Xh' navigate; a=x")
cases.extend((history_widget % action, opts+" a", keys) for opts, keys, action in [
    ("", "\x18h", "zle up-history"),
    ("-h", "\x18h", "zle up-history"),
    ("-h", "\x18h", "zle up-line-or-history -n 3"),
    ("-h", "\x18h", "zle down-history"),
    ("-h", "\x18h", "zle down-line-or-history -n -2"),
    ("-h", "\x18h", "zle up-history -n 9999"),
    ("-h", "\x18h", "zle up-line-or-history -n 9999"),
    ("-h", "\x18h", "zle up-history; zle down-history -n 2"),
    ("-h", "\x18h", "zle up-history; zle down-history"),
    ("-h", "\x18h", "zle up-history; LBUFFER+=edit; zle down-history; zle up-history"),
    ("-h", "\x02\x18h", "zle up-history -n 0"),
    ("-h", "\x02\x18h", "zle up-line-or-history -n 0"),
    ("-h", "\x15\x18h", "zle up-history -n 2"),
    ("-h", "\x18h\x0e", "zle up-history"),
    ("-h", "\x10\x18h", "zle down-line-or-history"),
    ("", "\x18h", "zle up-line-or-history"),
    ("", "\x18h", "zle up-history; zle down-history"),
    ("", "\x18h", "zle up-history; zle up-history"),
    ("", "\x18h", "zle up-history; zle down-line-or-history"),
    ("", "\x18h", "zle up-history -n 2"),
    ("", "\x18h", "zle beginning-of-history"),
    ("-h", "\x18h", "zle beginning-of-history"),
    ("-h", "\x18h", "zle up-history; zle end-of-history"),
    ("-h", "\x02\x18h", "zle down-history"),
    ("-h", "\x02\x18h", "zle down-line-or-history"),
    ("-h", "\x02\x18h", "zle up-history -n 9999"),
    ("-h", "\x02\x18h", "zle end-of-history"),
    ("-h", "\x02\x18h", "zle up-history -n -2"),
    ("-h", "\x18h", "zle vi-up-line-or-history"),
    ("-h", "\x18h", "zle vi-up-line-or-history; zle vi-down-line-or-history"),
    ("-h", "\x18h", "zle up-history; zle beginning-of-buffer-or-history"),
    ("-h", "\x18h", "zle up-history; zle end-of-buffer-or-history"),
    ("-h", "\x18h", "zle beginning-of-history; zle up-history"),
])

cases.extend(("bindkey '^Xj' "+name+"; a=draft", opts+" a", keys) for name, opts, keys in [
    ("up-history", "", "\x18j"),
    ("up-line-or-history", "", "\x18j"),
    ("beginning-of-history", "-h", "\x18j"),
    ("end-of-history", "-h", "\x10\x18j"),
    ("up-history", "-h", "\x18j\x10\x0e"),
])

search_start = len(cases)
# Repeated commands distinguish a count of two from two searches.
for backward, forward in [
    ("history-search-backward", "history-search-forward"),
    ("history-beginning-search-backward", "history-beginning-search-forward"),
    ("up-line-or-search", "down-line-or-search"),
]:
    back, ahead = "zle "+backward, "zle "+forward
    for start, action in [
        ("pri", back+"; "+back),
        ("print b", back+" -n 2"),
        ("print b", back+"; "+back),
        ("print b", back+"; "+ahead),
        ("print b", back+"; "+ahead+" -n -1"),
        ("print b", back+" -n 9999"),
        ("print bravo", back),
        ("print b", "CURSOR=2; "+back),
        ("print β", back),
        ("no-match", back),
    ]:
        cases.append((history_widget % ("BUFFER='"+start+"'; CURSOR="+str(len(start))+"; "+action),
                      "-h a", "\x18h"))

for setup, edit in [
    ("", "\x1bp"),
    ("", "\x1bP\x1bp"),
    ("", "\x1bp\x1bN"),
    ("", "\x1b<\x1b>"),
    ("bindkey '^Xj' history-beginning-search-backward; ", "\x18j!"),
    ("bindkey '^[p' beginning-of-line; ", "\x1bp!"),
    ("bindkey -r '^[p'; ", "\x1bp!"),
]:
    cases.append((setup+"a='print b'", "-h a", edit))

widget = ("helper(){ print -r -- inner $WIDGET $WIDGETFUNC ${NUMERIC-none} $KEYMAP $CONTEXT ${#KEYS} $# \"$@\" >>trace; "
          "LBUFFER+=left; zle backward-char; return 7; }; "
          "outer(){ print -r -- before $WIDGET $WIDGETFUNC ${NUMERIC-none} $KEYMAP $CONTEXT ${#KEYS} >>trace; "
          "%s; print -r -- after $? ${NUMERIC-none} $KEYMAP $WIDGET $WIDGETFUNC $CURSOR >>trace; RBUFFER+=right; }; "
          "zle -N nest helper; zle -N run outer; bindkey '^Xg' run; a=go")
cases.extend((widget % action, "a", "\x18g") for action in [
    "zle nest", "zle nest -- abc 'two words'", "zle nest abc",
    "zle nest -w", "zle nest -w -- abc", "zle nest -N", "zle nest -n 2",
    "zle nest -q", "zle nest -K viins", "zle nest -K nope", "zle nest -- -n 3",
    "zle nest -wn 3", "zle nest -n 2 -N", "zle nest -n 3; zle nest",
    "zle backward-char -n 9", "zle forward-char", "zle delete-char -n -2",
    "zle backward-delete-char -n 4", "zle nest -n 0", "zle nest -n -3",
])

hook = ("f(){ print -r -- $WIDGET $WIDGETFUNC $CONTEXT ${#KEYS} $CURSOR $BUFFER >>trace; "
        "LBUFFER+=X; }; zle -N init f; zle -N finish f; a=go")
cases.extend((hook, opts+" a", keys) for opts, keys in [
    ("-i init -f finish", "a"), ("-i init -f finish", "\x02b"),
    ("-f finish", "\x02"), ("-i missing -f finish", "d"),
    ("-i init -f missing", "e"), ("-i beginning-of-line -f finish", "a"),
    ("-i beginning-of-line -f backward-delete-char", "a"),
    ("-i beginning-of-line -f finish", ""), ("-i init -f finish", ""),
    ("-i init -f finish -e", "\x15\x04"),
])
defaults = (hook + "; g(){ [[ $CONTEXT == vared ]] && f; }; "
            "zle -N zle-line-init g; zle -N zle-line-finish g")
cases.extend((defaults, opts+" a", "b") for opts in [
    "", "-i init", "-f finish", "-i missing -f missing", "-i '' -f ''",
])

# The preceding default hooks call f during vared startup and shutdown.
# Remove them before reusing f as a completion-only function.
completion_start = len(cases)
completion = ("f(){ print -r -- $WIDGET $WIDGETFUNC $CONTEXT $CURRENT $PREFIX:$SUFFIX "
              "$compstate[context] $compstate[nmatches] $words >>trace; %s; "
              "print -r -- $? $compstate[nmatches] >>trace; }; "
              "zle -C custom complete-word f; bindkey '^Xc' custom; a='%s'")
for cmd, initial, edit in [
    ("local -a dirs exact accex fake; dirs=( '' src/ ); "
     "compfiles -p dirs accex '' ' ' '' fake '*' '*.c'; print -r -- $? $dirs >>trace; "
     "dirs=( '' ); compfiles -P dirs accex '' ' ' '' fake; print -r -- $? $dirs >>trace; "
     "exact=( app/one app/two apple/one ); compfiles -r exact app/o; "
     "print -r -- $? $exact >>trace; compfiles -r exact app; print $? >>trace; compadd apple", "print app", "X"),
    ("local -a dirs fake; dirs=(''); compfiles -p dirs x '' 'm:{a-z}={A-Z}' '' fake '*' '*.p'; "
     "print -r -- $? $dirs >>trace; dirs=(a a); compfiles -r dirs a/; print $? >>trace; "
     "dirs=(. ./ .. ../); compfiles -i dirs fake parent ''; print -r -- $? $fake >>trace; compadd apple", "print app", "X"),
    ("local -a out; compadd -M 'm:{a-z}={A-Z}' -O out - Apple apple aPple banana; "
     "print -r -- $? $out >>trace; compadd -M 'm:{a-z}={A-Z}' - Apple", "print app", "X"),
    ("local -a out; compadd -M 'r:|/=* r:|=*' -O out - foo/bar foo/bar/c foo/a/b foo/baz fooa/bc; "
     "print -r -- $? $out >>trace; compadd -M 'r:|/=* r:|=*' - foo/bar", "print f/b", "X"),
    ("local -a files; local base='a b/'; files=( 'c d' 'a*b' ); compquote base files; "
     "print -r -- $? $base $files >>trace; compadd apple", "print app", "X"),
    ("local -a a data other out more; a=( apple apricot applet app apple ); "
     "data=( a b c d e f ); other=( A B ); compadd -D data -D other -O out -A more -a a; "
     "print -r -- $? $compstate[nmatches] : $data : $other : $out : $more >>trace; "
     "compadd -D a -a a; print -r -- $? $a >>trace; compadd -O out xxx; "
     "print -r -- $? $#out >>trace; compadd apple", "print app", "X"),
    ("comptags -i ctx a b; comptry -m 'a:one' 'b a:two'; comptags -N && ! comptags -R b && "
     "comptags -N && comptags -A a x && comptags -A b y && comptags -A a z && "
     "print -r -- $x $y $z >>trace && compadd apple", "print app", "X"),
    ("comptags -i ctx fruits colors; comptry -m 'fr*:-red:ripe\\ fruit'; comptry fruits colors; "
     "comptags -T && comptags -N && comptags -R fruits && ! comptags -R colors && "
     "comptags -A fruits label spec && print -r -- $label $spec >>trace; "
     "! comptags -A fruits label spec && comptags -N && comptags -R colors && "
     "comptags -A fruits label spec && print -r -- $label $spec >>trace; "
     "! comptags -N && compadd apple", "print app", "X"),
    ("comptags -i ctx a b; comptry a; comptry a b; comptags -N; "
     "inner(){ comptags -i child c; comptry c; comptags -N && comptags -R c && "
     "comptags -A- a label spec && print -r -- $label $spec >>trace; }; inner; "
     "comptags -N && ! comptags -R a && comptags -R b && ! comptags -N && compadd apple",
     "print app", "X"),
    ("exec </dev/null && ! exec <no-such-input && ! read -r line && compadd apple", "print a", "X"),
    ("exec </dev/null && ! read -r line && compadd apple", "print a", "X"),
    ("print apple >fruit; exec <fruit && read -r line && compadd $line", "print a", "X"),
    ("print apple >fruit; exec </dev/null; exec <fruit && read -r line && compadd $line", "print a", "X"),
    ("compset -P '*=' && compadd apple", "print a=b=app", "X"),
    ("compset -P 1 '*=' && compadd b=apple", "print a=b=app", "X"),
    ("compset -P -2 '*=' && compadd b=apple", "print a=b=app", "X"),
    ("compset -P 3 '*=' || compadd a=b=apple", "print a=b=app", "X"),
    ("compset -p 2 && compadd apple", "print α:app", "X"),
    ("compset -p 9 || compadd apple", "print app", "X"),
    ("SUFFIX=xy; ISUFFIX=z; compset -s 1 && compadd ax", "print a", "X"),
    ("SUFFIX=a=b=c; compset -S 1 '=*' && compadd aa=b", "print a", "X"),
    ("SUFFIX=a=b=c; compset -S '=*' && compadd aa", "print a", "X"),
    ("compadd alpha beta", "print al", ""),
    ("compadd alpha beta", "print x", ""),
    ("compadd alpha beta", "print ", ""),
    ("compadd alpha beta", "print 1; print a", "X"),
    ("compadd alpha beta", "a", ";"),
    ("compadd alpha beta", 'print "a', "X"),
    ("compadd alpha", "print a zz", "\x02\x02\x02X"),
    ("compadd alpha", "print aha", "\x02\x02"),
    ("compadd alpine alpha", "print a", "X"),
    ("compadd 'a b'", "print a", ""),
    ("compadd 'b*c'", "print b", ""),
    ("compadd 'c$d'", "print c", ""),
    ("compadd 'd;print'", "print d", ""),
    ("compadd '=foo'", "print ", "X"),
    ("compadd 'f~'", "print f", ""),
    ("compadd -S: -P x -- apple", "print a", "X"),
    ('compadd -S "" -- alpha', "print al", "X"),
    ("compadd alpha; compadd beta", "print al", "X"),
    ("local -a opts=(café cake); compadd -a opts", "print caf", "X"),
    ("local -A kv=(alpha 1 beta 2); compadd -k kv", "print a", "X"),
    ("local -A kv=(x alpha y beta); compadd -a kv", "print a", "X"),
    ("compadd -J list alpha alpine", "print a", "X"),
    ("compadd -1V g a a b a; compadd -1V g a c; compstate[insert]=all", "print ", "X"),
    ("compadd -2J g b a b a; compstate[insert]=all", "print ", "X"),
    ("compadd -E2 -J g abc; print -r -- $compstate[unambiguous] >>trace", "print ", "X"),
    ("compadd -E2 alpha beta; compstate[insert]=all", "print ", "X"),
    ("compadd -E2", "print ", "X"),
    ("compadd -E2 -J g xyz", "print a", "X"),
    ("local -a names=(a:one b:one c:other) opts=(-J old) aa mm dd; local ll; "
     'compdescribe -I "" 10 / opts -g names; repeat 10; do compdescribe -g ll aa mm dd || break; '
     'compadd "$aa[@]" -d dd -a mm; print -r -- "$aa $? $compstate[nmatches]" >>trace; '
     'done; compstate[insert]=all', "print ", "X"),
    ("local -a plain req opt; local -A kv; local d a t; "
     "compvalues -i -w -s , modes '(bb)aa[one]' bb '*cc::file:_files' 'dd:kind:->type'; "
     "compvalues -V plain req opt; compvalues -v kv; compvalues -L dd d a t; "
     'print -r -- "$plain|$req|$opt|$kv[cc]|$d|$a|$t" >>trace; compadd -a req',
     "print aa cc=test,d", "X"),
    ("local d a t s S; compvalues -i -s , -S : modes aa 'bb:color:->colors'; "
     'compvalues -D d a && compvalues -C t && compvalues -s s && compvalues -S S; '
     'print -r -- "$? $d $a $t $s $S $IPREFIX $PREFIX" >>trace; compadd red green',
     "print aa,bb:gr", "X"),
    ("local -a n r o; compvalues -i -s '' letters a b '(b)c' '*d'; "
     'compvalues -V n r o; print -r -- "$n|$IPREFIX|$PREFIX" >>trace; compadd -a n',
     "print ac", "X"),
    ("local d a t; compvalues -i -S '' modes 'bb::color:_colors' aa; "
     'compvalues -d t; compvalues -D d a; print -r -- "$t $d $a $IPREFIX $PREFIX" >>trace; '
     'compadd red green', "print bbr", "X"),
    ("local d; compvalues -i modes aa bb; compvalues -i -s '' modes aa bb 2>/dev/null; "
     'print -r -- $? >>trace; compvalues -d d 2>/dev/null; print -r -- $? >>trace',
     "print a", "X"),
    ("compgroups unused b a; compadd -J a apple; compadd -J b berry; compstate[insert]=1", "print ", "X"),
    ("compgroups a; compadd -J a apple; compadd -V a apricot; compstate[insert]=all", "print ", "X"),
    ("compadd -J a apple; compgroups b a; compadd -J b berry; compstate[insert]=all", "print ", "X"),
    ("compgroups unused a; compadd -J a apple", "print a", "X"),
    ("local -a names=(alpha:first beta:second) opts=(-J old) aa mm dd; local ll; "
     'compdescribe -I "" 0 "/" opts names && compdescribe -g ll aa mm dd && '
     'compadd "$aa[@]" -d dd -a mm', "print al", "X"),
    ("local -a names=(alpha:first beta:second empty) vals=(one two three) opts=(-J old) aa mm dd; local ll; "
     'compdescribe -I "" 0 "/" opts names vals -S done; repeat 4; do compdescribe -g ll aa mm dd || break; '
     'print -r -- "[$ll][$aa][$mm][$dd]" >>trace; done', "print ", "X"),
    ("local -a names=(alpha:first beta:second) aa mm dd; local ll; "
     'compdescribe -i "" 0 names -J first -- names -V second; repeat 4; do compdescribe -g ll aa mm dd || break; '
     'print -r -- "[$ll][$aa][$mm][$dd]" >>trace; done', "print ", "X"),
    ("local -a names=(a:one b:one c:other) opts=(-J old) aa mm dd; local ll; "
     'compdescribe -I "" 10 "/" opts -g names; repeat 6; do compdescribe -g ll aa mm dd || break; '
     'print -r -- "[$ll][$aa][$mm][$dd]" >>trace; done', "print ", "X"),
    ("local -a names=(z:a x:a a:z b:y) opts=(-J old) aa mm dd; local ll; "
     'compdescribe -I "" 20 "/" opts -g names; repeat 8; do compdescribe -g ll aa mm dd || break; '
     'print -r -- "[$ll][$aa][$mm][$dd]" >>trace; done', "print ", "X"),
    ("local -a names=(a:x b:x c:x d:x e:x kiwi:green) opts=(-J old) aa mm dd; local ll; "
     'compdescribe -I "" 10 "/" opts -g names; repeat 10; do compdescribe -g ll aa mm dd || break; '
     'print -r -- "[$ll][$aa][$mm][$dd]" >>trace; done', "print ", "X"),
    ("local -a names=(--ab:x -bc:x +cd:y d:y) opts=(-J old) aa mm dd; local ll; "
     'compdescribe -I "--" 20 "/" opts -g names; repeat 6; do compdescribe -g ll aa mm dd || break; '
     'print -r -- "[$ll][$aa][$mm][$dd]" >>trace; done', "print ", "X"),
    ("local -a names=(--long:one -s:two plain:three) opts aa mm dd; local ll; "
     'compdescribe -I "--" 10 "/" opts names; compdescribe -g ll aa mm dd; '
     'print -r -- "[$ll][$aa][$mm][$dd]" >>trace', "print ", "X"),
    ("compadd -J a alpha; compadd -J b alpha", "print a", "X"),
    ("compadd alpha; compadd alpha", "print a", "X"),
    ("local -a desc=(one two); compadd -d desc -X title alpha beta", "print a", "X"),
    ("compadd -U alpha alpine", "print b", "X"),
    ("compadd -U alpha beta", "print z", "X"),
    ("compadd -p x -s y alpha", "print a", "X"),
    ("compadd -p x -s y alpha", "print xa", "X"),
    ("compadd -P xx apple", "print x", "X"),
    ("IPREFIX=xx; PREFIX=a; compadd alpha", "print x", "X"),
    ("PREFIX=b; compadd beta", "print a", "X"),
    ("PREFIX=; compadd alpha beta", "print x", "X"),
    ("SUFFIX=z; compadd alpha", "print a", "X"),
    ("ISUFFIX=z; compadd alpha", "print a", "X"),
    ("compadd -i x -I y alpha", "print a", "X"),
    ("compadd alpha", 'print "a"', "X"),
    ("compadd alpha alpine", 'print "a"', "X"),
    ("compadd 'a b'", 'print "a"', "X"),
    ("compadd -S : alpha", 'print "a', "X"),
    ("compadd -Q 'a b'", "print a", "X"),
    ("compadd -U beta alpha; compstate[insert]=1", "print x", "X"),
    ("compadd -VU beta alpha; compstate[insert]=1", "print a", "X"),
    ("compadd -V list -U beta alpha; compstate[insert]=1", "print x", "X"),
    ("compadd -U beta alpha; compstate[insert]=all", "print x", "X"),
    ("compadd -U beta alpha; compstate[insert]=", "print x", "X"),
    ("compadd -q -S :: alpha", "print a", ""),
    ("compadd -q -S :: alpha", "print a", ";"),
    ("compadd -q -S :: alpha", "print a", "X"),
    ("compadd -q -S : alpha", "print a", ":"),
    ("compadd -o nosort alpha alpine", "print a", "X"),
    ("compadd -W / -f /bin", "print /", "X"),
    ("compadd -W /tmp -f /bin", "print /", "X"),
    ("compadd -f /bin", "print /", "X"),
    ("compadd alpha", "print a", "<"),
    ("compadd alpha", "print a", ">"),
    ("compadd -q -S :: alpha", "print a", "\x7fX"),
    ("compadd -q -S :: alpha", "print a", "\x08X"),
    ("compadd -q -S :: alpha", "print a", "\x7f\x7fX"),
    ("compadd -q -S :: alpha", "print a", "\x7f\x02X"),
    ("compadd -q -S :: alpha", "print a", "\x1b[DX"),
    ("compadd -W / -f tmp", "print t", "X"),
    ("compadd -W / -f bin/sh", "print b", "X"),
    ("compadd -W /tmp -f alpha", "print a", "X"),
]:
    cases.append((completion % (cmd, initial), "a",
                  "\x02"*edit.count("\x02") + "\x18c" + edit.lstrip("\x02")))

# Legacy command rules must work through both the compcall widget and Tab.
for rule, initial in [
    ("compctl -k '(apple banana)' fruit", "fruit ap"),
    ("compctl -k '(apple banana)' fruit", "fruit zz"),
    ("compctl -k '(apple\\ pie berry)' fruit", "fruit ap"),
    ("compctl -k '(\"apple pie\" berry)' fruit", "fruit ap"),
    ("reply=(peach); nofruit(){ :; }; compctl -K nofruit fruit", "fruit pe"),
    ("compctl + fruit", "fruit ap"),
    ("typeset -a fruitset=(apricot berry); compctl -k fruitset fruit", "fruit ap"),
    ("compctl -k '(apple banana)' -S: fruit", "fruit ba"),
    ("compctl -k '(apple banana)' -P + fruit", "fruit ap"),
    ("compctl -k '(berry)' + -k '(apple)' fruit", "fruit ap"),
    ("compctl -x 'p[1]' -k '(apple)' - 'p[2]' -k '(pear)' -- fruit", "fruit a p"),
    ("pickfruit(){ reply=(peach berry); }; compctl -K pickfruit fruit", "fruit pe"),
    ("compctl -k '(peach)' 'fr*'", "frost pe"),
    ("compctl + 'fr*'; compctl -k '(apple)' fruit", "/bin/fruit ap"),
]:
    cases.append((rule+"; "+completion % ("compcall", initial), "a", "\x18cX"))
    cases.append((rule+"; a='"+initial+"'", "a", "\tX"))


# Use the live shell tables, including changes made between widgets.
for rule, initial in [
    ("compctl -o fruit", "autoc"),
    ("compctl -b fruit", "accept-li"),
    ("compctl -b fruit", "custo"),
    ("compctl -w fruit", "pri"),
    ("compctl -w fruit", "rep"),
    ("alias ctlalias=echo; disable -a ctlalias; compctl -R fruit", "ctlal"),
    ("compctl -Rd fruit", "ctlal"),
    ("ctlfunc(){ :; }; disable -f ctlfunc; compctl -Fde fruit", "ctlf"),
    ("ctlarr=(abc); typeset -A ctldict; compctl -v fruit", "ctl"),
    ("compctl -A fruit", "ctl"),
    ("ctls=abc; compctl -N fruit", "ctls"),
    ("compctl -p fruit", "ctls"),
    ("compctl -Z fruit", "HOM"),
    ("hash -d ctlplace=/tmp; compctl -n fruit", "ctlpl"),
    ("mkdir ctldir; touch ctlfile; compctl -/ fruit", "ctl"),
    ("compctl -f/ fruit", "ctl"),
    ("sleep 1 | cat & compctl -j fruit", "slee"),
    ("compctl -r fruit", "slee"),
    ("compctl -z fruit", "slee"),
    ("wait; compctl -j fruit", "slee"),
    ("ctlarr=(one two); compctl -s '$ctlarr' fruit", "t"),
    ("compctl -s '" + '"$ctlarr"' + "' fruit", "o"),
    ("compctl -s '$ctlarr[2]' fruit", "t"),
    ("compctl -s 'one{two,three}' fruit", "o"),
    ("compctl -s '$(print one two)' fruit", "t"),
    ("compctl -s '$((1+2))' fruit", "3"),
    ("compctl -s 'ctldi*' fruit", "ctld"),
    ("ctlval='one$(touch bad)'; compctl -s '$ctlval' fruit", "o"),
    ("compctl -k '(apple)' ctlsub; compctl -l ctlsub fruit", "ap"),
    ("compctl -l ctlsub ctlmid; compctl -l ctlmid fruit", "ap"),
    ("compctl -l '' fruit", "ctlsub ap"),
    ("ctluniquecommand(){ :; }; compctl -l '' fruit", "ctluniquec"),
    ("compctl -x 'p[2]' -k '(apricot)' -- ctlsub; compctl -x 'p[2,-1]' -l ctlsub -- fruit", "opt go ap"),
    ("compctl -x 'r[start,end]' -l '' -- fruit", "opt start ctlsub go ap"),
    ("compctl -x 'R[sta*,end]' -l ctlsub -- fruit", "start go ap"),
    ("compctl -h ctlsub fruit", '"go   ap'),
    ("compctl -h '' fruit", '"ctlsub go ap"'),
    ("compctl -h ctlsub fruit", r"go\ ap"),
    ('ctlcb(){ print -r -- "$1|$PREFIX|$IPREFIX|$CURRENT|$words" >>trace; reply=(apple); }; compctl -K ctlcb ctlsub; compctl -h ctlsub fruit', '"go ap'),
]:
    cases.append((rule+"; "+completion % ("compcall", "fruit "+initial), "a", "\x18cX"))

# Extended conditions select a branch and can exclude a literal prefix.
for condition, initial in [
    ("p[1][3],m[3] w[1,opt]", "fruit opt ap"),
    ("p[2] c[-1,opt]", "fruit opt ap"),
    ("w[-2,opt]", "fruit opt ap"),
    ("W[1,o*]", "fruit opt ap"),
    ("r[op,stop]", "fruit opt stop ap"),
    ("R[o*,stop]", "fruit opt ap"),
    ("s[--]", "fruit --ap"),
    ("S[ap]", "fruit ap"),
    ("n[-1,:]", "fruit opt:foo:ap"),
    ("N[2,:=]", "fruit opt:foo=ap"),
    ("q[d]", 'fruit "ap'),
]:
    rule = "compctl -k '(apricot)' -x '"+condition+"' -k '(apple)' -- fruit"
    cases.append((rule+"; "+completion % ("compcall", initial), "a", "\x18cX"))


def run(shell):
    with tempfile.TemporaryDirectory() as home:
        pid, fd = pty.fork()
        if pid == 0:
            os.chdir(home)
            env = dict(HOME=home, TERM="xterm", PATH="/usr/bin:/bin", PS1="READY>",
                       LC_ALL="en_US.UTF-8", RLSH_NO_PROFILE="1")
            # A race build starts a separate instrumented helper for each
            # redirected print. Avoid a one-second exit delay per helper.
            env["GORACE"] = "atexit_sleep_ms=0"
            os.execve(shell[0], shell, env)

        def until(marker):
            data = b""
            end = time.monotonic() + 5
            while marker not in data:
                assert select.select([fd], [], [], max(0, end-time.monotonic()))[0], data[-320:]
                block = os.read(fd, 8192)
                assert block, data[-320:]
                data += block

        try:
            prompt = b"READY>" if len(shell) > 1 else b"133;B\a"
            until(prompt)
            # Default Emacs bindings before any bindkey or zle commands.
            for keys in [b"print one >>matches", b"print two >>matches",
                         b"pri\x1bp\x1bp", b"print draft >>matches\x1bp\x1bn"]:
                os.write(fd, keys+b"\r")
                until(prompt)
            assert Path(home, "matches").read_bytes() == b"one\ntwo\none\ndraft\n"
            results = []
            for index, (setup, target, edit) in enumerate(cases):
                if index == completion_start:
                    os.write(fd, b"zle -D zle-line-init zle-line-finish\r")
                    until(prompt)
                if index == search_start:
                    for entry in ("print βeta", "print beta", "print bravo", "print bravo", "printable=xyz"):
                        os.write(fd, entry.encode()+b"\r")
                        until(prompt)
                # Compare recalled commands literally, independent of how
                # typeset quotes adjacent apostrophes or exclamation marks.
                output = 'print -r -- "$a"' if edit.startswith(("\x10", "\x1b")) or "\x18h" in edit or "\x18j" in edit else "typeset -p a"
                command = f"unset a IFS; {setup or ':'}; vared -p ED''IT {target}; {output} >out\r"
                os.write(fd, command.encode())
                until(b"EDIT")
                os.write(fd, edit.encode() + (b"" if edit == "\x15\x04" else b"\r"))
                if len(shell) == 1:
                    # Resizing during a command-history switch must be safe.
                    os.kill(pid, signal.SIGWINCH)
                until(prompt)
                trace = Path(home, "trace")
                if "\x18c" in edit or edit == "\x18g" or "\x18h" in edit:
                    assert trace.is_file(), setup
                results.append((Path(home, "out").read_bytes(),
                                trace.read_bytes() if trace.exists() else None))
                trace.unlink(missing_ok=True)
            os.write(fd, b"a=keep; vared -e -p ED''IT a; print -r -- $? $a >out\r")
            until(b"EDIT")
            os.write(fd, b"\x15\x04")
            until(prompt)
            assert Path(home, "out").read_bytes() == b"1 keep\n"
            assert not Path(home, "bad").exists()

            for command in [b"print old >>seen", b"print new >>seen", b"print new >>seen",
                            b"\x10\x10", b"\x1b[A\x1b[A\x1b[A", b"print draft >>seen\x10\x0e",
                            b"\x10\x10 first\x10 second\x0e"]:
                os.write(fd, command + b"\r")
                until(prompt)
            seen = Path(home, "seen").read_bytes()
            assert seen == b"old\nnew\nnew\nnew\nnew\ndraft\nnew first\n", (shell,seen)
            if len(shell) == 1:
                # A widget may redirect stdin, but it cannot redirect the
                # terminal output. Outside the widget stdin is protected too.
                os.write(fd, b"f(){ exec >diverted; }; bindkey '^I' custom\r")
                until(prompt)
                os.write(fd, b"print protected\t >normal\r")
                until(prompt)
                assert not Path(home, "diverted").exists()
                assert Path(home, "normal").read_bytes() == b"protected\n"
                os.write(fd, b"exec </dev/null; print $? >guard\r")
                until(prompt)
                assert Path(home, "guard").read_bytes() == b"1\n"
            # Submitted candidates are literal arguments. Completion locals
            # must be restored before parsing the command.
            os.write(fd, b"PREFIX=old; words=(saved); f(){ compadd 'x$(touch bad); *'; }; bindkey '^I' custom\r")
            until(prompt)
            os.write(fd, b"print -r -- x\t >completed; print $PREFIX $words >>completed\r")
            until(prompt)
            assert not Path(home, "bad").exists()
            completed = Path(home, "completed").read_bytes()
            assert completed == b"x$(touch bad); *\nold saved\n", (shell, completed)
            # Finish edits affect the submitted command, including PS2 lines.
            other = b"MORE>" if len(shell) > 1 else b"133;B\a"
            setup = (b"PS2='MORE>'; f(){ print -r -- $? $WIDGET $WIDGETFUNC $CONTEXT ${#KEYS} $CURSOR $BUFFER >>trace; "
                     b"if [[ $WIDGET == zle-line-init && $count == 0 ]]; then LBUFFER='print abc >commands'; CURSOR=7; fi; "
                     b"if [[ $WIDGET == zle-line-finish ]]; then (( count += 1 )); LBUFFER+=X; fi; }; "
                     b"count=0; zle -N zle-line-init f; zle -N zle-line-finish f; false\r")
            os.write(fd, setup)
            until(prompt)
            for keys, marker in [
                    (b"y\r", prompt),
                    (b"print 'hello\r", other),
                    (b"world' >>commands\x01\x06\r", prompt),
                    (b"zle -D zle-line-init zle-line-finish; : \r", prompt),
            ]:
                os.write(fd, keys)
                until(marker)
            command_result = (Path(home, "commands").read_bytes(), trace.read_bytes())
            assert command_result[0] == b"ayXbc\nhelloX\nwXorld\n", command_result
            if len(shell) == 1:
                os.write(fd, b"done_edit(){ print -r -- $BUFFER >>accepted; }; zle -N zle-line-finish done_edit\r")
                until(prompt)
                os.write(fd, b"touch bad\x03")
                until(prompt)
                assert not Path(home, "accepted").exists()
                assert not Path(home, "bad").exists()
                os.write(fd, b"zle -D zle-line-finish\r")
                until(prompt)
                assert Path(home, "accepted").read_bytes() == b"zle -D zle-line-finish\n"
            os.write(fd, b"exit 0\r")
            # Drain the terminal before waiting. A child can block restoring
            # terminal settings until all outstanding output is consumed.
            tail = b""
            deadline = time.monotonic() + 5
            while select.select([fd], [], [], max(0, deadline - time.monotonic()))[0]:
                try:
                    block = os.read(fd, 8192)
                except OSError as exc:
                    if exc.errno != errno.EIO:
                        raise
                    break
                if not block:
                    break
                tail += block
            else:
                raise AssertionError(tail[-320:])
            assert os.waitpid(pid, 0)[1] == 0
            return results, command_result
        finally:
            os.close(fd)

def check_tty(shell):
    # Keep one terminal descriptor at startup. The visible TTY can
    # change without changing the device used by TTYIDLE.
    with tempfile.TemporaryDirectory() as home:
        env = dict(HOME=home, TERM="xterm", PATH="/usr/bin:/bin",
                   RLSH_NO_PROFILE="1", TTY="inherited", TTYIDLE="999")
        for descriptor in (0, 1):
            master, slave = pty.openpty()
            try:
                script = ('{ print -r -- "$TTY"; print $TTYIDLE; TTY=/; '
                          'sleep 1.1; print $TTYIDLE; unset TTY; '
                          'print $(print $TTYIDLE); } >&2')
                result = subprocess.run([*shell, "-c", script], env=env, timeout=15,
                                        stdin=slave if descriptor == 0 else subprocess.DEVNULL,
                                        stdout=slave if descriptor == 1 else subprocess.DEVNULL,
                                        stderr=subprocess.PIPE, text=True, check=True)
                name, before, after, child = result.stderr.splitlines()
                assert name == os.ttyname(slave), result.stderr
                assert 0 <= int(before) < int(after) <= int(child), result.stderr
            finally:
                os.close(master)
                os.close(slave)


for shell in (["/bin/zsh", "-f"], [os.path.abspath(sys.argv[1])]):
    check_tty(shell)
print("terminal name and idle time passed")

expected, commands = run(["/bin/zsh", "-f"])
actual, native_commands = run([os.path.abspath(sys.argv[1])])
assert commands == native_commands, (commands, native_commands)
print("prompt and continuation widgets passed")
errors = [(case, a, b) for case, a, b in zip(cases, expected, actual) if a != b]
assert not errors, errors
print(len(cases), "vared terminal comparisons passed")
