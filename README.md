<!-- SPDX-License-Identifier: BSD-2-Clause -->
<!-- SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee> -->

# chromium-oci-image

Debian's Chromium in a container image that runs with no Linux
capabilities, no new privileges, a read-only root filesystem and a
non-root user, and still keeps both of Chromium's sandbox layers. Other
programs, such as changedetection.io, connect to it over the Chrome
DevTools Protocol, as they connect to sockpuppetbrowser.

The image is published as `ghcr.io/divbast/chromium`. Its program,
`divbast-chromium`, takes DevTools
connections on port 3000 and starts one sandboxed Chromium for each
connection, which it stops when the connection ends. The image needs a
seccomp profile of its own, `chromium-seccomp.json`. Without it, the
image stops at start and says so in one line.

## Container Features

| Property | Value |
|---|---|
| Capabilities | none (`--cap-drop ALL`) |
| Privileges | no new ones (`--security-opt no-new-privileges`) |
| Seccomp | the image's own profile, `chromium-seccomp.json`, which you must pass; see [The seccomp profile](#the-seccomp-profile) |
| Root filesystem | read-only |
| User | uid/gid 65532 (`nonroot`) |
| Port | 3000, Chrome DevTools Protocol connections over a websocket, with a token |
| Status endpoint | 127.0.0.1:3001, inside the container alone, for the health check; never publish it |
| tmpfs required | `/tmp`, 2 GiB, which nothing can run from (`--tmpfs /tmp:rw,noexec,nosuid,nodev,size=2g`) |
| Volumes | none |
| Processes | PID 1, `divbast-chromium serve`, and one Chromium for each open connection, with an Xvfb beside it when the connection asks for a window |
| Shell in image | none |
| Package manager | none |
| Outbound network | only what a client's pages ask for, through the image's own filter; Chromium sends nothing on its own |
| Healthy | the shipped probe, `divbast-chromium health`: the launcher answers, and its last Chromium start worked |
| Stopping | on SIGTERM, it closes every connection, stops every Chromium and exits 0, within 8 seconds |

The numbers a connection meets:

| Limit | Value |
|---|---|
| Browsers at once | `MAX_CONCURRENT_CHROME_PROCESSES`, 10 unless you set it |
| Wait for a free browser | `CONNECTION_QUEUE_TIMEOUT`, 120 seconds unless you set it |
| Time to start a browser | `CHROME_START_TIMEOUT`, 25 seconds unless you set it |
| A connection's own time limit | `timeout=` in its URL, up to 1 hour |
| Browser contexts with a proxy of their own | 64 for one connection |
| Window size | up to 16384 × 16384 pixels |
| A request through the filter that passes no data | closed after 5 minutes |
| A browser's time to stop | 3 seconds after SIGTERM, for Chromium and its Xvfb together, then they are killed |

## Running

Pull `ghcr.io/divbast/chromium:latest`, which follows the newest Chromium
in Docker Hardened Images' Playwright image, or a tag that names one
Chromium version, such as `:156.0.8078.114`. To build it yourself:
`docker login dhi.io`, since every image the build starts from is Docker
Hardened, then `just setup`, then `just build`, which tags it
`localhost/chromium:dev`.

Every example below:

- passes the seccomp profile, `chromium-seccomp.json`, from the folder it
  runs in;
- gives the token as a file, from the engine's secrets, and never on a
  command line;
- gives `/tmp` 2 GiB, which nothing can run from;
- runs read-only, as uid 65532, with no capabilities and no new
  privileges;
- does not publish port 3000 on the host. Only the program that uses the
  browser needs to reach it, over a network the two share.

### The seccomp profile

Chromium's sandbox has two layers. The outer one puts each page's
process in namespaces of its own, inside an empty directory; the inner
one, seccomp-bpf, limits the system calls each of those processes can
make. With no capabilities, the outer layer needs three system calls that
the default seccomp filters of Docker and Podman refuse: `clone` with the
namespace flags, `unshare` and `chroot`. So under those filters Chromium
cannot start its sandbox, and it never runs without one.

[`chromium-seccomp.json`](chromium-seccomp.json) is Docker's default
profile with one rule added, which allows those three calls and nothing
else. The image holds the same file. To get the copy that matches the
image you run, print it from that image:

```bash
docker run --rm --entrypoint /usr/local/bin/divbast-chromium \
  ghcr.io/divbast/chromium:latest seccomp-profile > chromium-seccomp.json
```

Newer images also say which commit of this repository they were built
from, in the label `org.opencontainers.image.revision`; older images
carry no such label. Read it from an image you have pulled, then fetch
the profile from that commit:

```bash
docker image inspect --format '{{ index .Config.Labels "org.opencontainers.image.revision" }}' \
  ghcr.io/divbast/chromium:latest
podman image inspect --format '{{ index .Labels "org.opencontainers.image.revision" }}' \
  ghcr.io/divbast/chromium:latest
```

The profile is then at
`https://raw.githubusercontent.com/divbast/chromium-oci-image/<revision>/chromium-seccomp.json`,
with the label's value in place of `<revision>`. Printing it from the
image, as above, needs no network and works with every image.

Print it again when you move to a new image: a new image can come with a
new profile, when Docker's default profile changes. The host's kernel must
also allow user namespaces, which the outer layer is made of.

Without the profile, the image stops at start, with this line in its log:

    divbast-chromium: Chromium's sandbox cannot start: run the container with --security-opt seccomp=chromium-seccomp.json (print it with: divbast-chromium seccomp-profile)

### The token

Every connection must carry the token, as `token=` in its URL. The
launcher refuses to start without one, and refuses a token shorter than
32 characters. Give it as a file, in `CHROMIUM_TOKEN_FILE`; `CHROMIUM_TOKEN`
takes it as a value too, but a value can be read by anyone who can
inspect the container. Set only one of the two: with both set, the
launcher refuses to start. The file holds the token and nothing else;
one newline at its end is allowed, and a stray carriage return or a
byte-order mark stops the start.

Make one with, for example:

```bash
mkdir -p secrets
openssl rand -hex 32 > secrets/chromium-token
```

The client connects to `ws://chromium:3000/?token=<the token>`. The
[changedetection.io image](https://github.com/divbast/changedetection-oci-image)
makes that address itself,
from the same token file, named in its own `CHROMIUM_TOKEN_FILE`, and the
browser's name and port, so both containers read one file and no address
is written anywhere.

**changedetection.io shows the token.** It writes the whole browser URL,
token included, to its own log, and shows it to every user who is logged
in to it, on its settings pages. The token therefore keeps other programs
on the network away from the browser, but not changedetection.io's own
users, nor anyone who can read its log. Put the browser on a network that
only changedetection.io shares, as the Compose example below does, and
treat changedetection.io's log as holding the token. changedetection.io
logs at `DEBUG` unless you say otherwise, and writes the URL, token
included, at `INFO`, once for every check that uses the browser, so
`LOGGER_LEVEL=INFO` still writes it. `LOGGER_LEVEL=WARNING` leaves those
lines out; an error that comes from the browser connection can still
quote the URL.

### Docker

```bash
docker network create --internal browser
docker run -d --name chromium --network browser \
  --cap-drop ALL --read-only \
  --security-opt no-new-privileges \
  --security-opt seccomp=chromium-seccomp.json \
  --user 65532:65532 \
  --tmpfs /tmp:rw,noexec,nosuid,nodev,size=2g \
  -v "$PWD/secrets/chromium-token:/run/secrets/chromium-token:ro" \
  -e CHROMIUM_TOKEN_FILE=/run/secrets/chromium-token \
  ghcr.io/divbast/chromium:latest
```

`docker run` has no secrets outside Swarm, so the token file is mounted
read-only, and must be readable by 65532: as root,
`chown 65532:65532 secrets/chromium-token` and
`chmod 0400 secrets/chromium-token`. With rootless Docker or Podman,
uid 65532 in the container is another uid on the host, so a file chowned
to 65532 stays unreadable; see [Rootless engines](#rootless-engines). An
`--internal` network has no
route out, so a browser on it can load only pages on that network. For
pages on the internet, connect the container to a network that has a
route out as well. Docker runs the image's `HEALTHCHECK` itself.

### Podman

```bash
podman secret create chromium-token ./secrets/chromium-token
podman run -d --name chromium \
  --cap-drop ALL --read-only --read-only-tmpfs=false \
  --security-opt no-new-privileges \
  --security-opt seccomp=chromium-seccomp.json \
  --user 65532:65532 \
  --tmpfs /tmp:rw,noexec,nosuid,nodev,size=2g \
  --secret chromium-token \
  -e CHROMIUM_TOKEN_FILE=/run/secrets/chromium-token \
  --health-cmd '["/usr/local/bin/divbast-chromium","health"]' \
  ghcr.io/divbast/chromium:latest
```

Podman mounts the secret at `/run/secrets/chromium-token`.
`--read-only-tmpfs=false` and `--health-cmd` are Podman's alone. Without
the first, Podman mounts writable tmpfs of its own at `/run`, `/var/tmp`
and elsewhere beside the read-only root. Without the second, Podman never
runs the image's health check: Podman reads no `HEALTHCHECK` from an
image published as an OCI index, as divbast's images are. Give it in exec
form, as above, since the image has no shell to run a command given as
one string.

As a Quadlet, in `~/.config/containers/systemd/chromium.container`, with
the profile in `~/.config/containers/chromium-seccomp.json`:

```ini
[Container]
Image=ghcr.io/divbast/chromium:latest
User=65532
Group=65532
DropCapability=ALL
NoNewPrivileges=true
SeccompProfile=%h/.config/containers/chromium-seccomp.json
ReadOnly=true
ReadOnlyTmpfs=false
Tmpfs=/tmp:rw,noexec,nosuid,nodev,size=2g
Secret=chromium-token
Environment=CHROMIUM_TOKEN_FILE=/run/secrets/chromium-token
HealthCmd=["/usr/local/bin/divbast-chromium","health"]

[Install]
WantedBy=default.target
```

### Compose, with changedetection.io

The changedetection.io image is
[`ghcr.io/divbast/changedetection`](https://github.com/divbast/changedetection-oci-image),
and its own README gives its settings in full. Its service below is the
one from that README, and shows how the two fit together: it reads the
browser's token from the same secret, and finds
the browser by the name `chromium` on port 3000.

```yaml
services:
  changedetection:
    image: ghcr.io/divbast/changedetection:latest
    user: "65532:65532"
    read_only: true
    cap_drop: [ALL]
    security_opt: ["no-new-privileges:true"]
    environment:
      # The same token as the browser's, from the same secret: the image
      # makes the browser's address from it
      CHROMIUM_TOKEN_FILE: /run/secrets/chromium-token
      # Leaves out the lines that write the browser's address, token
      # included, on every check; an error from the browser can still
      # quote it
      LOGGER_LEVEL: WARNING
      # To watch a page on your own network, uncomment this here and on
      # the chromium service below: both must allow it
      # ALLOW_IANA_RESTRICTED_ADDRESSES: "true"
    secrets: [chromium-token]
    tmpfs:
      - /tmp:rw,noexec,nosuid,nodev,size=2g
    volumes:
      - changedetection-data:/datastore
    ports:
      - "127.0.0.1:5000:5000"
    networks: [default, browser]

  chromium:
    image: ghcr.io/divbast/chromium:latest
    user: "65532:65532"
    read_only: true
    cap_drop: [ALL]
    security_opt:
      - no-new-privileges:true
      - seccomp=./chromium-seccomp.json
    environment:
      CHROMIUM_TOKEN_FILE: /run/secrets/chromium-token
      # ALLOW_IANA_RESTRICTED_ADDRESSES: "true"
    secrets: [chromium-token]
    tmpfs:
      - /tmp:rw,noexec,nosuid,nodev,size=2g
    networks: [browser, internet]

networks:
  # The browser's network: changedetection.io and the browser, nothing
  # else, so no other program can reach the browser
  browser:
    internal: true
  # The way out to the internet, for the pages the browser loads
  internet: {}

secrets:
  # The token, which both services read
  chromium-token:
    file: ./secrets/chromium-token

volumes:
  changedetection-data:
```

- Compose mounts the secret's file as it is, at
  `/run/secrets/chromium-token`, in both containers, and does not change
  its owner or its mode, so the file on the host must be readable by
  65532, which both images run as: as root,
  `chown 65532:65532 secrets/chromium-token` and
  `chmod 0400 secrets/chromium-token`. With rootless Docker or Podman,
  see [Rootless engines](#rootless-engines) instead.
- No token is written in the Compose file. [The token](#the-token) says
  who can still see it.
- Port 3000 is not published: changedetection.io reaches the browser over
  the `browser` network, by the name `chromium`.
- changedetection.io's `/tmp` is 2 GiB, as its own README gives it.

### Rootless engines

A rootless engine maps the container's users to other users on the
host, so uid 65532 in the container is not uid 65532 on the host, and a
file chowned to 65532 cannot be read inside. A Podman secret, as in the
Podman example, needs no step. For a file mounted from the host, or a
Compose secret, give the file to the user 65532 maps to:

- with rootless Podman, `podman unshare chown 65532:65532
  secrets/chromium-token`, which runs `chown` inside Podman's mapping;
- with rootless Docker, the same host user: the first number for your
  user in `/etc/subuid`, plus 65531. With `admin:100000:65536` there,
  that is `sudo chown 165531:165531 secrets/chromium-token`.

Keep the file's mode at `0400` either way.

### Kubernetes

The profile is a `Localhost` seccomp profile. Put
`chromium-seccomp.json` on every node that may run the pod, in the
kubelet's seccomp folder, `/var/lib/kubelet/seccomp/` unless your
cluster sets another, here as `profiles/chromium-seccomp.json`. Make the
Secret from the token file, so that no token is written in the manifest:

```bash
kubectl create secret generic chromium-token \
  --from-file=chromium-token=./secrets/chromium-token
```

```yaml
apiVersion: apps/v1
kind: Deployment
metadata:
  name: chromium
spec:
  replicas: 1
  selector:
    matchLabels: {app: chromium}
  template:
    metadata:
      labels: {app: chromium}
    spec:
      securityContext:
        runAsUser: 65532
        runAsGroup: 65532
        runAsNonRoot: true
        fsGroup: 65532
        seccompProfile:
          type: Localhost
          localhostProfile: profiles/chromium-seccomp.json
      containers:
        - name: chromium
          image: ghcr.io/divbast/chromium:latest
          env:
            - name: CHROMIUM_TOKEN_FILE
              value: /run/secrets/chromium/chromium-token
          ports:
            - {name: cdp, containerPort: 3000}
          securityContext:
            readOnlyRootFilesystem: true
            allowPrivilegeEscalation: false
            capabilities: {drop: [ALL]}
          volumeMounts:
            - {name: tmp, mountPath: /tmp}
            - {name: token, mountPath: /run/secrets/chromium, readOnly: true}
          startupProbe:
            exec:
              command: ["/usr/local/bin/divbast-chromium", "health"]
            periodSeconds: 2
            timeoutSeconds: 10
            failureThreshold: 30
          livenessProbe:
            exec:
              command: ["/usr/local/bin/divbast-chromium", "health"]
            periodSeconds: 30
            timeoutSeconds: 10
            failureThreshold: 3
      volumes:
        - name: tmp
          emptyDir: {medium: Memory, sizeLimit: 2Gi}
        - name: token
          secret:
            secretName: chromium-token
            defaultMode: 0440
---
apiVersion: v1
kind: Service
metadata:
  name: chromium
spec:
  selector: {app: chromium}
  ports:
    - {name: cdp, port: 3000, targetPort: cdp}
```

- `fsGroup` and `defaultMode: 0440` let group 65532, which the image
  runs as, read the token, and no one else.
- An `emptyDir` cannot be mounted `noexec`, as the `--tmpfs` above is.
  With `medium: Memory`, what `/tmp` holds counts as the pod's memory.
- A NetworkPolicy that lets only changedetection.io's pods reach port
  3000 does what the Compose example's `browser` network does.

### Memory

Each open connection runs a whole Chromium. On a test page with eight
large images and a full-page screenshot, one connection took about
1.5 GB of memory at its peak, and ten at once about 14 GB. Pages differ,
so watch your own, and lower `MAX_CONCURRENT_CHROME_PROCESSES` on a small
host: a connection past the limit waits for a free browser rather than
starting one. `/tmp` is memory too: 2 GiB is about twice the most that
ten connections at once were seen to write there.

## Settings

The launcher reads these from its environment. The names and defaults
are sockpuppetbrowser's, so a setup written for it carries over, except
for the token and the two settings divbast adds, `CHROME_HIDE_WEBDRIVER`
and `ALLOW_IANA_RESTRICTED_ADDRESSES`.

| Variable | Default | What it does |
|---|---|---|
| `CHROMIUM_TOKEN_FILE` | none | the file that holds the token; see [The token](#the-token) |
| `CHROMIUM_TOKEN` | none | the token itself, in place of a file; set only one of the two, or the launcher refuses to start |
| `MAX_CONCURRENT_CHROME_PROCESSES` | `10` | how many browsers may run at once, from 1 to 65536 |
| `CONNECTION_QUEUE_TIMEOUT` | `120` | how many seconds a connection waits for a free browser, then is refused with 503 and `Retry-After: 10`; 0 refuses at once |
| `DROP_EXCESS_CONNECTIONS` | `false` | `true` refuses a connection at once, with 503, when every browser is taken |
| `CHROME_START_TIMEOUT` | `25` | how many seconds a browser has to start |
| `CHROME_HEADFUL` | `false` | `true` runs every browser with a window, on a virtual display; see [Windows](#windows) |
| `CHROME_HIDE_WEBDRIVER` | `false` | `true` makes pages read `navigator.webdriver` as false, in every browser; see [Automation signs](#automation-signs) |
| `SCREEN_WIDTH`, `SCREEN_HEIGHT` | none | the window size, in pixels, for a connection that asks for none; set both or neither, each up to 16384 |
| `ALLOW_IANA_RESTRICTED_ADDRESSES` | `false` | `true` lets pages reach addresses that are not on the public internet; see [Local pages](#local-pages) |

The seconds may have a fraction, such as `0.5`, up to 3600. A bad value
stops the start, with one line naming the variable.

## Connections

A client connects to `ws://<host>:3000/?token=<token>`, on any path, as
Playwright's `connect_over_cdp` and pyppeteer's `connect` do. The URL
may carry these options too, and no others:

| Option | What it does |
|---|---|
| `--window-size=W,H` | the window size, each from 1 to 16384 |
| `--user-agent=...` | the browser's user agent |
| `--lang=...` | the browser's language, as a tag such as `de-DE` |
| `--proxy-server=...` | a proxy for every page, `http://`, `https://` or `socks5://` host and port; see [Proxies](#proxies) |
| `timeout=...` | how many milliseconds the connection may last, up to 3600000, one hour |
| `headful=true` | this connection's browser gets a window |

Any other option, an option given twice, or a value out of range is
refused with 400, and the log names the option, never its value. A
missing or wrong token is refused with 401. When `timeout=` passes, the
launcher closes the connection with a normal close whose reason names
the timeout, and stops its browser.

Some DevTools commands are refused with an error, because they would
open a way out of the browser that the launcher cannot see, or carry
commands it cannot read: a session that is not flattened, a command sent
inside another, a DevTools window, an extension, and a port opened by
the browser. Playwright and pyppeteer, as changedetection.io uses them,
send none of these.

### Windows

With `CHROME_HEADFUL=true`, or `headful=true` in one connection's URL,
the browser runs with a window, on an Xvfb display of its own, which
stops with it. The display takes no network connections: it listens on
no TCP port and no abstract socket, only on its socket file in `/tmp`,
and it lets in only that browser. Some sites treat a browser without a
window differently; otherwise there is no need for one.

### Automation signs

A page can read `navigator.webdriver`. It is true in this image's
browsers, which tells the page that a program controls the browser. With
`CHROME_HIDE_WEBDRIVER=true`, every browser starts with
`--disable-blink-features=AutomationControlled`, and pages read false.
This hides that one value only. A browser without a window still calls
itself `HeadlessChrome` in its user agent; set `CHROME_HEADFUL=true` to
change that. Sites can find automation in other ways too.

### WebGL

WebGL does not work in this image, with or without a window: a page that
asks for a `webgl` or `webgl2` context gets `null`. Without a GPU,
Chromium offers WebGL only when it is started with
`--enable-unsafe-swiftshader`, which lowers its security, and this image
does not use that switch. Pages, 2D canvases and screenshots do not need
WebGL.

### Proxies

A client can send its pages through a proxy in two ways:

- `--proxy-server=` in the connection URL, for every page of that
  connection, as changedetection.io's pyppeteer fetcher does;
- `proxyServer` in a new browser context, as changedetection.io's
  Playwright fetcher does, for that context's pages, with
  `proxyBypassList` naming the hosts to reach without the proxy.

Either way the proxy's own address must be on the public internet,
unless [local pages](#local-pages) are allowed. The proxy then decides
where each request goes, and looks each name up itself; the image checks
only the proxy's address.

A proxy may ask for a user name and password, the usual way (Basic).
Give them in changedetection.io's proxy settings, as for any proxy. The
browser then asks changedetection.io for them when the proxy asks, and
the image passes them to that proxy alone: never to a site, and never
to the log. A proxy that asks for a login another way, such as Digest
or NTLM, does not work through this image.
A user name or password written in `--proxy-server=` is refused; it
belongs in changedetection.io's settings. When the proxy refuses the
login, the page fails to load and the log says so, without the password.

`proxyBypassList` takes Chromium's own rules, separated by commas or
semicolons:

- a host name, with `*` as a wildcard, such as `example.com`,
  `*.example.com` or `x.*.y.com`, and `.example.com` for
  `*.example.com`;
- an IP address, IPv6 in brackets;
- either of those with `:port`, and with `http://` before it, for plain
  `http://` requests alone, or `https://`, for `https://` and `wss://`;
- an address range, such as `192.168.0.0/16`;
- `<local>`, a host with no dot in its name;
- `<-loopback>`, which sends loopback through the proxy too.

Chromium also has rules of its own, which apply whatever the list says:
it never sends `localhost`, `127.0.0.1` and the like, link-local
addresses or `0.0.0.0` to a proxy, but straight to them. `<-loopback>`
turns those rules off, so that such addresses go to the proxy like any
other. Playwright puts `<-loopback>` first on every list it sends. The
image's filter reads the rules as Chromium does, and checks every
address it sends direct, so a loopback address the rules send direct is
still refused, unless [local pages](#local-pages) are allowed.

The two ways to name a proxy follow the same rules:

- a proxy in a browser context goes with that context's
  `proxyBypassList`, read as above;
- a proxy in the connection URL, `--proxy-server=`, has no list, so
  Chromium's own rules alone apply to it: `localhost`, loopback,
  link-local addresses and `0.0.0.0` go past the proxy, to the filter,
  which refuses them unless local pages are allowed; everything else
  goes to the proxy.

It refuses any other scheme, such as `ws://`, a scheme on an address
range, the `?` wildcard, `\` escapes, and an IPv4 address written in any
form but four plain numbers: the browser context is then not made, and
the client gets an error. The hosts the list names are reached directly,
and checked as any direct request is.

### Local pages

By default, the browser reaches only addresses on the public internet.
It refuses the addresses changedetection.io itself refuses by default:
loopback, private networks such as `192.168.0.0/16`, link-local
addresses and the other special-purpose ranges. It refuses them whether
a page asks for one directly, by a name that resolves to one, through a
redirect, as an image or other part of a page, or as a proxy. Each
refusal is one line in the log, naming the host.

`ALLOW_IANA_RESTRICTED_ADDRESSES=true` lets them through. To watch a page
on your own network with changedetection.io through this browser, set it
on **both** containers: changedetection.io checks the address before it
asks the browser, and the browser checks it again.

### What the browser sends on its own

Nothing. Chromium's background traffic is turned off: updates of its
components, field trials, sync, metrics, crash reports, translation,
safe-browsing downloads and the like. Its first page is `about:blank`.
Two requests that no switch turns off, the Google sign-in account list
and the components' update check, are sent to names that never resolve,
and the image's filter drops them without looking them up or writing a
log line. An open connection that loads nothing sends nothing.

A page cannot send UDP either. Chromium's only way out is the image's
filter, which carries TCP alone; QUIC, the UDP form of HTTP, is off; and
the image's Chromium policy keeps WebRTC, which pages use for calls and
which would otherwise send UDP straight to any STUN or TURN server a
page names, to connections through the proxy alone.

So Chromium's lists that its component updates would refresh, such as its
list of revoked certificates, are as fresh as the Chromium in the image,
and move only when the image does.

### Chromium's own pages are blocked

Chromium has pages of its own, such as `chrome://inspect` and
`chrome://version`, and can show the container's files, as
`file:///proc/1/status`. None of them is a page a website check needs,
and some show what runs in the container or let a client reach further
into the browser. So the image ships a Chromium policy,
`/etc/chromium/policies/managed/divbast.json`, that blocks them:
`chrome://`, `chrome-untrusted://`, `chrome-search://`,
`chrome-extension://`, `devtools://`, `file://` and `view-source:`
addresses. A client that opens one, or a page that sends itself to one,
gets Chromium's "This page is blocked" page instead, with nothing of
what was asked for. `about:blank` and pages on the network load as
before, and so do screenshots and printing to PDF. One `chrome://`
address is let through, `chrome://headless`, which Chromium starts on
without a window; it holds no page a client can open.

The same policy turns the default search engine off
(`DefaultSearchProviderEnabled: false`), as does the `--disable-features`
list's `AimEnabled` and `PreconnectToSearch`. Chromium's own default is
Google, and with it Chromium sends a request to www.google.com when it
starts, with no page open. With no default search engine, an idle
browser sends nothing.

### Logs

The launcher writes one line for each connection refused or closed, and
for each request the filter refuses, naming the host and never the path,
query or token. When a connection's browser stops while the connection
is still open, as when Chromium crashes, it writes:

    divbast-chromium: the browser for a connection from <address> ended on its own

The client is told too: its connection ends with the reason "the
browser ended". **Chromium's own messages go to the log as Chromium
writes them, and some can hold the address of a page it loaded.** Treat
the log as holding the addresses your clients visit.

## Health

`divbast-chromium health`, run inside the container, asks the launcher's
status endpoint on 127.0.0.1:3001 within 3 seconds, runs
`chromium --version`, and reads the container's socket tables. It
prints nothing and exits 0 when all of these hold:

- the launcher answers;
- fewer than 3 Chromium starts in a row have failed. One or two failed
  starts, as for a client that asked for something Chromium could not
  do, leave the launcher healthy; the third in a row makes it unhealthy,
  and the next start that works makes it healthy again;
- the Chromium on disk is the one the launcher started with;
- port 3000 is listened on, on every address.

Otherwise it exits 1 with one line, such as:

    divbast-chromium: unhealthy: the last 3 Chromium starts failed: the container's log says why

Starts that keep failing are often a full `/tmp`, or a seccomp profile
that is missing or out of date. When the launcher's own check at start
finds no sandbox, it stops at once, with its one line in the log, and
nothing answers the health check.

The image's `HEALTHCHECK` runs it every 30 seconds, with a timeout of 10
seconds, a start period of 60 seconds and 3 retries; Docker reads it.
Podman needs it as `--health-cmd`, as above, and Kubernetes as a probe.

## Stopping

On SIGTERM or SIGINT, the launcher stops taking connections, closes the
ones it has, and stops every Chromium and Xvfb: each gets SIGTERM, and is
killed if it has not ended 3 seconds later. It then exits 0. All of this
takes at most 8 seconds; with ten connections open it took under one
second. Docker and Podman wait 10 seconds before they kill a container,
so their defaults are enough.

## Differences from sockpuppetbrowser

changedetection.io's own browser image is sockpuppetbrowser. This image
takes the same connections and the same settings, and differs in these
ways:

- Chromium runs with both of its sandbox layers, under the image's
  seccomp profile, with no capabilities, as a non-root user, on a
  read-only root. sockpuppetbrowser runs Chrome with its sandbox turned
  off.
- A connection needs a token.
- A connection may set only the options in [Connections](#connections).
  sockpuppetbrowser passes any `--` option in the URL to Chrome as a
  command-line switch.
- `navigator.webdriver` is hidden only with `CHROME_HIDE_WEBDRIVER=true`.
  sockpuppetbrowser always passes
  `--disable-blink-features=AutomationControlled` to a browser without a
  window.
- Pages cannot reach addresses off the public internet unless you allow
  them, as changedetection.io's own check works.
- There is no statistics page; the status endpoint is for the health
  check alone, on loopback.
- There is no setting to write the DevTools traffic to a file.

## Base

The image is Docker Hardened Images' `static` image with glibc, on Debian
13, which holds nothing but glibc, libgcc, CA certificates, time zones and
the `nonroot` user, with no shell and no package manager. Chromium comes
from DHI's Playwright image, which installs the `chromium` package:
the build copies `chromium`, `chromium-common` and every package they
depend on out of it, file by file as the package lists name them, with
each package's record, so scanners see every package. Xvfb, for Chromium
with a window, and the Noto core, CJK and colour emoji fonts come from
DHI's package repository, with the packages they need that Chromium's
do not bring: `apt.lock.json` locks each to an exact version and file
hash, worked out from `apt.toml` with the Playwright image's Chromium
packages counted as present. Every image the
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

Chromium's packages ask for more than Chromium needs in a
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
  on the CPU, without OpenGL, and its screenshots are the same with or
  without Mesa. GBM's GPU driver file goes with them
- Kerberos's SPAKE login plugin, and the OpenSSL library only it loads
- the two keyboard viewers in Xvfb's keyboard tools, and the old X
  toolkit libraries only they load
- fontconfig's command-line tools: the font cache is built when the image
  is built
- the Wayland client libraries, the Vulkan loader and the other
  libraries no program in the image links to

## How the profile is made

`chromium-seccomp.json` is generated, never edited by hand:
`go -C test run ./cmd/divbast-seccomp-profile` writes it from the copy of
Docker's default profile that divbast/ci pins, and adds the one rule.
divbast's shared checks would allow two more calls, `clone3` and
`setns`, but Chromium was tested without each of the five in turn, under
Docker and rootless Podman on both amd64 and arm64, and only `clone`,
`unshare` and `chroot` are needed. When the pin of divbast/ci moves, the
same Renovate pull request writes the profile again, and `just lint`
fails when it is out of date. The image's
`divbast-chromium seccomp-profile` prints the same file, which a test
checks byte for byte.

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
- `TestBootFailsWithoutProfile`: without it, the launcher exits 1 with
  the one line that names the profile
- `TestSeccompProfileInImage`: `divbast-chromium seccomp-profile` prints
  the repository's profile, byte for byte
- `TestContract`: divbast's shared checks of the confinement: no
  capability, no new privileges, the profile, a read-only root, uid
  65532, the launcher as PID 1, no shell, no package manager, no traffic
  out, and the health check
- `TestVersionAsPublishRunsIt`: `divbast-chromium version` prints
  Chromium's version, which tags the image, run as the publish job runs
  it

The other tests run the launcher, `divbast-chromium serve`, with the
profile, and connect to it the way changedetection.io's two clients do.
A second container serves the test pages, and acts as an HTTP proxy and
a SOCKS5 proxy, and as one of each that wants a login. The two
containers share a network with no route out. A small test program, run
inside the launcher's container, speaks the Chrome DevTools Protocol and
reads `/proc` for what only the inside can see.

- Connections:
  - `TestPlaywrightStyleSession` and `TestPyppeteerStyleSession`: a
    client connects as Playwright does, with compression, attaching to
    each page as Playwright's connect_over_cdp does, or as pyppeteer
    does, without compression. It opens a page, loads a test page,
    takes a screenshot of the whole page and runs JavaScript in it
  - `TestHideWebdriver`: with `CHROME_HIDE_WEBDRIVER=true`, a page reads
    `navigator.webdriver` as false; `TestPyppeteerStyleSession` checks
    that it reads true without it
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
  - `TestIdleSessionStaysQuiet` and `TestIdleSessionStaysQuietThroughProxy`:
    an open connection that loads nothing sends nothing, with or without
    a proxy in its URL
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
  - `TestProxyLogin`: through an HTTP and a SOCKS5 proxy that want a
    login, named in the URL or by a browser context, a client of each
    style is asked for the login, gives it, and the page loads. A page
    the bypass list sends direct reaches the site with no `Proxy-`
    header, and no log line holds the password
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

- `build.yml` calls `app-check.yml` on every pull request, merge queue
  run, daily slot and button run: lint, the image built for amd64 and
  arm64 once every image it builds from is verified, the acceptance suite
  against each under Docker and rootless Podman, and the scan. Its
  `required` job is the one check `main`'s ruleset requires. From the
  daily slot and the button, on `main`, it then calls `app-publish.yml`,
  which publishes `ghcr.io/divbast/chromium` when `main` moved since the
  published image.
- `renovate.yml` runs Renovate.
- `stall.yml` fails, and GitHub emails you, when:
  - a Renovate pull request has been open more than 14 days, red for more
    than 24 hours since it opened, or pending for more than 24 hours since
    its last push;
  - Renovate has had no successful run in 48 hours;
  - 2 or more daily slots did not publish `main` as
    `ghcr.io/divbast/chromium:latest`, or that image is private;
  - a dependency Renovate failed to look up has stayed on its Dependency
    Dashboard for 24 hours, or an update has waited there more than 7
    days, under Pending Status Checks or Awaiting Schedule;
  - a job both failed and passed on one commit.

### Dependency updates

Renovate opens a pull request for each pin that moves. DHI's Playwright
image, which brings each new Chromium, and the other DHI images, by tag
and digest, move in one pull request with the Xvfb and font packages in
`apt.toml` and the date of DHI's package index, since the images carry
packages `apt.toml` pins, and `apt.lock.json` is worked out again in
that pull request. The others are the Go module the launcher uses;
divbast/ci, with the seccomp profile written again from its new copy of
Docker's default profile; and the tools in `mise.toml`. Each green update
joins the merge queue of `main`, which tests it on top of `main` and merges
it with a squash, while the repository variable `CHROMIUM_AUTOMERGE` is
`enabled`; any other value stops queueing from the next run. Renovate
rebases an open update only when it conflicts with `main`, and a pull
request that fails in the queue is marked red until its next commit:

    gh variable set CHROMIUM_AUTOMERGE --body disabled

A new major of divbast/ci and a raise of `go.mod`'s `go` line, other than
one a new divbast/ci brings with it, wait for approval on the Dependency
Dashboard first.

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
