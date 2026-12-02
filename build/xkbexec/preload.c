// SPDX-License-Identifier: BSD-2-Clause
// SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee>

// xkbcomp-exec.so is preloaded into Xvfb alone. The X server compiles its
// keymap by running xkbcomp through /bin/sh, with execl("/bin/sh", "sh",
// "-c", cmd) in the child its Popen forks, and the image has no shell.
// This library's execl takes that call, and when cmd is exactly the
// server's xkbcomp command, runs xkbcomp itself with the argv the shell
// would have given it, and an empty environment. Every other execl is
// refused: it returns -1 with errno EACCES, and the server's caller then
// exits 127, as it does when the shell is missing.

#include <errno.h>
#include <stdarg.h>
#include <string.h>
#include <unistd.h>

#include "xkbcmd.h"

// XKBCOMP is the image's xkbcomp, which the tests change.
#ifndef XKBCOMP
#define XKBCOMP "/usr/bin/xkbcomp"
#endif

__attribute__((visibility("default"))) int execl(const char *path, const char *arg, ...)
{
    // The one call taken has exactly these four arguments: sh, -c, the
    // command and the NULL that ends them
    const char *a[4] = {arg, NULL, NULL, NULL};
    size_t n = 1;
    va_list ap;

    va_start(ap, arg);
    while (a[n - 1] != NULL && n < 4) {
        a[n] = va_arg(ap, const char *);
        n++;
    }
    va_end(ap);
    if (n == 4 && a[3] == NULL && strcmp(path, "/bin/sh") == 0 &&
        strcmp(a[0], "sh") == 0 && strcmp(a[1], "-c") == 0) {
        char buf[XKBCMD_MAX];
        char *argv[XKBCMD_ARGS + 1];
        // xkbcomp needs no environment, and gets none: LD_PRELOAD goes no
        // further than Xvfb
        char *env[] = {NULL};
        if (xkbcmd_parse(a[2], XKBCOMP, buf, sizeof buf, argv) == 0) {
            return execve(XKBCOMP, argv, env);
        }
    }
    errno = EACCES;
    return -1;
}
