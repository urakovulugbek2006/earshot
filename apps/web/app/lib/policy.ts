/** The Content-Security-Policy of every page (ADR-0036). */
export function policy(
  nonce: string,
  { media, rooms, development }: { media: string; rooms: string; development: boolean }
): string {
  // The origin alone: an address that ends in a path is an exact one.
  const from = new URL(media).origin;
  const { protocol, host } = new URL(rooms);
  return Object.entries({
    'default-src': `'self'`,
    // Next's own development tools make code out of strings.
    'script-src': `'self' 'nonce-${nonce}'${development ? ` 'unsafe-eval'` : ''}`,
    'style-src': development ? `'self' 'unsafe-inline'` : `'self'`,
    // For how full a bar is. An attribute has no selectors, and so cannot read a page.
    'style-src-attr': `'unsafe-inline'`,
    'img-src': `'self' data:`,
    'connect-src': `'self' ${from} ${protocol}//${host}`,
    // hls.js puts the music together here, and works in a worker it makes itself.
    'media-src': `'self' blob: ${from}`,
    'worker-src': `'self' blob:`,
    'object-src': `'none'`,
    'base-uri': `'none'`,
    'form-action': `'self'`,
    'frame-ancestors': `'none'`,
  })
    .map(([what, who]) => `${what} ${who}`)
    .join('; ');
}
