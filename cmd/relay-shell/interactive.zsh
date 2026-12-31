# Interactive only. Keep the private startup directory out of nested shells.
unset ZDOTDIR
unsetopt PROMPT_SUBST BANG_HIST
setopt HIST_IGNORE_SPACE HIST_IGNORE_DUPS EXTENDED_HISTORY INC_APPEND_HISTORY
HISTFILE=$RELAY_SHELL_HOME/history
HISTSIZE=10000 SAVEHIST=10000
zmodload zsh/datetime
zmodload zsh/parameter
bindkey -e
bindkey '^[[3~' delete-char
bindkey '^[OH' beginning-of-line
bindkey '^[OF' end-of-line
bindkey '^[[H' beginning-of-line
bindkey '^[[F' end-of-line
bindkey '^[[1;5C' forward-word
bindkey '^[[1;5D' backward-word
bindkey '^R' history-incremental-search-backward
bindkey '^[[A' history-beginning-search-backward
bindkey '^[[B' history-beginning-search-forward
zstyle ':completion:*' menu select
typeset -g _rs_goal='' _rs_pending='' _rs_active='' _rs_ref='' _rs_hint=''
typeset -gi _rs_running=0
typeset -g _rs_dir _rs_line _rs_key _rs_start
typeset -gr _rs_name='^[a-zA-Z0-9][a-zA-Z0-9._-]{0,62}$'
typeset -gr _rs_prefix='^:([a-zA-Z0-9][^[:space:]]*)[[:space:]]+(.+)$'

# Resolve the signed sibling, never a similarly named command on PATH.
typeset -gr _rs_engine=${RELAY_SHELL_BIN:h}/relay-sh
flow() { "$_rs_engine" "$@" }

goal() {
  if (( ! $# )); then "$RELAY_SHELL_BIN" list; return; fi
  if [[ $1 == - && $# == 1 ]]; then _rs_goal=''; return 0; fi
  "$RELAY_SHELL_BIN" goal "$@" && _rs_goal=$1
}
work() {
  local op=${1:-help}
  (( $# )) && shift
  case $op in
    help|manual|list) "$RELAY_SHELL_BIN" "$op" ;;
    goal) goal "$@" ;;
    agent|on|inspect|jobs|recover) "$RELAY_SHELL_BIN" linked "$_rs_goal" "${_rs_active:+$_rs_ref}" "$op" "$@" ;;
    leftovers|here|saved|export|import) "$RELAY_SHELL_BIN" "$op" "$@" ;;
    resume)
      local selected
      selected=$("$RELAY_SHELL_BIN" linked "$_rs_goal" "${_rs_active:+$_rs_ref}" resume "$@") || return
      [[ $selected =~ $_rs_name ]] || return 1
      _rs_goal=$selected ;;
    status|next|stop|reopen|plan|limits|advance|timeline|view|verify|compare|brief|json|budget|again|packet|save)
      [[ -n $_rs_goal ]] || { print -u2 "Select a goal first. See work help"; return 1; }
      if [[ $op == again ]]; then
        local line
        line=$("$RELAY_SHELL_BIN" recall "$_rs_goal" "$@") || return
        print -z -- ":$1 $line"
      else
        "$RELAY_SHELL_BIN" "$op" "$_rs_goal" "$@"
      fi ;;
    *) print -u2 'See work help'; return 1 ;;
  esac
}
agent() { work agent "$@" }
budget() { work budget "$@" }
brief() { work brief "$@" }
again() { work again "$@" }
compare() { if (( $# )) || [[ -z $_rs_goal ]]; then command compare "$@"; else work compare; fi }

_rs_goals() {
  local -a names
  names=("$RELAY_SHELL_HOME"/*.json(N:t:r))
  (( $#names )) && compadd -- "$names[@]"
}
_rs_labels() {
  [[ -n $_rs_goal ]] || return 1
  local -a labels
  labels=("${(@f)$("$RELAY_SHELL_BIN" labels "$_rs_goal")}")
  compadd -- "$labels[@]"
}
_rs_work() {
  case $CURRENT:$words[2] in
    2:*) compadd leftovers jobs recover agent help manual goal list status next stop reopen plan limits advance timeline view verify compare again brief json budget here on packet save saved inspect resume export import ;;
    3:resume|3:inspect|3:export)
      local -a keys
      keys=("$RELAY_SHELL_HOME"/saved/rlsh-*(N:t))
      (( $#keys )) && compadd -- "$keys[@]" ;;
    3:goal) _rs_goals ;;
    3:again) _rs_labels ;;
  esac
}
# ZLE can use these three completers directly, without scanning fpath
# or building compdump on the first Tab in a new account.
zle -C _rs_goal_tab .complete-word _rs_goals
zle -C _rs_work_tab .complete-word _rs_work
zle -C _rs_again_tab .complete-word _rs_labels
typeset -gr _rs_simple='^[[:blank:]]*(work|goal|again)([[:blank:]]+[[:alnum:]_.-]*)$'
typeset -gr _rs_saved='^[[:blank:]]*work[[:blank:]]+(resume|inspect|export|again|goal)[[:blank:]]+[[:alnum:]_.-]*$'
typeset -gr _rs_query='^[[:blank:]]*,[[:blank:]]*(.*)$'
_rs_tab() {
  local -a match
  # Zsh's expand-or-complete may run substitutions before Return.
  if [[ $BUFFER =~ $_rs_query || $BUFFER =~ '^:[^[:space:]]+[[:blank:]]+,' ]]; then
    local tail=${LBUFFER##*|}
    local -a words
    if [[ $tail == "$LBUFFER" ]]; then
      tail=${tail#*,}
      words=(files ps json history from diff)
    else
      words=(where select sort take count check save)
    fi
    tail=${tail#"${tail%%[![:blank:]]*}"}
    local -a candidates
    local item
    for item in "$words[@]"; do
      [[ $item == "$tail"* ]] && candidates+=("$item")
    done
    if (( $#candidates == 1 )) && [[ -z $RBUFFER ]]; then
      LBUFFER+="${candidates[1]:${#tail}} "
    else
      zle -M "Flow · $words"
    fi
    return
  fi
  if (( ! $+functions[compdef] )); then
    if [[ -z $RBUFFER && $LBUFFER =~ $_rs_simple ]]; then
      zle "_rs_${match[1]}_tab"
      return
    elif [[ -z $RBUFFER && $LBUFFER =~ $_rs_saved ]]; then
      zle _rs_work_tab
      return
    fi
    autoload -Uz compinit
    compinit -i -d "$RELAY_SHELL_HOME/compdump-$ZSH_VERSION" || return
  fi
  if [[ -z ${_rs_completions:-} ]]; then
    compdef _rs_goals goal
    compdef _rs_work work
    compdef _rs_labels again
    _rs_completions=1
    bindkey '^I' _rs_tab
  fi
  zle expand-or-complete
}
zle -N _rs_tab
bindkey '^I' _rs_tab

# Strip only the explicit label in the line editor. Zsh still parses the
# original pipeline in the foreground shell, with no eval or subshell.
_rs_accept() {
  if [[ $CONTEXT != start ]]; then
    zle .accept-line
    return
  fi
  local -a match
  _rs_pending=''
  if [[ $BUFFER =~ $_rs_prefix ]]; then
    if [[ -z $_rs_goal ]]; then zle -M 'Choose a goal first. Ctrl-C then work help'; return; fi
    local label=$match[1] line=$match[2]
    if [[ ! $label =~ $_rs_name || -z ${line//[[:space:]]/} ]]; then
      zle -M 'Use :name command, for example :base make test'; return
    fi
    if ! _rs_ref=$("$RELAY_SHELL_BIN" begin "$_rs_goal" 2>/dev/null); then
      zle -M 'Attempt refused. Ctrl-C then work status or work reopen'
      return
    fi
    _rs_pending=$label
    BUFFER=$line
  fi
  if [[ $BUFFER =~ $_rs_query ]]; then
    # Quote a single argument and respect HIST_IGNORE_SPACE.
    local query=$match[1] private=''
    [[ $BUFFER == ' '* ]] && private=' '
    [[ -n $query ]] || query=help
    BUFFER="${private}flow ${(qqqq)query}"
  fi
  POSTDISPLAY=''
  zle .accept-line
}
zle -N _rs_accept
bindkey '^M' _rs_accept
bindkey '^J' _rs_accept
typeset -g _rs_ticket='' _rs_tmp=''
typeset -gA _rs_prior
_rs_begin_tmp() {
  local name
  _rs_ticket=$("$RELAY_SHELL_BIN" _scratch-start "$_rs_goal" "${_rs_pending:+$_rs_ref}") || return
  _rs_tmp=$HOME/.local/state/relay-scratch/${_rs_ticket#*-*-}
  _rs_prior=()
  for name in TMPDIR TEMP TMP; do
    (( ${+parameters[$name]} )) && _rs_prior[$name]=${(P)name}
    export "$name=$_rs_tmp"
  done
}
_rs_end_tmp() {
  [[ -n $_rs_ticket ]] || return 0
  local name
  for name in TMPDIR TEMP TMP; do
    [[ ${(P)name} == "$_rs_tmp" ]] || continue
    if (( ${+_rs_prior[$name]} )); then export "$name=${_rs_prior[$name]}"; else unset "$name"; fi
  done
  if (( ! $#jobstates )); then "$RELAY_SHELL_BIN" _scratch-end "$_rs_ticket"; fi
  _rs_ticket=''
}
preexec() {
  print -rn -- $'\e]133;C\a'
  _rs_running=1
  _rs_begin_tmp || print -u2 "Managed scratch unavailable"
  [[ -n $_rs_pending ]] || return 0
  _rs_active=$_rs_pending _rs_pending='' _rs_line=$1 _rs_dir=$PWD _rs_key=$_rs_goal
  _rs_start=$EPOCHREALTIME
}
precmd() {
  local rc=$? stages=${(j:,:)pipestatus} now=$EPOCHREALTIME
  _rs_end_tmp
  _rs_pending=''
  if [[ -n $_rs_active ]]; then
    local label=$_rs_active
    _rs_active=''
    local -i elapsed=$(( (now - _rs_start)*1000 + 0.5 ))
    print -rn -- "$_rs_line" | "$RELAY_SHELL_BIN" record "$_rs_key" "$label" "$_rs_dir" "$rc" "$stages" "$elapsed" "$_rs_ref" || print -u2 'Could not save attempt'
  fi
  # Same command boundaries as Relay's managed Zsh sessions. Keep control
  # bytes out of the directory report, even in unusual checkout names.
  if (( _rs_running )); then
    print -rn -- $'\e]133;D;'${rc}$'\a'
    _rs_running=0
  fi
  if [[ $PWD != *[[:cntrl:]]* && $HOST != *[[:cntrl:]]* ]]; then
    local path_uri=${PWD//\%/%25}
    path_uri=${path_uri// /%20}
    path_uri=${path_uri//\#/%23}
    path_uri=${path_uri//\?/%3F}
    print -rn -- $'\e]7;file://'${HOST:-localhost}${path_uri}$'\a'
  fi
  _rs_prompt $rc
}

# Render data only after escaping prompt escapes and control characters.
_rs_prompt() {
  setopt localoptions nopromptsubst nopromptbang
  local rc=$1 machine=${RELAY_PROMPT_REMOTE_HOST:-${HOST%%.*}}
  local envname=${CONDA_DEFAULT_ENV:-${VIRTUAL_ENV:t}} loc=$PWD
  local report row branch='' state='' staged='' changed='' ahead='' behind=''
  local -a match
  local dim='%F{244}' accent='%F{78}' meta=''
  [[ $loc == "$HOME" || $loc == "$HOME/"* ]] && loc="~${loc#"$HOME"}"
  if [[ ${RLSH_GIT:-1} != 0 && -n ${commands[git]} ]]; then
    report=$(LC_ALL=C GIT_OPTIONAL_LOCKS=0 command git status --porcelain=v1 --branch --untracked-files=no --ignore-submodules=all 2>/dev/null) || report=''
    for row in "${(@f)report}"; do
      if [[ $row == '## '* ]]; then
        branch=${row#'## '}
        branch=${branch%%...*}
        branch=${branch#'No commits yet on '}
        [[ $branch == 'HEAD (no branch)'* ]] && branch=detached
        [[ $row =~ 'ahead ([0-9]+)' ]] && ahead=" ↑$match[1]"
        [[ $row =~ 'behind ([0-9]+)' ]] && behind=" ↓$match[1]"
      elif [[ -n $row ]]; then
        [[ $row[1] != ' ' ]] && staged=' +'
        [[ $row[2] != ' ' ]] && changed=' ~'
      fi
    done
    if [[ -n $branch ]]; then
      state=$staged$changed$ahead$behind
      meta+="  %F{78}git:${branch//\%/%%}%F{179}${state:- =}%f"
    fi
  fi
  machine=${machine//[[:cntrl:]]/?}
  envname=${envname//[[:cntrl:]]/?}
  loc=${loc//[[:cntrl:]]/?}
  [[ -n $envname ]] && meta+="  %F{141}env:${envname//\%/%%}%f"
  [[ -n $_rs_goal ]] && meta+="  %F{179}goal:$_rs_goal%f"
  local -i width=$(( COLUMNS / 2 ))
  (( width < 12 )) && width=12
  PROMPT=$'%{\e]133;A;cl=line\a%}'"${dim}╭─ %F{110}${machine//\%/%%} $dim· "
  local leaf=${loc##*/}
  [[ $loc == / ]] && leaf=/
  local parent=${loc%"$leaf"}
  PROMPT+="%${width}<…<%F{250}${parent//\%/%%}%B%F{255}${leaf//\%/%%}%b%f%<<$meta"
  PROMPT+=$'\n'"${dim}╰─ "
  if (( rc )); then accent='%F{203}'; PROMPT+="${accent}exit:$rc "; fi
  if (( ! EUID )); then accent='%F{203}'; PROMPT+="${accent}root "; fi
  PROMPT+="${accent}❯%f "$'%{\e]133;B\a%}'
  PROMPT2=$'%{\e]133;P;k=s\a%}… %{\e]133;B\a%}'
}

# Suggestions stay local. Match a literal prefix in recent history, never
# evaluate it, and keep the normal arrow behavior inside the buffer.
_rs_suggest() {
  region_highlight=("${(@)region_highlight:#* memo=relay}")
  POSTDISPLAY='' _rs_hint=''
  (( CURSOR == $#BUFFER && $#BUFFER >= 2 )) || return 0
  [[ $BUFFER != ' '* && $BUFFER != *$'\n'* ]] || return 0
  local h
  integer n
  for (( n=HISTCMD-1; n>0 && n>=HISTCMD-160; n-- )); do
    h=$history[$n]
    if [[ $h == "$BUFFER"?* && $h != *[[:cntrl:]]* ]]; then
      _rs_hint=${h[$((CURSOR+1)),-1]}
      POSTDISPLAY=$_rs_hint
      region_highlight+=("$CURSOR $((CURSOR+$#_rs_hint)) fg=244 memo=relay")
      break
    fi
  done
  return 0
}
_rs_right() {
  if [[ -n $_rs_hint && $POSTDISPLAY == $_rs_hint && $CURSOR == $#BUFFER ]]; then
    LBUFFER+=$_rs_hint
  else
    zle .forward-char
  fi
}
zle -N zle-line-pre-redraw _rs_suggest
zle -N _rs_right
bindkey '^[[C' _rs_right
bindkey '^[OC' _rs_right

# Only a deliberate, user-owned profile. Never load a project file.
for _rs_profile in "$HOME/.config/relay/rlsh.zsh" "$HOME/.config/rlsh/init.zsh"; do
if [[ -e $_rs_profile ]]; then
  if [[ -f $_rs_profile && ! -L $_rs_profile && -O $_rs_profile && -z ${RLSH_NO_PROFILE:-} ]]; then
    zmodload -F zsh/stat b:zstat
    typeset -A _rs_stat
    if zstat -H _rs_stat -- "$_rs_profile" && (( ! (_rs_stat[mode] & 8#22) )); then
      source "$_rs_profile" || print -u2 'rlsh: profile returned an error'
    else
      print -u2 'rlsh: skipping writable or unreadable profile'
    fi
    unset _rs_stat
  elif [[ -z ${RLSH_NO_PROFILE:-} ]]; then
    print -u2 'rlsh: skipping untrusted profile'
  fi
fi
done
unset _rs_profile
unsetopt PROMPT_SUBST PROMPT_BANG
print -P "%B%F{81}Relay Shell%f%b  ·  Zsh $ZSH_VERSION"
print -P '  %F{179}goal%f build "Speed up tests"     %F{179}:base%f make test     %F{179}compare%f'
if [[ -x $_rs_engine ]]; then
  print -P '  %F{81},%f files | sort bytes desc | take 5         %F{81}flow help%f'
fi
print -P '  %F{245}Tab completes  ·  → accepts  ·  Ctrl-R searches  ·  work save  ·  work manual%f'
