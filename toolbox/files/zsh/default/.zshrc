# berth tool zsh: a minimal .zshrc, used only while your home has no zsh startup file of its own (so zsh does not ask the new-user questions).
# Create ~/.zshrc and zsh uses that instead.
HISTFILE=${HISTFILE:-$HOME/.zsh_history}
HISTSIZE=10000
SAVEHIST=10000
setopt HIST_IGNORE_DUPS SHARE_HISTORY INTERACTIVE_COMMENTS
bindkey -e
PROMPT='%n@%m %~ %# '
autoload -Uz compinit
_berth_c=${XDG_CACHE_HOME:-$HOME/.cache}/zsh
mkdir -p $_berth_c 2>/dev/null && compinit -i -d $_berth_c/zcompdump
unset _berth_c
