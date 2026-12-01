<!-- SPDX-License-Identifier: BSD-2-Clause -->
<!-- SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee> -->

# chromium-oci-image

Debian's Chromium in a container image that runs with no Linux
capabilities, no new privileges, a read-only root filesystem and a
non-root user, and still keeps both of Chromium's sandbox layers. Other
divbast images, such as changedetection.io, are to connect to it over the
Chrome DevTools Protocol.

The image is to be published as `ghcr.io/divbast/chromium`. It is not
published yet. Its launcher, `divbast-chromium`, serves DevTools
connections on port 3000 and starts one sandboxed Chromium for each. It
needs the seccomp profile `chromium-seccomp.json`, which
`divbast-chromium seccomp-profile` prints; without it, the launcher
stops at start and says so in one line.

## Base

The image is Docker Hardened Images' `static` image with glibc, on Debian
13, which holds nothing but glibc, libgcc, CA certificates, time zones and
the `nonroot` user, with no shell and no package manager. Chromium comes
from DHI's Playwright image, which installs Debian's `chromium` package:
the build copies `chromium`, `chromium-common` and every package they
depend on out of it, file by file as the package lists name them, with
each package's record, so scanners see every package. Xvfb, for Chromium
with a window, and the Noto core, CJK and colour emoji fonts come from
DHI's package repository, each pinned to an exact version. Every image the
build uses is pinned by tag and digest, and CI checks Docker's signature
on each before it builds.

Xvfb compiles its keyboard map by running `xkbcomp` through `/bin/sh`,
and the image has no shell. So the image adds one small library of its
own, `xkbcomp-exec.so`, built from this repository's C source, and the
launcher loads it into Xvfb alone. When Xvfb asks the shell to run its
one `xkbcomp` command, the library checks the command has exactly that
shape and runs `xkbcomp` itself, with the same arguments the shell would
have given it. It refuses every other command, and no shell ever runs.
It is built with the usual hardening, which the build checks.

Only what the image uses ships. The build keeps Chromium, Xvfb, the fonts
and the libraries those programs load, which it finds by running the
system's own loader over every program and library it keeps, and the
data files those libraries read. The loader only shows the libraries a
program is linked against. A library a program opens only while it
runs is not found this way, so its package is named by hand in the
Containerfile's list. No file or directory in the image is setuid or
setgid, and the build fails if one is.

### What the image leaves out

Debian's Chromium packages ask for more than Chromium needs in a
container. The image leaves these out:

- systemd, its init and service tools, and the older init scripts
- `mount`, `ps`, `top` and the other disk and process tools
- the D-Bus message bus servers; Chromium keeps the D-Bus library it
  talks with
- debconf, the Debian package configuration tool, and PAM, the login
  library, with its modules and its setgid password helper
- the desktop helpers: `xdg-open` and its tools, the small X programs
  such as `xprop`, the settings store, the image loaders, the colour
  service and the file type database
- GTK 3 and its icon themes. Chromium does not need GTK, with or
  without a window: under Xvfb it draws its window and toolbar itself
- Mesa's OpenGL drivers and LLVM, which they need: Chromium draws pages
  with its own software renderer, SwiftShader, which it ships, and its
  screenshots and WebGL are the same with or without Mesa. GBM's GPU
  driver file goes with them
- Kerberos's SPAKE login plugin, and the OpenSSL library only it loads
- the two keyboard viewers in Xvfb's keyboard tools, and the old X
  toolkit libraries only they load
- fontconfig's command-line tools: the font cache is built when the image
  is built
- the Wayland client libraries, the Vulkan loader (Chromium ships its
  own) and the other libraries nothing in the image loads

## The seccomp profile

Chromium's sandbox has two layers. The outer one puts each renderer in its
own user, PID and network namespaces, inside an empty directory; the inner
one, seccomp-bpf, limits the system calls each renderer can make. Without
capabilities, the outer layer needs a few system calls that the default
seccomp filters of Docker and Podman refuse, so under them Chromium stops
at start.

[`chromium-seccomp.json`](chromium-seccomp.json) is Docker's default
profile with one rule added, which allows `clone`, `unshare` and
`chroot`, and nothing else. divbast's shared checks would allow two more,
`clone3` and `setns`, but Chromium was tested without each of the five in
turn, under Docker and rootless Podman on both amd64 and arm64, and only
these three are needed. Run the image with it:

```bash
docker run --rm \
  --cap-drop ALL --read-only \
  --security-opt no-new-privileges \
  --security-opt seccomp=chromium-seccomp.json \
  --user 65532:65532 \
  --tmpfs /tmp:size=256m,noexec,nosuid,nodev \
  -e HOME=/tmp \
  localhost/chromium:dev \
  --headless --disable-gpu --disable-dev-shm-usage --disable-crash-reporter \
  --user-data-dir=/tmp/p --dump-dom 'data:text/html,<p>hi</p>'
```

Podman takes the same command with `--read-only-tmpfs=false` after
`--read-only`. Kubernetes takes the file as a `Localhost` seccomp profile.

Without the profile, Chromium stops rather than run without its sandbox:
under Docker's default filter it says `No usable sandbox`, and under
rootless Podman's it stops on `chroot`. It never falls back to running
unsandboxed.

The file is generated: `go -C test run ./cmd/divbast-seccomp-profile`
writes it from the copy of Docker's default profile that divbast/ci
pins, so it moves when that pin moves, in the same Renovate pull
request, and `just lint` fails when it is out of date.

## Tests

The acceptance suite runs the image under Docker and rootless Podman,
with no capabilities, no new privileges, a read-only root and uid 65532:

- `TestSandboxUnderProfile`: with the profile, Chromium loads a page,
  prints its DOM and exits 0, and its renderers log
  `Activated seccomp-bpf sandbox for process type: renderer`
- `TestNoSandboxWithoutProfile`: without it, Chromium exits with an
  error, prints no page, and starts no renderer. Each engine's filter
  stops it at a different point, so the test checks only what both
  have in common

The other tests run the launcher, `divbast-chromium serve`, with the
profile, and connect to it the way changedetection.io's two clients do.
A second container serves the test pages, and acts as an HTTP proxy and
a SOCKS5 proxy. The two containers share a network with no route out.
A small test program, run inside the launcher's container, speaks the
Chrome DevTools Protocol and reads `/proc` for what only the inside can
see.

- Connections:
  - `TestPlaywrightStyleSession` and `TestPyppeteerStyleSession`: a
    client connects as Playwright does, with compression, attaching to
    each page as Playwright's connect_over_cdp does, or as pyppeteer
    does, without compression. It opens a page, loads a test page,
    takes a screenshot of the whole page and runs JavaScript in it
  - `TestOptionRefused` and `TestBadValueRefused`: an option the
    launcher does not take, or a value out of range, is refused with
    400. The answer and the one log line name the option, never its
    value, and no browser starts
  - `TestTokenMissing`, `TestTokenWrong` and `TestTokenFileCR`: a
    missing or wrong token is refused with 401, and no log line holds a
    token. A token file that ends in one `\r\n` works; a token with a
    stray `\r` stops the launcher at start, in one line
  - `TestTimeoutEndsSession`: with `timeout=10000`, the launcher closes
    the connection after 10 s with a normal close that names the
    timeout, stops its browser and logs one line
- The sandbox and the display:
  - `TestEveryRendererSandboxed`: every renderer is in a process and a
    user namespace of its own, with its own seccomp-bpf filters on top
    of the container's, as `/proc` shows
  - `TestHeadfulByEnv` and `TestHeadfulByOption`: with
    `CHROME_HEADFUL=true`, or `headful=true` in the URL, Chromium draws
    on an Xvfb of its own. The Xvfb listens on no TCP port, and it lets
    in only a client that has the connection's cookie
- The egress filter:
  - `TestPrivateAddressRefused`: a page cannot reach an address off the
    public internet: not directly, by a name, by a redirect, as an image
    or through a browser context's proxy. A proxy in the URL at such an
    address is refused with 400
  - `TestAllowRestrictedLetsThrough`: with
    `ALLOW_IANA_RESTRICTED_ADDRESSES=true`, each of those gets through
  - `TestChainedProxyByURL` and `TestChainedProxyByCDP`: an HTTP or
    SOCKS5 proxy named in the URL, or by a browser context, gets every
    request. A context's bypass list sends the hosts it names direct,
    and the filter still checks them
- Limits, crashes and stopping:
  - `TestQueue`, `TestQueueTimeout` and `TestDropExcess`: past
    `MAX_CONCURRENT_CHROME_PROCESSES`, a connection waits for a free
    slot, or is refused with 503 and `Retry-After` once
    `CONNECTION_QUEUE_TIMEOUT` passes, or at once with
    `DROP_EXCESS_CONNECTIONS=true`
  - `TestCrashedBrowserLeavesNothing`: when one connection's renderers
    and browser are killed, its client is told, its slot is freed and
    another connection carries on. Once all are closed, no process,
    zombie or profile is left
  - `TestFiftyConnectionsLeaveNothing`: after 50 connections, some with
    a window, nothing is left: no Chromium, Xvfb, zombie, profile or X
    lock file
  - `TestSIGTERMWithOpenSessions`: on SIGTERM with connections open, the
    launcher closes them, stops every browser, and exits 0
  - `TestHealthFailureLines`: `divbast-chromium health` prints nothing
    when healthy. When the launcher is not running, or its last browser
    could not start, it prints one line and exits 1

## The pipeline

Three workflows, each a short caller of divbast/ci's reusable workflow of
the same purpose, at one pinned release of it:

- `build.yml` calls `app-check.yml` on every push, pull request, daily slot
  and button run: lint, the image built for amd64 and arm64 once every
  image it builds from is verified, the acceptance suite against each
  under Docker and rootless Podman, and the scan. Its `required` job is
  the one check `main`'s ruleset requires. From the daily slot and the
  button, on `main`, it then calls `app-publish.yml`, which rehearses
  until the image is ready to publish.
- `renovate.yml` runs Renovate.
- `stall.yml` fails, and GitHub emails you, when a Renovate pull request
  has been open more than 14 days or red or pending for more than a day, or
  when Renovate has not succeeded in a day.

### Dependency updates

Renovate opens a pull request for each pin that moves: the DHI images'
digests, the Xvfb and font packages, divbast/ci, and the tools in
`mise.toml`. It merges its own pull requests once every check passes,
while the repository variable `CHROMIUM_AUTOMERGE` is `enabled`; any other
value stops merging from the next run:

    gh variable set CHROMIUM_AUTOMERGE --body disabled

A new major of divbast/ci and a raise of `go.mod`'s `go` line wait for
approval on the Dependency Dashboard first.

### Renovate times

Each divbast repository runs Renovate daily at a time of its own, in UTC,
so that GitHub's late batches do not start them together. divbast/ci and
divbast/renovate-config come first, so that their releases land before the
others run. A new repository takes a time that is not in the table, after
the last one and before its own daily slot.

| Repository | Time (UTC) | Repository | Time (UTC) |
|---|---|---|---|
| ci | 16:05 | renovate-config | 16:12 |
| .github | 16:19 | infra | 16:26 |
| frankenphp | 16:33 | baikal | 16:40 |
| librespeed | 16:47 | oci-image-template | 16:54 |
| writefreely | 17:01 | sonarr | 17:08 |
| radarr | 17:15 | lidarr | 17:22 |
| prowlarr | 17:29 | sabnzbd | 17:36 |
| calibre | 17:43 | pisati | 17:50 |
| bazarr | 17:57 | native-tools | 18:04 |
| seerr | 18:11 | chromium | 18:18 |

## Development

- `just setup` fetches divbast/ci into `.ci/` at the commit the workflows
  pin, then installs the pinned toolchain from `mise.toml`.
- `just build` builds the image, `localhost/chromium:dev`, without
  verifying the images it builds from; `just ci-tools &&
  .ci/bin/divbast-verify-images` does, with `DHI_USERNAME` and `DHI_TOKEN`
  set.
- `just test` builds, then runs the acceptance suite against the image,
  under `ENGINE`, docker unless it says podman.
- `just lint` runs every lint gate, and needs a running Docker daemon
  logged in to dhi.io, for `docker build --check`.
- `just scan` reads the published image with
  [skopeo](https://github.com/containers/skopeo), which must be on `PATH`;
  so must it for `just ci`.
- `just ci` runs every gate, the scan included. Run it before committing.

The recipes that call GitHub, pinact's and zizmor's, read a fine-grained
personal access token from `GITHUB_TOKEN`: divbast/ci's README says which,
and how to pass it.

## AI/LLM Disclosure

This project was developed with significant LLM involvement. Each git commit contains an `Assisted-by:` tag detailing the particular model/tool used.

## Licence

Copyright 2026 Aryan Ameri.

[BSD-2-Clause](LICENSES/BSD-2-Clause.txt)

This project is [REUSE](https://reuse.software/) compliant.
