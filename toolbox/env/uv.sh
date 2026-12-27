# berth tool uv: environment (sourced by berth-session and by the login-shell profile snippet).
# Python versions and the cache already default to places under the home ($HOME/.local/share/uv, $HOME/.cache/uv), which persist with --home. The home and
# the work directory are different volumes, so uv's default of hard-linking from the cache into an environment cannot work: copy, without the warning.
UV_LINK_MODE=${UV_LINK_MODE:-copy}; export UV_LINK_MODE
