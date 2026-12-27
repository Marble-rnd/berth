# berth tool micro: environment (sourced by berth-session and by the login-shell profile snippet; POSIX sh, idempotent).
# micro draws 24-bit colours when it is told the terminal can: leave that to the person (MICRO_TRUECOLOR=1), the default of 8-bit colours works everywhere.
MICRO_TRUECOLOR=${MICRO_TRUECOLOR:-0}; export MICRO_TRUECOLOR
