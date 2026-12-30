# SPDX-License-Identifier: BSD-2-Clause
# SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee>

# Where Chromium comes from: Docker Hardened Images' Playwright image,
# which installs Debian's chromium package with dpkg. Nothing runs in it:
# the closure stage reads its package lists and copies Chromium's
# packages out of it. CI verifies every image's signature by Docker
# before anything is built.
FROM dhi.io/playwright:1.66.1-debian13@sha256:31730a84612ac60e4e48406713e62c7ff4867341f7110a4ad1d23e4dcb53ebd5 AS playwright

# The runtime: DHI's static image with glibc, on Debian 13, with no shell
# and no package manager, its nonroot user 65532, and nothing else but
# glibc, libgcc, CA certificates and time zones, each listed in
# /var/lib/dpkg/status.d.
FROM dhi.io/static:20250419-glibc-debian13@sha256:d0c4f2aa83bcc606bbad05545c3733ae4f78ce3fada63222df6ccecf08c4fb55 AS runtime

# The tools the build stages below use, from DHI's own repository alone:
# Debian's sources are deleted first, so apt takes nothing DHI does not
# build, and a package DHI does not build fails the build rather than
# coming from Debian.
FROM dhi.io/golang:1.27.5-debian13-dev@sha256:6d6c36cd73b3d39f751174fc4bb75884085d6c69ab8d2f07be4ec571baa4c3eb AS toolchain
SHELL ["/bin/bash", "-euo", "pipefail", "-c"]
RUN rm /etc/apt/sources.list.d/debian.sources

# Chromium, Debian's chromium and chromium-common packages, and every
# package they need that the runtime does not have, copied out of the
# Playwright image as dpkg installed them, each with its entry in
# /var/lib/dpkg/status.d byte for byte, so scanners list it: closure.sh
# says how. Then Xvfb, for Chromium with a window, and the fonts pages are
# drawn with, Liberation's, which Chromium's packages bring, and Noto's
# core, CJK and colour emoji sets, with whatever they need beyond the
# packages above: apt.toml's closure stage, downloaded by ci's apt-locked
# at exactly the builds and sha256s apt.lock.json locks for the
# architecture. divbast-apt-lock resolves that lock against the runtime
# and the packages closure.sh copies, by running closure.sh over the same
# Playwright image, so a new Playwright image that brings other packages
# gets a lock that fills the gap; Renovate moves apt.toml with the image
# and regenerates the lock in the same pull request. Each .deb is
# unpacked into /out with its control file in status.d, as Calibre's
# runtime libraries are, and its md5sums beside it, as closure.sh writes
# them, so scanners know each package's files. A .deb the runtime or
# Chromium's packages already hold fails the build. No maintainer script
# runs, and none is needed: the libraries are found in the loader's
# default directories. apt-get check then holds every package's
# relations, its Pre-Depends, Depends, Breaks and Conflicts, to what the
# image ships, before any is pruned, with one exception: the runtime's
# own ca-certificates names openssl, which DHI's static image leaves out,
# and the image needs no more than the certificates. Every line of apt's
# report counts, so that exception alone is allowed, exactly.
FROM toolchain AS closure
SHELL ["/bin/bash", "-euo", "pipefail", "-c"]
COPY --from=runtime /var/lib/dpkg/status.d /runtime/var/lib/dpkg/status.d
COPY build/closure.sh /usr/local/bin/closure
RUN --mount=type=bind,from=playwright,target=/playwright \
    closure /playwright /runtime/var/lib/dpkg/status.d /out /lists chromium chromium-common >/tmp/packages \
    && cat /tmp/packages \
    && echo "$(wc -l </tmp/packages) packages copied from the Playwright image"
ARG TARGETARCH
# divbast-ci is the named build context ci's builds pass, which hadolint cannot know
# hadolint ignore=DL3022
COPY --from=divbast-ci share/apt-lock/apt-locked /usr/local/bin/
COPY apt.lock.json /tmp/
RUN apt-locked download closure /tmp/debs; \
    for deb in /tmp/debs/*.deb; do \
        name=$(dpkg-deb -f "${deb}" Package); \
        if [[ -e "/runtime/var/lib/dpkg/status.d/${name}" ]]; then \
            echo "ERROR: the runtime already ships ${name}" >&2; \
            exit 1; \
        fi; \
        if [[ -e "/out/var/lib/dpkg/status.d/${name}" ]]; then \
            echo "ERROR: Chromium's packages already hold ${name}: regenerate apt.lock.json" >&2; \
            exit 1; \
        fi; \
        dpkg-deb -x "${deb}" /out; \
        dpkg-deb -f "${deb}" >"/out/var/lib/dpkg/status.d/${name}"; \
        rm -rf /tmp/ctl; \
        dpkg-deb -e "${deb}" /tmp/ctl; \
        if [[ -f /tmp/ctl/md5sums ]]; then cp /tmp/ctl/md5sums "/out/var/lib/dpkg/status.d/${name}.md5sums"; fi; \
        dpkg-deb --fsys-tarfile "${deb}" | tar -t \
            | sed -n -e '/\/$/d' -e '/^\.\/usr\/share\/\(man\|lintian\|bug\)\//d' -e 's/^\.//p' >"/lists/${name}"; \
    done; \
    for f in /runtime/var/lib/dpkg/status.d/* /out/var/lib/dpkg/status.d/*; do \
        [[ "${f}" != *.md5sums ]] || continue; \
        sed '1a Status: install ok installed' "${f}"; \
        echo; \
    done >/tmp/status; \
    code=0; \
    apt-get check -o Dir::State::status=/tmp/status >/tmp/check 2>&1 || code=$?; \
    awk '/unmet dependencies:$/ { on = 1; next } /^E:/ { on = 0 } \
        on && NF { if ($2 == ":") { pkg = $1; $1 = ""; $2 = "" } \
            sub(/^ +/, ""); kind = $1; sub(/:$/, "", kind); print pkg, kind, $2 }' /tmp/check >/tmp/problems; \
    printf '%s\n' 'ca-certificates Depends openssl' >/tmp/allowed; \
    if ! { { ((code == 0)) && [[ ! -s /tmp/problems ]]; } \
        || { ((code != 0)) && cmp -s /tmp/problems /tmp/allowed; }; }; then \
        cat /tmp/check >&2; \
        echo "ERROR: apt-get check finds a relation the image's packages do not meet, beyond the runtime's own ca-certificates asking for openssl: regenerate apt.lock.json from apt.toml" >&2; \
        exit 1; \
    fi; \
    rm -rf /out/usr/share/man /out/usr/share/lintian /out/usr/share/bug /tmp/status /tmp/check /tmp/problems /tmp/allowed /tmp/ctl /tmp/debs /var/lib/apt/lists/*; \
    echo "$(find /out/var/lib/dpkg/status.d -type f ! -name '*.md5sums' | wc -l) packages in all"

# Only the packages the image uses ship: prune.sh keeps Chromium's two
# packages, Xvfb and xkbcomp's package, the data those read at run time,
# below, and every package that ships a library an ELF file of a kept
# package loads, traced by the runtime's own loader in a chroot of the
# image's tree, and deletes the rest, with their status.d entries. Only
# direct links count, the DT_NEEDED entries the loader traces: a library
# loaded only at run time, with dlopen, is not seen, and its package must
# be named in the list below. What it
# keeps and drops goes to the build log; the README lists what is left
# out. The data kept: Xvfb's keyboard maps and its server files;
# fontconfig's settings and the fonts; and the data files of libraries
# kept, which those read when they load: ALSA's settings, the audit
# library's, Avahi's service names, libdrm's GPU names, libthai's
# dictionary, X11's locale data, and the accessibility bus's settings.
# Four files of kept packages are deleted, so what they alone load does
# not ship: GBM's GPU driver, which loads Mesa and LLVM, while Chromium
# draws with no GPU, through SwiftShader, which it ships, and its
# screenshots and WebGL are the same without Mesa; Kerberos's SPAKE
# plugin, which loads OpenSSL; and xkb-utils' two X toolkit viewers.
# fontconfig's cache is built first, in the full tree, with fontconfig's
# own fc-cache, which does not ship. A file the runtime has too is left
# to the runtime when the two are the same bytes, as debconf's apt
# setting is, and fails the build otherwise. Then every setuid and setgid
# bit goes, from files and directories alike: the image runs with no new
# privileges, and none is of use.
FROM closure AS prune
SHELL ["/bin/bash", "-euo", "pipefail", "-c"]
COPY --from=runtime / /check/
COPY build/prune.sh /usr/local/bin/prune
RUN while read -r f; do \
        if [[ -f "/check/${f}" && ! -L "/check/${f}" && -f "/out/${f}" && ! -L "/out/${f}" ]] \
            && cmp -s "/check/${f}" "/out/${f}"; then \
            echo "/${f} is the runtime's own, byte for byte: the runtime's stays"; \
            rm "/out/${f}"; \
        elif [[ -e "/check/${f}" || -L "/check/${f}" ]]; then \
            echo "ERROR: the packages would replace the runtime's own /${f}" >&2; \
            exit 1; \
        fi; \
    done < <(find /out ! -type d -printf '%P\n'); \
    cp -a /out/. /check/; \
    cp /usr/bin/env /check/tmp/env; \
    chroot /check /usr/bin/fc-cache -s; \
    install -d /out/var/cache; \
    cp -a /check/var/cache/fontconfig /out/var/cache/fontconfig; \
    triplet=$(basename "$(dirname "$(find /out/usr/lib -name libgbm.so.1 -print -quit)")"); \
    prune /check /out /lists \
        -x "/usr/lib/${triplet}/gbm/dri_gbm.so" \
        -x "/usr/lib/${triplet}/krb5/plugins/preauth/spake.so" \
        -x /usr/bin/xkbvleds -x /usr/bin/xkbwatch \
        chromium chromium-common xvfb x11-xkb-utils xserver-common xkb-data \
        fontconfig-config fonts-liberation fonts-noto-cjk fonts-noto-color-emoji fonts-noto-core fonts-noto-mono \
        libasound2-data libaudit-common libavahi-common-data libdrm-common libthai-data libx11-data at-spi2-common \
        >/tmp/pruned; \
    cat /tmp/pruned; \
    echo "$(grep -c '^keep ' /tmp/pruned) packages kept, $(grep -c '^drop ' /tmp/pruned) dropped"; \
    find /out ! -type l -perm /6000 -exec chmod ug-s {} +; \
    rm -rf /check /tmp/pruned

# Xvfb compiles its keyboard map by running xkbcomp through /bin/sh,
# which the image does not have. xkbcomp-exec.so, preloaded into Xvfb
# alone, takes that one call and runs xkbcomp itself, with the words the
# shell would have given it, and refuses every other: xkbexec.sh builds
# it hardened, and check-hardening.sh holds it to that.
FROM toolchain AS xkbexec
SHELL ["/bin/bash", "-euo", "pipefail", "-c"]
COPY build/xkbexec /src
COPY build/xkbexec.sh build/check-hardening.sh /usr/local/bin/
RUN install -d /out/usr/lib/divbast-chromium \
    && xkbexec.sh /src /out/usr/lib/divbast-chromium/xkbcomp-exec.so

# Every ELF file the image ships, xkbcomp-exec.so with them, traced by
# the runtime's own loader in a chroot of the image's tree, finds every
# library it needs; no file or directory in the image is setuid or
# setgid; Xvfb still imports execl, the call xkbcomp-exec.so stands in
# for, so the library is not passed by; and Chromium's own version is the
# chromium package's. The image takes /out from here, so packages ship
# only once checked.
FROM prune AS libcheck
SHELL ["/bin/bash", "-euo", "pipefail", "-c"]
COPY --from=runtime / /check/
COPY --from=xkbexec /out/ /out/
COPY build/check-execl.sh /usr/local/bin/check-execl
RUN cp -a /out/. /check/; \
    check-execl /check/usr/bin/Xvfb; \
    cp /usr/bin/env /check/tmp/env; \
    interp=$(readelf -lW /check/usr/lib/chromium/chromium | sed -n 's/.*Requesting program interpreter: \(.*\)\]$/\1/p'); \
    machine=$(readelf -h /check/usr/lib/chromium/chromium | sed -n 's/^ *Machine: *//p'); \
    printf '\177ELF' >/tmp/elf; \
    files=0; \
    : >/tmp/missing; \
    while IFS= read -r -d '' f; do \
        cmp -s -n 4 "/check/${f}" /tmp/elf || continue; \
        [[ "$(readelf -h "/check/${f}" | sed -n 's/^ *Machine: *//p')" == "${machine}" ]] || continue; \
        dynamic=$(readelf -d "/check/${f}" 2>/dev/null || true); \
        [[ "${dynamic}" == *"(NEEDED)"* ]] || continue; \
        files=$((files + 1)); \
        if ! chroot /check /tmp/env LD_TRACE_LOADED_OBJECTS=1 "${interp}" "/${f}" >/tmp/list 2>&1; then \
            echo "/${f}: the loader failed on it" >>/tmp/missing; \
            sed "s|^|/${f}: |" /tmp/list >>/tmp/missing; \
        fi; \
        grep 'not found' /tmp/list | sed "s|^|/${f}: |" >>/tmp/missing || true; \
    done < <(find /out -type f -printf '%P\0'); \
    if [[ -s /tmp/missing ]]; then \
        sort -u /tmp/missing >&2; \
        echo "ERROR: these files need libraries the image does not ship" >&2; \
        exit 1; \
    fi; \
    echo "${files} ELF files find every library they need"; \
    find /check -xdev ! -type l -perm /6000 -printf '/%P\n' >/tmp/setid; \
    if [[ -s /tmp/setid ]]; then \
        sed 's/^/ERROR: setuid or setgid: /' /tmp/setid >&2; \
        echo "ERROR: the image would hold a setuid or setgid file or directory" >&2; \
        exit 1; \
    fi; \
    want=$(sed -n 's/^Version: \(.*\)-[^-]*$/\1/p' /out/var/lib/dpkg/status.d/chromium); \
    got=$(chroot /check /usr/lib/chromium/chromium --version); \
    echo "${got}"; \
    if [[ "${got}" != "Chromium ${want} "* ]]; then \
        echo "ERROR: chromium --version says ${got}, not the chromium package's ${want}" >&2; \
        exit 1; \
    fi; \
    rm -rf /check /tmp/elf /tmp/list /tmp/missing /tmp/setid

# divbast-chromium, the image's PID 1, from this repository's Go code,
# static, with the seccomp profile built into it, so that its
# seccomp-profile command needs no file. The root module takes one
# package from divbast/ci, supervise, which starts and reaps PID 1's
# children: go.mod replaces divbast/ci with .ci, so the build needs ci's
# go.mod and that package there, and nothing else of ci. The acceptance
# suite is the test module's, which the build never reads. The one module
# fetched from outside, coder/websocket, is fetched by go.sum's hash.
FROM toolchain AS launcher
WORKDIR /src
COPY go.mod go.sum seccomp.go chromium-seccomp.json ./
# divbast-ci is the named build context ci's builds pass, which hadolint cannot know
# hadolint ignore=DL3022
COPY --from=divbast-ci go.mod .ci/go.mod
# hadolint ignore=DL3022
COPY --from=divbast-ci supervise/ .ci/supervise/
COPY cmd/divbast-chromium/ cmd/divbast-chromium/
COPY internal/ internal/
RUN CGO_ENABLED=0 GOFLAGS=-mod=readonly GOTOOLCHAIN=local \
    go build -trimpath -ldflags="-s -w" -o /out/divbast-chromium ./cmd/divbast-chromium

FROM runtime

# Root-owned, and never written: Chromium writes to /tmp alone. The
# packages come from the stage that checked them, with their entries in
# /var/lib/dpkg/status.d.
COPY --from=libcheck /out /
COPY --from=launcher /out/divbast-chromium /usr/local/bin/divbast-chromium
# Chromium's managed policy, from the path Debian's Chromium reads: its
# URLBlocklist refuses Chromium's own pages, chrome:// and the rest, the
# DevTools front end and the container's files, so no client and no page
# can open them; about:blank, and pages on the network, still load. It
# is added here, after prune, which never sees it.
COPY build/policies/divbast.json /etc/chromium/policies/managed/divbast.json

LABEL org.opencontainers.image.source="https://github.com/divbast/chromium-oci-image" \
    org.opencontainers.image.url="https://github.com/divbast/chromium-oci-image" \
    org.opencontainers.image.title="chromium" \
    org.opencontainers.image.description="Debian's Chromium, in both of its sandbox layers, served over the Chrome DevTools Protocol on port 3000" \
    org.opencontainers.image.licenses="BSD-2-Clause"

EXPOSE 3000
# Exec form: the shell form would need /bin/sh, which the image does not
# have. health asks the status endpoint within 3 s and runs
# chromium --version within its own 8 s, under the 10 s timeout. Podman
# reads no HEALTHCHECK from an image published as an OCI index: its users
# pass the same array as --health-cmd.
HEALTHCHECK --interval=30s --timeout=10s --start-period=60s --retries=3 \
    CMD ["/usr/local/bin/divbast-chromium", "health"]
USER 65532:65532
# The launcher, as PID 1: it checks Chromium's sandbox, then serves the
# Chrome DevTools Protocol on 3000, one sandboxed Chromium per connection
ENTRYPOINT ["/usr/local/bin/divbast-chromium", "serve"]
