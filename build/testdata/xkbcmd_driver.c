// SPDX-License-Identifier: BSD-2-Clause
// SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee>

// xkbcmd_driver XKBCOMP CMD: runs the parser on CMD and prints the argv it
// gives, one word a line, exiting 0; or exits 1 when it refuses CMD.
#include <stdio.h>

#include "../xkbexec/xkbcmd.h"

int main(int argc, char **argv)
{
    char buf[XKBCMD_MAX];
    char *out[XKBCMD_ARGS + 1];

    if (argc != 3) {
        return 2;
    }
    if (xkbcmd_parse(argv[2], argv[1], buf, sizeof buf, out) != 0) {
        return 1;
    }
    for (int i = 0; out[i] != NULL; i++) {
        printf("%s\n", out[i]);
    }
    return 0;
}
