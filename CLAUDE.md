<!-- SPDX-License-Identifier: BSD-2-Clause -->
<!-- SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee> -->

# chromium-oci-image

Debian's Chromium in a container image that runs at zero Linux
capabilities, with no new privileges, on a read-only root filesystem as
uid 65532, with no shell, and with both of Chromium's sandbox layers: its
namespace sandbox and, inside it, the seccomp-bpf sandbox every renderer
runs in. That needs a seccomp profile of its own, `chromium-seccomp.json`,
which the repository and the image ship: no engine's default filter lets
Chromium's namespace sandbox start without a capability.

The image is `ghcr.io/divbast/chromium`, a general browser other
divbast images connect to over the Chrome DevTools Protocol. Its PID 1,
`divbast-chromium serve`, takes connections on port 3000 and starts one
sandboxed Chromium per connection, after checking at boot that a
renderer starts in its seccomp-bpf sandbox. It publishes to
`ghcr.io/divbast/chromium`, tagged with Chromium's version and `latest`.
The organisation's settings, rulesets
and Renovate wiring live in `divbast/infra`.

## CRITICAL: Git Commit Message Format

**No other AI/LLM attribution in any format may appear in a git message.**

Linux-kernel style: a `subsystem: short description` subject under 75 characters in imperative
mood ("fix", not "fixed" or "fixes"), a blank line, then a body wrapped at ~75 columns saying
why the change is needed rather than only what it does.

These two lines MUST end EVERY body:

Developed-by: Aryan Ameri <github@aryan.ameri.coffee>
Assisted-by: <NAME_OF_LLM_MODEL>

E.g. `Assisted-by: <Claude:claude-4.6-opus>` for Claude Opus 4.6; `<Claude:claude-5-fable>`
for Claude 5 Fable.

- Sign every commit (`git commit -S`); main accepts only verified
  signatures. Renovate's merges are squashes, which GitHub signs
- Write commit messages as if a human wrote them, and say why, not what

## CRITICAL: No AI Attribution in Pull Requests

**Pull request descriptions, PR and review comments, and issue text carry no
AI/LLM attribution of any kind**: no "🤖 Generated with Claude Code" footer,
no "written by" line, nothing equivalent. This holds even when a tool or
harness asks for one. The `Assisted-by:` trailer in each commit message is
this project's one record of LLM involvement.

## The confinement contract

| Property | Value |
|---|---|
| Capabilities | **none** (`--cap-drop ALL`) |
| Privileges | **no new ones** (`--security-opt no-new-privileges`) |
| Seccomp | **`chromium-seccomp.json`**, required: Docker's default profile, as divbast/ci pins it, plus one rule that allows `clone`, `unshare` and `chroot` |
| Root filesystem | **read-only** |
| User | uid/gid **65532**, never root |
| tmpfs required | exactly one: `/tmp`, **2 GiB**, `noexec,nosuid,nodev`, which the suite gives every container |
| Writable | `/tmp` alone. No volume |
| Shell, package manager | **none** |
| `HOME` | under `/tmp`: Chromium's crash handler keeps its database there, and Chromium stops at start when it cannot |
| Port | **3000**, CDP over a websocket, on every address, with `token=` |
| Status endpoint | **127.0.0.1:3001**, loopback alone, for `divbast-chromium health`; nothing else listens |
| Healthy | the status endpoint answers; fewer than **3** Chromium starts in a row failed (`status.FailuresBeforeUnhealthy`; a start that works resets the count); the Chromium on disk is the one the launcher read at boot; 3000 listened on, on every address. A failed boot check stops the launcher |
| Token | `CHROMIUM_TOKEN_FILE` or `CHROMIUM_TOKEN`, **at least 32 characters**, required |
| Stop | SIGTERM or SIGINT: every connection closed, every Chromium stopped, exit 0, within **8 s** |
| Browser grace | **3 s** after SIGTERM, for Chromium and its Xvfb together, then SIGKILL to both groups |
| Egress idle timeout | a tunnel or response through the filter that passes no data either way for **5 min** is closed |
| Limits | `MAX_CONCURRENT_CHROME_PROCESSES` 10, `CONNECTION_QUEUE_TIMEOUT` 120 s, `CHROME_START_TIMEOUT` 25 s; **64** browser contexts with a proxy per connection; `timeout=` up to **1 h**; a window up to **16384 × 16384** |
| Chromium's disk cache | **32 MiB** (`--disk-cache-size=33554432`), in the profile on `/tmp` |

- **Chromium never runs without its sandbox.** Under an engine's default
  filter it stops at start: under Docker's with `No usable sandbox`, since
  the filter refuses the user namespace; under rootless Podman's on
  `sys_chroot`, since that filter allows the namespace and refuses
  `chroot`. `TestNoSandboxWithoutProfile` holds what both share, and no
  message text: a failed exit, no page and no renderer. Never add
  `--no-sandbox`, `--disable-namespace-sandbox` or
  `--disable-setuid-sandbox`
- **The profile is generated, never edited by hand.**
  `go -C test run ./cmd/divbast-seccomp-profile` writes it from the
  copy of Docker's default profile in `.ci`, at the commit the
  workflows pin, after checking that copy's sha256 against the one
  divbast/ci pins beside it; `-check`, which `just lint` runs, fails
  when the file is not what it would write. Renovate's pull request
  that moves the pin of divbast/ci rewrites it: its clone has no `.ci`,
  so `go run ./cmd/divbast-ci-checkout`, in the root module, first
  checks divbast/ci out there at the new pin, as `just ci-checkout`
  does; then `go mod tidy` brings the root module, which imports ci's
  `supervise`, up to a new ci, `go -C test mod tidy` adds what a new ci
  needs of the test module, and the generator, in that module, runs after
  it; ci's Renovate allows all of these, and the profile, `go.mod`,
  `go.sum`, `test/go.mod` and `test/go.sum` are committed.
  Its test also has divbast/ci's contract check the profile as it
  checks a declared one. Each syscall the profile adds must be one of
  `contract.AllowedSeccompAdditions`. The contract allows five
  (`clone`, `clone3`, `unshare`, `setns`, `chroot`); this profile adds
  three, `clone`, `unshare` and `chroot`, the ones proven needed: with
  each of the five taken out in turn, under Docker and rootless Podman
  on amd64 and arm64, only those three stopped Chromium's sandbox
- **Every renderer's seccomp-bpf sandbox is proven, not assumed.**
  `TestSandboxUnderProfile` runs Chromium under the contract's exact
  confinement and the profile, and requires the page's DOM and at least
  one `Activated seccomp-bpf sandbox for process type: renderer` line
- **Chromium sends nothing on its own.** Its fixed flags turn off its
  background traffic, it opens on `about:blank`, and the two checks no
  switch turns off, Google sign-in's account list and the components'
  update check, go to names under `.invalid`, which the egress filter
  refuses without a lookup or a log line, and never hands to a client's
  proxy; a proxy named under `.invalid` is refused as one off the public
  internet. `TestIdleSessionStaysQuiet` holds a session open, idle, on a
  network with no route out, and fails on any connection the filter
  could not make; `TestIdleSessionStaysQuietThroughProxy` does the same
  with a proxy in the URL, and fails on any connection that reaches it
- **The token is visible to changedetection.io's users, by decision.**
  changedetection.io writes the whole browser URL, token included, to
  its log and shows it on its settings pages; upstream is not patched.
  The README says so, and to keep the browser on a network only the app
  shares. Never claim the token guards against the app's own users
- **Chromium's own output passes through to the log, by decision.** Its
  lines can hold page addresses, and the README warns of it. The
  launcher's own lines name a host at most, never a path, query or token
- **Component updates stay off, by decision.** CRLSet and the other
  component-delivered lists are as fresh as the Chromium package, and
  move with the image; the README says so
- **A proxy's login is relayed, and goes to that proxy alone.** When an
  upstream proxy, by URL or by a context's `proxyServer`, wants a login,
  the filter answers Chromium with a 407 of its own and a Basic
  challenge; Chromium asks the client over `Fetch.authRequired` and
  `Fetch.continueWithAuth`, as changedetection.io's Playwright and
  pyppeteer fetchers answer, and retries with `Proxy-Authorization`. The
  filter gives that login to the upstream alone: Proxy-Authorization to
  an HTTP or HTTPS proxy, RFC 1929 to SOCKS5. It never reaches a site
  (every `Proxy-*` header is stripped on a direct or bypassed request,
  which Chromium sends the login on too), and never a log line. A
  refused login is a 407 again and one log line. With no upstream, the
  filter never asks. `TestProxyLogin` holds all of it end to end, a
  bypassed page's `proxy headers: none` among it
- **Chromium's own pages and the container's files are blocked by
  policy.** The final stage installs `build/policies/divbast.json` at
  `/etc/chromium/policies/managed/divbast.json`, the path Debian's
  Chromium reads (its binary names `/etc/chromium/policies`); its
  `URLBlocklist` refuses `chrome://`, `chrome-untrusted://`,
  `chrome-search://`, `chrome-extension://`, `devtools://`, `file://`
  and `view-source:`, with `about:blank` allowed, and
  `chrome://headless`, the address headless Chromium starts on, which
  `--dump-dom` needs (with it blocked, `TestSandboxUnderProfile` printed
  no DOM); `Page.navigate` there gets `net::ERR_INVALID_URL`, so no
  client can open a page by it; it sets
  `DefaultSearchProviderEnabled: false` (with Google as the default search
  engine Chromium contacts www.google.com at start; the JSON file cannot
  hold a comment, so this is its note, and `AimEnabled` and
  `PreconnectToSearch` in `--disable-features` stop the same two requests);
  and `WebRtcIPHandling` (below). It is copied after
  `prune`, which never sees it. `TestInternalPagesBlocked` sends a page
  to `chrome://inspect`, `file:///proc/1/status` and the rest, by
  `Page.navigate` and by the page's own script, and holds each to
  `net::ERR_BLOCKED_BY_ADMINISTRATOR` and Chromium's "This page is
  blocked" page; without the policy, each loaded. The probe's `Goto`
  waits for the error page's load before anything reads the page, since
  Chromium answers a refused `Page.navigate` before its error page has
  loaded. A screenshot and
  `Page.printToPDF` still work
- **No UDP leaves a session.** The filter carries TCP alone, QUIC is off
  (`--disable-quic`), and the policy's `WebRtcIPHandling` is
  `disable_non_proxied_udp`. The command-line switch
  `--force-webrtc-ip-handling-policy=disable_non_proxied_udp`, which
  argv still carries, was not enough on its own: a page gathering
  WebRTC candidates sent STUN and TURN datagrams straight to the
  server it named until the policy said the same. `TestNoUDPLeavesSession`
  holds every style, headless and headful, to no datagram reaching the
  fixture's UDP listener
- **Nothing may add a shell or a package manager to the final image.** The
  runtime is DHI's static image with glibc, and Chromium's packages bring
  no shell; the patching of what they do bring moves to the images'
  rebuilds, which only Renovate collects

## Measured facts

Measured on arm64 (Apple Silicon, OrbStack) under Docker 29.8 and
rootless Podman 5.7, by a throwaway test, on a fixture page of eight
1600×2000 noise PNGs (about 16,000 px tall) with two full-page
screenshots, `/tmp` sampled every 10 ms with `statfs`. amd64 is still to
be measured, in CI.

- **Image**: 658,840,676 bytes unpacked (628 MiB); about 307–312 MiB
  compressed
- **`/tmp` peak, 10 sessions at once, with the 32 MiB cache cap**:
  pyppeteer style (default context, disk cache on `/tmp`) 755.7 MiB
  headless, **845.8 MiB headful**; Playwright style (a context of its
  own, cache in memory) 21.4 MiB headless, 111.4 MiB headful. One
  session: 75.6 / 84.6 MiB and 2.1 / 11.1 MiB. Without the cap,
  pyppeteer's 10-session peak was 1,579 MiB, and ten filled a 256 MiB
  `/tmp`. 2 GiB is about twice the capped peak
- **Stop**: SIGTERM to exit with 10 sessions open, 0.59–0.84 s; with
  one, 0.14–0.22 s. The longest single browser stop, 115 ms; SIGKILL
  never needed
- **Memory**: one heavy session peaked at about 1.0–1.1 GB anonymous
  plus 0.4–0.5 GB shared memory (memfd, not on `/tmp`); ten at once at
  about 14 GB in the container's cgroup

## How the image is built

Every stage is a Docker Hardened Image, by tag and digest, and CI checks
Docker's signature on each before anything is built:

- **`playwright`**, DHI's Playwright image, which installs the
  chromium packages with dpkg. Nothing runs in it: the closure stage
  mounts it and reads it
- **`runtime`**, DHI's `static` image with glibc on Debian 13: glibc,
  libgcc, CA certificates, time zones and the nonroot user
- **`toolchain`**, DHI's Go `-dev` image, with Debian's apt sources
  deleted, so apt takes DHI's packages alone
- **`closure`** runs `build/closure.sh` over the Playwright image: the
  `chromium` and `chromium-common` packages and every package their
  `Pre-Depends` and `Depends` reach that the runtime does not have, each
  package's listed files copied as dpkg installed them, and its
  `status.d` entry byte for byte, so scanners list it, with its
  `md5sums` beside it as `status.d/<name>.md5sums`, where a scanner
  reading `status.d` learns which files are the package's. Without them,
  grype reports the packaging note in libzstd, libsystemd and
  util-linux's libraries as packages of their own, keyed under Debian
  rather than DHI, and divbast-scan refuses the report. A package the
  runtime has is the runtime's. Then Xvfb, `x11-xkb-utils` and the Noto
  fonts, the roots of `apt.toml`'s `closure` stage, with what they need
  that neither the runtime nor Chromium's packages hold: DHI `.deb`s at
  exactly the builds and sha256s `apt.lock.json` locks for the
  architecture, which ci's `apt-locked download closure` fetches,
  unpacked with their control files, as Calibre's runtime libraries are;
  and `apt-get check` over everything, counting every
  line of its report (Pre-Depends, Depends, Breaks, Conflicts), which may
  find only the runtime's `ca-certificates` asking for `openssl`. Each
  package's files are listed in `/lists`, for `prune`
- **`prune`** builds fontconfig's cache in the full tree, then runs
  `build/prune.sh`: it keeps Chromium's two packages, Xvfb,
  `x11-xkb-utils` and the data packages the Containerfile names, and
  every package that ships a library an ELF file of a kept package
  loads, as the runtime's loader finds it in a chroot, and deletes the
  rest with their `status.d` entries, then empty directories. Only
  direct links count (`DT_NEEDED`, as the loader traces them): a
  library loaded only at run time with `dlopen` is not seen, so its
  package must be named in the keep list. `-x` deletes a file of a kept
  package the image never loads, so its libraries are not followed:
  GBM's GPU driver (Mesa and LLVM), Kerberos's SPAKE plugin (OpenSSL) and
  two X toolkit viewers. A file the runtime has too is left to it when
  the bytes match, and fails the build otherwise. Every setuid and setgid
  bit is stripped, from files and directories. README.md lists, in plain
  words, what is left out; a change to what ships changes that list too
- **`xkbexec`** builds `xkbcomp-exec.so` from `build/xkbexec/` with
  `build/xkbexec.sh`, hardened (PIC, full RELRO, BIND_NOW, fortify, the
  stack protector, a stack that cannot run code, execl alone exported),
  which `build/check-hardening.sh` holds it to. The launcher preloads it
  into Xvfb alone: Xvfb runs `xkbcomp` through `/bin/sh` to compile its
  keyboard map, and the library takes that one `execl`, checks the
  command is exactly the server's, and runs `xkbcomp` itself, with an
  empty environment; every other `execl` fails with EACCES. It is no package's file, so `prune`
  never sees it: `libcheck` adds it to the tree before it traces
- **`libcheck`** traces every ELF file with the runtime's loader in a
  chroot of the image's tree, fails on any setuid or setgid file or
  directory in the image, fails when Xvfb no longer imports `execl`
  (`build/check-execl.sh`), since the keymap library would then be
  passed by, and holds `chromium --version` to the
  `chromium` package's version. The image takes the tree from here alone
- **`launcher`** builds `divbast-chromium`, static, from `cmd/` and
  `internal/` and divbast/ci's `supervise`, with `chromium-seccomp.json`
  built in (`seccomp.go`), so `seccomp-profile` prints the profile with no
  file
- **the final stage** is the runtime with that tree and the launcher, as
  uid 65532: `ENTRYPOINT ["/usr/local/bin/divbast-chromium","serve"]`,
  port 3000, and a `HEALTHCHECK` of `divbast-chromium health`, which asks
  the status endpoint on `127.0.0.1:3001`

`closure.sh`, `prune.sh`, `xkbexec.sh`, `check-hardening.sh` and
`check-execl.sh` are build-stage checks under "Code quality"'s rules: `build/closure_test.go`
and `build/prune_test.go` run the first two against fixture trees,
`prune.sh` through a stub loader, `build/testdata/trace.sh`, and see each
way each can fail fail; one also runs `prune.sh`'s own trace through stub
`readelf` and `chroot` (`build/testdata/stubs/`), with far more output
after a NEEDED entry than a pipe holds. A check never matches with
`grep -q` or `head` at the end of a pipe: under `pipefail`, the writer
they stop reading from fails the pipeline at random, so the output is
read whole first. `build/xkbexec_test.go` runs the command parser
on the server's command and on each shape it must refuse, and, on Linux,
`build/xkbexec_linux_test.go` preloads the library into a stand-in for
the server's Popen, each other `execl` shape with it, and has
`check-hardening.sh` fail on each hardening taken away in turn and
`check-execl.sh` on a binary that does not import `execl`.

## Where the shared parts live

- **divbast/ci**, checked out by `just setup` into `.ci/` at the one commit
  every workflow pins: the reusable workflows, the recipes the justfile
  imports, the Go tools in `.ci/bin/` (`divbast-verify-images`,
  `divbast-scan`, `divbast-testcount` and the rest), the `supervise`
  package the launcher starts and reaps its processes with, the acceptance
  `harness` and the `contract` suite, the pinned copy of Docker's default
  seccomp profile, and `go/golangci.yml`. A change to ci reaches this
  repository only through the Renovate pull request that moves every pin
  of it at once
- **divbast/renovate-config**, the presets `renovate.json` extends: its
  managers read `apt.toml`'s roots, images and index date, and its rule
  regenerates `apt.lock.json` in the same pull request
- **divbast/infra**, the repository's settings, rulesets, `renovate`
  environment, `CHROMIUM_AUTOMERGE`, and the DHI login

## Key commands

- `just setup`: divbast/ci into `.ci/`, then the toolchain from `mise.toml`
- `just build`: the image, `localhost/chromium:dev`. It does not verify the
  images it builds from; `just ci-tools && .ci/bin/divbast-verify-images`
  does, with `DHI_USERNAME` and `DHI_TOKEN` set
- `just acceptance`, `just test`: the suite, under `ENGINE`, through
  `divbast-testcount`. One test:
  `ENGINE=docker IMAGE=localhost/chromium:dev mise exec -- go -C test
  test -run TestSandboxUnderProfile ./acceptance/`
- `just lint`: every lint gate, in both Go modules, `modsync -check`
  and `divbast-seccomp-profile -check`.
  Needs Docker logged in to dhi.io, for `docker build --check`
- `go run ./cmd/divbast-ci-checkout`: what `just ci-checkout` does, in
  Go, for Renovate's clone, where just is not installed. It is a
  byte-for-byte copy of divbast/ci's, which `just lint` checks
- `go -C .ci run ./cmd/divbast-apt-lock -C ..`, with `DHI_USERNAME` and
  `DHI_TOKEN` set: `apt.lock.json` again, from `apt.toml`. It runs
  `build/closure.sh` over the Playwright image `apt.toml` names, so the
  lock holds only what Chromium's packages lack. `just lint` runs its
  `-check`, offline
- `go run ./cmd/modsync`: gives the test module the root module's
  version and go.sum lines of each module both require
- `go -C test run ./cmd/divbast-seccomp-profile`: `chromium-seccomp.json` again,
  from `.ci`'s copy of Docker's default profile
- `just archive`, `just scan`: the image as an OCI archive, then
  `divbast-scan` over it and the published `:latest`
- `just ci`: every gate, locally. Run this before committing

## Where the toolchain comes from

- **`mise.toml` is where tool versions are written**, and every justfile
  recipe but `setup` runs through `mise exec`. The recipes that call
  GitHub, pinact's and zizmor's, take a fine-grained token from
  `GITHUB_TOKEN` and nothing else, as divbast/ci's README says; CI passes
  its own
- **Two Go modules.** The root module is the launcher's (`cmd/`,
  `internal/`, `build/`'s tests). It imports **one package of
  divbast/ci's, `supervise`**, which starts and reaps PID 1's children,
  and replaces divbast/ci with `./.ci`; the Containerfile copies ci's
  `go.mod` and `supervise/` there, and nothing else of ci, so any other
  package of ci's fails the build. `cmd/divbast-ci-checkout` **never
  imports divbast/ci**: Renovate, whose clone has no `.ci`, runs it to get
  one. `test/` is a module of its own, the acceptance suite, its probe and
  the profile's generator, which imports ci's `harness` and `contract`
  through `replace github.com/divbast/ci => ../.ci`. All other code that
  imports divbast/ci goes under `test/`. Renovate's clone has no `.ci`, so
  Go cannot load the test module there: Renovate reads the root module
  alone, and after each of its Go updates but a major, which a person
  makes, runs `go run ./cmd/divbast-ci-checkout`, `go mod tidy`,
  `go run ./cmd/modsync` and `go -C test mod tidy`, and commits both
  modules' `go.mod` and `go.sum` with the update. It skips its own update
  of `go.sum`, which would run before `.ci` is there. A move of ci's pin
  runs both tidies too. `just lint` fails when the two modules are out of
  step
- **Go builds with the toolchain mise installs and nothing else**:
  `GOTOOLCHAIN=local`, and `GOFLAGS=-mod=readonly`

## Code quality

- All linter gates are enforced as errors — fix them, don't suppress them. Any
  suppression, anywhere, needs an explicit, comment-level justification beside
  it to be accepted
- REUSE-compliant SPDX headers on every file; this repository's licence is
  **BSD-2-Clause**. JSON files carry theirs in `.license` sidecars
- **The acceptance suite is Go, on divbast/ci's harness.** Every
  container it starts runs under `harness.Contract`, the exact confinement
  the contract claims, so a check can never pass under looser settings
  than the image ships with. Extra flags go only through `Extra`, and only
  the seccomp profile does. One test runs outside the harness:
  `TestVersionAsPublishRunsIt` runs divbast/ci's app-publish line for the
  version command exactly as ci writes it, with no tmpfs and the engine's
  default seccomp filter, since that line is what tags the image
- **Go is modern and idiomatic, and linted strictly**, under ci's
  `go/golangci.yml`. Bash is for what is short and will stay so: the
  justfile's recipes. A check that runs inside a Containerfile build stage
  is the exception, since a build stage has bash and no Go: it stays bash,
  under ShellCheck `enable=all`, shfmt and `set -euo pipefail`, with a Go
  test that runs it against fixtures and sees each way it can fail fail
- A test suite that has never failed proves nothing. When adding a check, prove
  it can fail before trusting it
