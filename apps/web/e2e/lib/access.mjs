/**
 * Whether a page can be used by somebody who does not see it, or does not have
 * a mouse. axe finds what markup says about itself. What it cannot tell is
 * whether the focus can be seen, and whether the page fits when it is magnified.
 */
import { createRequire } from 'node:module';

const { source } = createRequire(import.meta.url)('axe-core');

const RULES = ['wcag2a', 'wcag2aa', 'wcag21a', 'wcag21aa', 'wcag22aa', 'best-practice'];

async function axe(page, except) {
  await page.evaluate(source);
  const { violations } = await page.evaluate(
    (values) => window.axe.run(document, { runOnly: { type: 'tag', values }, resultTypes: ['violations'] }),
    RULES
  );
  return violations.filter((v) => !except.includes(v.id)).map(
    (v) => `${v.id}: ${v.nodes.slice(0, 3).map((n) => `${n.target} ${n.html.slice(0, 90)}`).join(' | ')} (${v.nodes.length})`
  );
}

/** Everything Tab reaches, in its order or backwards, and what is wrong with any of it. */
export async function tabThrough(page, key = 'Tab') {
  await page.evaluate((key) => {
    // Where Tab goes on from, which nothing else puts back to the top.
    document.body.tabIndex = -1;
    document.body.focus();
    document.body.removeAttribute('tabindex');
    window.scrollTo(0, key === 'Tab' ? 0 : document.body.scrollHeight);
  }, key);
  const stops = [];
  for (let i = 0; i < 300; i++) {
    await page.keyboard.press(key);
    const stop = await page.evaluate((i) => {
      const el = document.activeElement;
      if (el === null || el === document.body || el.dataset.stop !== undefined) return null;
      el.dataset.stop = i;
      const name = (el.getAttribute('aria-label') ?? el.labels?.[0]?.textContent ?? el.textContent).trim();
      const style = getComputedStyle(el);
      const at = el.getBoundingClientRect();
      const wrong = [];
      if (style.outlineStyle === 'none' || parseFloat(style.outlineWidth) < 2) wrong.push('the focus is not shown');
      // Of something in several lines the middle can be beside it.
      const line = el.getClientRects()[0];
      const on = document.elementFromPoint(line.x + line.width / 2, line.y + line.height / 2);
      if (on === null || !(el.contains(on) || on.contains(el))) wrong.push('something is over it');
      const reach = parseFloat(style.outlineOffset) + parseFloat(style.outlineWidth);
      for (let up = el.parentElement; up !== null && up !== document.body; up = up.parentElement) {
        if (getComputedStyle(up).overflow === 'visible') continue;
        const box = up.getBoundingClientRect();
        const cut = [box.left - at.left + reach, box.top - at.top + reach, at.right + reach - box.right, at.bottom + reach - box.bottom];
        // Half a pixel, since places on a page are not whole ones.
        if (cut.filter((by) => by > 0.5).length > 0) wrong.push('the focus is cut off');
      }
      return { name: name.slice(0, 50), tag: el.tagName.toLowerCase(), wrong };
    }, i);
    // Backwards, the first step is only out of the page.
    if (stop === null && i === 0) continue;
    if (stop === null) break;
    stops.push(stop);
  }
  await page.evaluate(() => document.querySelectorAll('[data-stop]').forEach((el) => delete el.dataset.stop));
  return stops;
}

/** What is wrong with the page as it is now, in words. */
export async function wrongWith(page, { except = [] } = {}) {
  const wrong = [];
  for (const colorScheme of ['dark', 'light']) {
    await page.emulateMedia({ colorScheme });
    wrong.push(...(await axe(page, except)).map((w) => `${colorScheme}: ${w}`));
  }
  await page.emulateMedia({ colorScheme: null });

  // A button inside a link is two places to stop at for one thing to do.
  const nested = await page.locator('a button, button a, a a').count();
  if (nested > 0) wrong.push(`${nested} controls inside other controls`);

  const title = await page.title();
  if (!/^.+ · Earshot$/.test(title)) wrong.push(`the title says only “${title}”`);

  const stops = await tabThrough(page);
  for (const s of stops) for (const w of s.wrong) wrong.push(`${w}: ${s.tag} “${s.name}”`);

  // A page of 1280 magnified four times, which is as far as it has to go
  // without scrolling sideways.
  const size = page.viewportSize();
  await page.setViewportSize({ width: 320, height: 640 });
  const beyond = await page.evaluate(() => {
    const wide = document.documentElement.clientWidth;
    if (document.documentElement.scrollWidth <= wide) return null;
    const scrolls = (el) => el !== null && (getComputedStyle(el).overflowX !== 'visible' || scrolls(el.parentElement));
    const out = [...document.querySelectorAll('body *')].filter(
      (el) => el.getBoundingClientRect().right > wide + 1 && !scrolls(el.parentElement)
    );
    return out.slice(-1).map((el) => el.outerHTML.slice(0, 120))[0] ?? 'something';
  });
  if (beyond !== null) wrong.push(`wider than 320 pixels: ${beyond}`);
  await page.setViewportSize(size);
  return { wrong, stops };
}
