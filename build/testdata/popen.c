// SPDX-License-Identifier: BSD-2-Clause
// SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee>

// popen MODE CMD: runs CMD as the X server's Popen does, with execl in a
// forked child that exits 127 when that returns, and exits with the
// child's code. The child prints execl's errno, by name, when it returns.
// MODE is the execl call:
//
//   sh     execl("/bin/sh", "sh", "-c", CMD), as the server calls it
//   path   execl("/bin/bash", "sh", "-c", CMD): another path
//   argv0  execl("/bin/sh", "bash", "-c", CMD): another argv[0]
//   flag   execl("/bin/sh", "sh", "-e", CMD): another flag
//   five   execl("/bin/sh", "sh", "-c", CMD, "x"): a fifth argument
#define _POSIX_C_SOURCE 200809L
#include <errno.h>
#include <stdio.h>
#include <string.h>
#include <sys/wait.h>
#include <unistd.h>

static void run(const char *mode, const char *cmd)
{
    if (strcmp(mode, "sh") == 0) {
        execl("/bin/sh", "sh", "-c", cmd, (char *) NULL);
    } else if (strcmp(mode, "path") == 0) {
        execl("/bin/bash", "sh", "-c", cmd, (char *) NULL);
    } else if (strcmp(mode, "argv0") == 0) {
        execl("/bin/sh", "bash", "-c", cmd, (char *) NULL);
    } else if (strcmp(mode, "flag") == 0) {
        execl("/bin/sh", "sh", "-e", cmd, (char *) NULL);
    } else if (strcmp(mode, "five") == 0) {
        execl("/bin/sh", "sh", "-c", cmd, "x", (char *) NULL);
    } else {
        fprintf(stderr, "no mode %s\n", mode);
        _exit(2);
    }
}

int main(int argc, char **argv)
{
    pid_t pid;
    int status;

    if (argc != 3) {
        return 2;
    }
    pid = fork();
    if (pid < 0) {
        return 2;
    }
    if (pid == 0) {
        run(argv[1], argv[2]);
        fprintf(stderr, "execl: %s\n", errno == EACCES ? "EACCES" : strerror(errno));
        _exit(127);
    }
    if (waitpid(pid, &status, 0) != pid || !WIFEXITED(status)) {
        return 2;
    }
    return WEXITSTATUS(status);
}
