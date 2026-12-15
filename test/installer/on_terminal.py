# © Broadcom. All Rights Reserved.
# The term "Broadcom" refers to Broadcom Inc. and/or its subsidiaries.
# SPDX-License-Identifier: Apache-2.0

"""Runs a command on a terminal of its own, with nothing on its standard input, and types answers
to its questions: for the installer's tests (test_installer.py), on Linux and macOS.

    python3 on_terminal.py ANSWERS PAUSE COMMAND...

ANSWERS is JSON, [[question, answer], ...]: each answer is typed, with Enter, once its question
shows, PAUSE seconds later. It prints everything the terminal showed (what the command said, and
what was typed, where the terminal echoed it), and exits as the command did; 124 if the command
did not end in two minutes, 125 if it ended before it asked everything.
"""

import json
import os
import pty
import select
import signal
import sys
import time


def main():
    answers, pause, command = json.loads(sys.argv[1]), float(sys.argv[2]), sys.argv[3:]
    pid, terminal = pty.fork()
    if pid == 0:
        os.dup2(os.open(os.devnull, os.O_RDONLY), 0)
        os.execvp(command[0], command)
    shown, read, deadline = b"", 0, time.time() + 120
    while True:
        if time.time() > deadline:
            os.kill(pid, signal.SIGKILL)
            os.waitpid(pid, 0)
            sys.stdout.buffer.write(shown)
            return 124
        if not select.select([terminal], [], [], 1)[0]:
            continue
        try:
            more = os.read(terminal, 4096)
        except OSError:  # Linux: the command has ended
            more = b""
        if not more:
            break
        shown += more
        while answers and answers[0][0].encode() in shown[read:]:
            read = len(shown)
            time.sleep(pause)
            os.write(terminal, answers.pop(0)[1].encode() + b"\n")
    code = os.waitstatus_to_exitcode(os.waitpid(pid, 0)[1])
    sys.stdout.buffer.write(shown)
    return 125 if answers and code == 0 else code


if __name__ == "__main__":
    sys.exit(main())
