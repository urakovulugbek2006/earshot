/**
 * An HTTP proxy that can be told to be slow.
 *
 * Why this exists: Chromium's own network emulation
 * (`Network.emulateNetworkConditions`) does not throttle a WebSocket that
 * is already open. Measured, not assumed — with 400 ms of emulated latency
 * applied to a connected room, the page's round-trip readout did not move
 * off 0.8 ms. So a "bad network" test built on it would be testing nothing
 * on the one connection the feature depends on.
 *
 * This sits in front of everything a browser context does instead: plain
 * HTTP requests and the CONNECT tunnels Chrome uses for WebSockets. Each
 * chunk in each direction is held for `latencyMs` before being passed on,
 * which is what a slow link actually does to a socket.
 *
 * `setLatency` is live, so a test can connect at full speed and then make
 * the connection bad underneath a running room. It takes the two
 * directions separately, because symmetry is the whole question: the
 * clock handshake cancels symmetric latency exactly, and its error is
 * bounded by the *asymmetry*. A proxy that could only add the same delay
 * both ways would make the sync look perfect and prove nothing.
 *
 * `cut` destroys every tunnel open through it, which is what a dropped
 * connection looks like from the browser: no close frame, no warning, just
 * a socket that stops. Killing the service instead would test the same
 * thing for every client at once, which is a different failure.
 */
import { createServer, request as httpRequest } from 'node:http';
import { connect } from 'node:net';

export function startLaggyProxy({ port = 0, up = 0, down = 0 } = {}) {
  const delay = { up, down };
  /** Every socket pair currently tunnelled, so they can be cut. */
  const tunnels = new Set();

  /** Pipes a -> b, holding every chunk for the current latency. */
  const lag = (from, to, direction) => {
    const held = () => delay[direction];
    from.on('data', (chunk) => {
      const ms = held();
      if (ms === 0) {
        to.write(chunk);
        return;
      }
      setTimeout(() => {
        if (!to.destroyed) to.write(chunk);
      }, ms);
    });
    from.on('end', () => setTimeout(() => to.end(), held()));
    from.on('error', () => to.destroy());
  };

  const server = createServer((req, res) => {
    // Absolute-form request line: the browser is talking to a proxy.
    const target = new URL(req.url);
    const upstream = httpRequest(
      {
        host: target.hostname,
        port: target.port || 80,
        method: req.method,
        path: target.pathname + target.search,
        headers: req.headers,
      },
      (upstreamRes) => {
        setTimeout(() => {
          res.writeHead(upstreamRes.statusCode ?? 502, upstreamRes.headers);
          lag(upstreamRes, res, 'down');
        }, delay.down);
      }
    );
    upstream.on('error', () => res.destroy());
    lag(req, upstream, 'up');
  });

  // WebSockets, and anything else Chrome tunnels.
  server.on('connect', (req, clientSocket, head) => {
    const [host, rawPort] = req.url.split(':');
    const upstream = connect(Number(rawPort ?? 443), host, () => {
      clientSocket.write('HTTP/1.1 200 Connection Established\r\n\r\n');
      if (head.length > 0) upstream.write(head);
      lag(clientSocket, upstream, 'up');
      lag(upstream, clientSocket, 'down');
    });
    const pair = { clientSocket, upstream };
    tunnels.add(pair);
    const forget = () => tunnels.delete(pair);
    clientSocket.on('close', forget);
    upstream.on('close', forget);
    upstream.on('error', () => clientSocket.destroy());
    clientSocket.on('error', () => upstream.destroy());
  });

  return new Promise((resolve) => {
    server.listen(port, '127.0.0.1', () => {
      resolve({
        url: `http://127.0.0.1:${server.address().port}`,
        /** setLatency({ up, down }) in milliseconds, each direction. */
        setLatency: ({ up: u = 0, down: d = 0 }) => {
          delay.up = u;
          delay.down = d;
        },
        /** Drop every open tunnel, as a flaky link or a restarted pod does.
         *  Returns how many were cut, so a test can assert it cut something
         *  rather than quietly cutting nothing. */
        cut: () => {
          const n = tunnels.size;
          for (const { clientSocket, upstream } of tunnels) {
            clientSocket.destroy();
            upstream.destroy();
          }
          tunnels.clear();
          return n;
        },
        close: () => new Promise((done) => server.close(done)),
      });
    });
  });
}
