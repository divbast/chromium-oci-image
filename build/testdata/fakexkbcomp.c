// SPDX-License-Identifier: BSD-2-Clause
// SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee>

// fakexkbcomp stands in for xkbcomp: it writes its argv, one word a line,
// then a line "--env--", then its environment, one variable a line, to
// the file beside it named as it is with ".out" after, and exits 0. It
// finds that file from /proc/self/exe, so it needs no environment.
#define _POSIX_C_SOURCE 200809L
#include <limits.h>
#include <stdio.h>
#include <string.h>
#include <unistd.h>

extern char **environ;

int main(int argc, char **argv)
{
    char path[PATH_MAX];
    ssize_t n = readlink("/proc/self/exe", path, sizeof path - 5);
    FILE *f;

    if (n <= 0) {
        return 3;
    }
    memcpy(path + n, ".out", 5);
    if ((f = fopen(path, "w")) == NULL) {
        return 3;
    }
    for (int i = 0; i < argc; i++) {
        fprintf(f, "%s\n", argv[i]);
    }
    fprintf(f, "--env--\n");
    for (char **e = environ; *e != NULL; e++) {
        fprintf(f, "%s\n", *e);
    }
    return fclose(f) == 0 ? 0 : 3;
}
