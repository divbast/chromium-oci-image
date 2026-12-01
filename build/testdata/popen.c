// SPDX-License-Identifier: BSD-2-Clause
// SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee>

// popen CMD: runs CMD as the X server's Popen does, execl("/bin/sh", "sh",
// "-c", CMD) in a forked child that exits 127 when that returns, and
// exits with the child's code. The child prints execl's errno, by name,
// when it returns.
#define _POSIX_C_SOURCE 200809L
#include <errno.h>
#include <stdio.h>
#include <string.h>
#include <sys/wait.h>
#include <unistd.h>

int main(int argc, char **argv)
{
    pid_t pid;
    int status;

    if (argc != 2) {
        return 2;
    }
    pid = fork();
    if (pid < 0) {
        return 2;
    }
    if (pid == 0) {
        execl("/bin/sh", "sh", "-c", argv[1], (char *) NULL);
        fprintf(stderr, "execl: %s\n", errno == EACCES ? "EACCES" : strerror(errno));
        _exit(127);
    }
    if (waitpid(pid, &status, 0) != pid || !WIFEXITED(status)) {
        return 2;
    }
    return WEXITSTATUS(status);
}
