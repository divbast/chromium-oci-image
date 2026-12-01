// SPDX-License-Identifier: BSD-2-Clause
// SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee>

// fakexkbcomp stands in for xkbcomp: it writes its argv, one word a line,
// to the file FAKE_OUT names, and exits 0.
#include <stdio.h>
#include <stdlib.h>

int main(int argc, char **argv)
{
    const char *path = getenv("FAKE_OUT");
    FILE *f;

    if (path == NULL || (f = fopen(path, "w")) == NULL) {
        return 3;
    }
    for (int i = 0; i < argc; i++) {
        fprintf(f, "%s\n", argv[i]);
    }
    return fclose(f) == 0 ? 0 : 3;
}
