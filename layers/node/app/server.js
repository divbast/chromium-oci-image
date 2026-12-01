// SPDX-License-Identifier: BSD-2-Clause
// SPDX-FileCopyrightText: 2026 Aryan Ameri <github@aryan.ameri.coffee>

// The Node layer's demo, on Node's standard library alone.
//
// The template's page on /, and ok on /healthz, each to GET or HEAD
// alone, whatever the query, and an empty 404 to everything else: 8080 is
// an allowlist, as the Go core keeps it, and /healthz sits on it beside
// the page, since an upstream Node app has one port. It listens on every
// address, IPv6 and IPv4, or on IPv4 alone where the kernel has no IPv6:
// Node's own default, with no host given. It runs as PID 1's child, and
// is sent SIGTERM to stop: it finishes what it is answering, and exits 0.

'use strict';

const http = require('node:http');

const PORT = 8080;
const PAGE = 'Hello from oci-image-template';
const ANSWERS = new Map([
  ['/', PAGE],
  ['/healthz', 'ok'],
]);

const server = http.createServer((req, res) => {
  // The path alone, whatever the query, as it was sent: up to the first ?
  // or #, compared byte for byte, never parsed as a URL, which would read
  // //healthz as a host and a path, and throw on a target of //. Any
  // other spelling of the two paths, and a target that is no path, as
  // CONNECT's or OPTIONS *, is none of them.
  const path = req.url.split(/[?#]/, 1)[0];
  const text = ANSWERS.get(path);
  if (text === undefined || (req.method !== 'GET' && req.method !== 'HEAD')) {
    res.writeHead(404, { 'Content-Length': '0' });
    res.end();
    return;
  }
  const body = Buffer.from(text);
  res.writeHead(200, {
    'Content-Type': 'text/plain; charset=utf-8',
    'Content-Length': String(body.length),
  });
  res.end(req.method === 'GET' ? body : undefined);
});

// Stop taking connections, close the idle ones, and let those answering
// finish: Node exits 0 once nothing is left open.
function stop() {
  server.close();
  server.closeIdleConnections();
}

process.on('SIGTERM', stop);
process.on('SIGINT', stop);
server.listen(PORT);
