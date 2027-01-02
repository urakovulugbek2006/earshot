/**
 * What the browser refused because of the page's Content-Security-Policy. A page
 * can look right with half of it refused, and the browser only mentions it.
 */
export function refusedBy(browser) {
  const refused = [];
  const watch = (page) => {
    page.on('console', (m) => {
      if (/Content Security Policy/i.test(m.text())) refused.push(m.text());
    });
    return page;
  };
  const newContext = browser.newContext.bind(browser);
  browser.newContext = async (...how) => {
    const context = await newContext(...how);
    context.on('page', watch);
    return context;
  };
  browser.newPage = async (...how) => (await browser.newContext(...how)).newPage();
  return refused;
}
