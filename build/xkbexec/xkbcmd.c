// SPDX-License-Identifier: BSD-2-Clause
// SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee>

// The X server compiles a keymap by handing /bin/sh one command, which
// xkb/ddxLoad.c's RunXkbComp builds as
//
//   "<bindir>/xkbcomp" -w <level> "-R<xkbdir>" -xkm "-" -em1 "<msg>"
//       -emp "<msg>" -eml "<msg>" "<outdir>/server-<display>.xkm"
//
// with one space between words. xkbcmd_parse splits that command and only
// that: each word is either bare, of characters no shell treats
// specially, or wholly in double quotes, holding none of the characters a
// shell treats specially inside them. So the argv it gives is the one
// /bin/sh would have given xkbcomp, and anything else is refused.

#include "xkbcmd.h"

#include <string.h>

// bare reports whether c may stand in a bare word.
static int bare(char c)
{
    return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') ||
           strchr("/-_.,:=+", c) != NULL;
}

// quoted reports whether c may stand inside double quotes: printable, and
// none of the four characters a shell reads there.
static int quoted(char c)
{
    return c >= 0x20 && c < 0x7f && c != '"' && c != '\\' && c != '$' && c != '`';
}

// digits reports whether s is 1 to max decimal digits.
static int digits(const char *s, size_t max)
{
    size_t n = strspn(s, "0123456789");
    return n > 0 && n <= max && s[n] == '\0';
}

// output reports whether s is <dir>server-<display>.xkm, in one of the
// two folders the server writes its keymap to.
static int output(const char *s)
{
    static const char *const dirs[] = {"/tmp/", "/var/lib/xkb/"};
    static const char prefix[] = "server-", suffix[] = ".xkm";

    for (size_t i = 0; i < sizeof dirs / sizeof dirs[0]; i++) {
        size_t d = strlen(dirs[i]);
        if (strncmp(s, dirs[i], d) != 0 || strncmp(s + d, prefix, sizeof prefix - 1) != 0) {
            continue;
        }
        const char *n = s + d + sizeof prefix - 1;
        size_t len = strspn(n, "0123456789");
        return len > 0 && len <= 10 && strcmp(n + len, suffix) == 0;
    }
    return 0;
}

int xkbcmd_parse(const char *cmd, const char *xkbcomp, char *buf, size_t size,
                 char *argv[XKBCMD_ARGS + 1])
{
    const char *p = cmd;
    char *out = buf;
    size_t n = 0;

    if (strlen(cmd) >= size) {
        return -1;
    }
    for (;;) {
        char *word = out;
        if (n == XKBCMD_ARGS) {
            return -1;
        }
        if (*p == '"') {
            for (p++; *p != '"'; p++) {
                if (!quoted(*p)) {
                    return -1;
                }
                *out++ = *p;
            }
            p++;
        } else {
            for (; *p != ' ' && *p != '\0'; p++) {
                if (!bare(*p)) {
                    return -1;
                }
                *out++ = *p;
            }
            if (out == word) {
                return -1;
            }
        }
        *out++ = '\0';
        argv[n++] = word;
        if (*p == '\0') {
            break;
        }
        if (*p != ' ' || *++p == '\0') {
            return -1;
        }
    }
    argv[n] = NULL;
    if (n != XKBCMD_ARGS) {
        return -1;
    }
    if (strcmp(argv[0], xkbcomp) != 0 || strcmp(argv[1], "-w") != 0 || !digits(argv[2], 2) ||
        strcmp(argv[2], "0") == 0 || (argv[2][1] != '\0' && strcmp(argv[2], "10") != 0) ||
        strncmp(argv[3], "-R/", 3) != 0 || strcmp(argv[4], "-xkm") != 0 ||
        strcmp(argv[5], "-") != 0 || strcmp(argv[6], "-em1") != 0 ||
        strcmp(argv[8], "-emp") != 0 || strcmp(argv[10], "-eml") != 0 || !output(argv[12])) {
        return -1;
    }
    return 0;
}
