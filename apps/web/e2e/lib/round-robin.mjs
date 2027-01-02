/**
 * A TCP load balancer that hands each new connection to the next backend.
 *
 * It exists to put two social services behind one address, so the browser
 * suite can run unchanged against a deployment it cannot tell from one pod:
 * the host and the guest open their own connections and land, between them,
 * on different pods. Layer 4 on purpose -- a WebSocket is an upgraded TCP
 * connection, and anything that understood HTTP here would be one more thing
 * that could be mistaken for the product.
 *
 * Run it directly:  node e2e/lib/round-robin.mjs 4004 4014 4015
 */
import net from 'node:net';
import { fileURLToPath } from 'node:url';

export function startRoundRobin(listenPort, targetPorts) {
  let next = 0;
  const counts = targetPorts.map(() => 0);
  const server = net.createServer((client) => {
    const i = next++ % targetPorts.length;
    counts[i]++;
    const upstream = net.connect(targetPorts[i], '127.0.0.1');
    client.pipe(upstream).pipe(client);
    // Either end going away closes the other, errors included: a half-open
    // pair would keep a WebSocket "connected" to nothing.
    const end = () => {
      client.destroy();
      upstream.destroy();
    };
    client.on('error', end);
    upstream.on('error', end);
    client.on('close', end);
    upstream.on('close', end);
  });
  return new Promise((resolve) => {
    server.listen(listenPort, '127.0.0.1', () =>
      resolve({
        counts,
        close: () => new Promise((r) => server.close(r)),
      })
    );
  });
}

if (process.argv[1] === fileURLToPath(import.meta.url)) {
  const [listen, ...targets] = process.argv.slice(2).map(Number);
  if (!listen || targets.length === 0) {
    console.error('usage: round-robin.mjs <listen-port> <backend-port>...');
    process.exit(2);
  }
  await startRoundRobin(listen, targets);
  console.log(`round-robin :${listen} -> ${targets.map((p) => ':' + p).join(' ')}`);
}
