#!/usr/bin/env python3
"""Run a command on a pseudo-terminal, type keys into it, print what it drew.

    pty-run.py KEYS_JSON COMMAND [ARG...]

KEYS_JSON is a JSON list of strings, typed one after the other with a pause before each (the editors need a moment to draw before they read keys):
["hello", "\\u000f", "\\r", "\\u0018"]. The terminal is 80x24; TERM is whatever the environment says. The exit code is the command's, or 124 when it
had not ended after 40 seconds (it is killed). Used by toolbox/test/smoke.sh to edit a file in nano, vim and micro and to run an interactive bash and zsh.
"""
import fcntl
import json
import os
import select
import signal
import struct
import sys
import termios
import time


def main():
    keys = json.loads(sys.argv[1])
    cmd = sys.argv[2:]
    pid, fd = os.forkpty()
    if pid == 0:
        os.execvp(cmd[0], cmd)
    fcntl.ioctl(fd, termios.TIOCSWINSZ, struct.pack("HHHH", 24, 80, 0, 0))
    out = b""
    deadline = time.time() + 40
    pending = list(keys)
    next_key = time.time() + 2.0   # the first pause covers the container starting
    status = None
    while time.time() < deadline:
        r, _, _ = select.select([fd], [], [], 0.2)
        if r:
            try:
                data = os.read(fd, 65536)
            except OSError:
                data = b""
            if not data:
                break
            out += data
            # answer the terminal queries some programs send (cursor position, device attributes), as a real terminal would
            if b"\x1b[6n" in data:
                os.write(fd, b"\x1b[1;1R")
            if b"\x1b[c" in data or b"\x1b[0c" in data:
                os.write(fd, b"\x1b[?1;2c")
        if pending and time.time() >= next_key:
            os.write(fd, pending.pop(0).encode())
            next_key = time.time() + 0.6
        done, st = os.waitpid(pid, os.WNOHANG)
        if done:
            status = st
            # drain
            try:
                while select.select([fd], [], [], 0.2)[0]:
                    d = os.read(fd, 65536)
                    if not d:
                        break
                    out += d
            except OSError:
                pass
            break
    if status is None:
        # the terminal closed (EOF) before we saw the exit status: give the child a moment to be reaped
        end = time.time() + 5
        while time.time() < end:
            done, st = os.waitpid(pid, os.WNOHANG)
            if done:
                status = st
                break
            time.sleep(0.1)
    if status is None:
        os.kill(pid, signal.SIGKILL)
        os.waitpid(pid, 0)
        sys.stdout.write(out.decode("utf-8", "replace"))
        return 124
    sys.stdout.write(out.decode("utf-8", "replace"))
    return os.waitstatus_to_exitcode(status)


if __name__ == "__main__":
    sys.exit(main())
