# berth tool zsh: startup shim. The tool's wrapper (bin/zsh) starts zsh with ZDOTDIR pointing here, so this is the first of the person's startup files that zsh reads.
# It does what zsh cannot be told from the environment, then hands over to the person's own files:
#  1. module_path and fpath point into the tool (zsh's modules and functions are not where the binary expects them)
#  2. a login shell gets berth's PATH and environment (the zsh of an image reads /etc/zsh/zprofile, a bare image has none)
#  3. ZDOTDIR goes back to where the person's files are (BERTH_ZUSER: their ZDOTDIR, else their home), and their .zshenv is run from here
#  4. with no startup file at all there, zsh would offer its new-user wizard: use a minimal .zshrc from the tool instead, until they make their own
_berth_t=/opt/berth-tools/zsh
module_path=( $_berth_t/lib/zsh/*(/N) $module_path )
_berth_f=( $_berth_t/share/zsh/*/functions(/N) )
(( $#_berth_f )) && fpath=( $_berth_f $_berth_f/**/*(/N) $fpath )
if [[ -o login && -r /etc/profile.d/zz-berth.sh ]]; then
  emulate sh -c '. /etc/profile.d/zz-berth.sh'
fi
ZDOTDIR=${BERTH_ZUSER:-$HOME}
[[ -r $ZDOTDIR/.zshenv ]] && source $ZDOTDIR/.zshenv
_berth_u=( $ZDOTDIR/.z{shenv,profile,shrc,login}(N) )
(( $#_berth_u )) || ZDOTDIR=$_berth_t/share/zdotdir/default
unset _berth_t _berth_f _berth_u
