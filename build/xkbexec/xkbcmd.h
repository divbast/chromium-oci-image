// SPDX-License-Identifier: BSD-2-Clause
// SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee>

#ifndef XKBCMD_H
#define XKBCMD_H

#include <stddef.h>

// XKBCMD_ARGS is how many words the X server's keymap command has.
#define XKBCMD_ARGS 13

// XKBCMD_MAX is the longest command, with its terminating NUL, that
// xkbcmd_parse takes: far past the server's, whose paths are at most
// PATH_MAX each.
#define XKBCMD_MAX 8192

// xkbcmd_parse splits cmd, the command the X server hands /bin/sh to
// compile a keymap, into the argv /bin/sh would give xkbcomp, in buf, of
// size bytes, with argv[XKBCMD_ARGS] NULL. It returns 0, or -1 for any
// command that is not exactly that command's shape with xkbcomp as its
// binary.
int xkbcmd_parse(const char *cmd, const char *xkbcomp, char *buf, size_t size,
                 char *argv[XKBCMD_ARGS + 1]);

#endif
