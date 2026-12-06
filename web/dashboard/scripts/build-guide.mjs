// Prints guide/guide.html to public/paymesh-production-setup-guide.pdf, the guide that the Help
// page (/help) offers for download, and records what it printed in guide/guide.lock.json.
//
//   npm run guide
//
// It uses the Chromium that Playwright installs for the end-to-end tests (`npx playwright
// install chromium`), so the PDF needs no dependency of its own. The PDF is committed: building
// the dashboard must not need a browser. src/help/guide.test.ts fails while the lock file does
// not match guide.html, which is how a forgotten `npm run guide` is noticed.
import { createHash } from 'node:crypto';
import { readFile, writeFile } from 'node:fs/promises';
import { dirname, resolve } from 'node:path';
import { fileURLToPath, pathToFileURL } from 'node:url';
import { chromium } from '@playwright/test';

const root = resolve(dirname(fileURLToPath(import.meta.url)), '..');
const source = resolve(root, 'guide/guide.html');
const output = resolve(root, 'public/paymesh-production-setup-guide.pdf');
const lock = resolve(root, 'guide/guide.lock.json');

// Page size, margins and the page footer come from the @page rules in guide.html.
const pdfOptions = { preferCSSPageSize: true, printBackground: true, tagged: true, outline: true };

/** Pages in a PDF written by Chromium: its page objects are plain dictionaries. */
function countPages(pdf) {
  return (pdf.toString('latin1').match(/\/Type\s*\/Page(?![A-Za-z])/g) ?? []).length;
}

const html = await readFile(source);
const browser = await chromium.launch();
try {
  const page = await browser.newPage();
  await page.goto(pathToFileURL(source).href);
  await page.emulateMedia({ media: 'print' });

  // The table of contents needs page numbers, which CSS cannot supply in Chromium. Every chapter
  // starts on a new page, so a chapter's first page is one more than the number of pages printed
  // when that chapter and all later ones are hidden.
  const chapters = await page.$$eval('.chapter', (els) => els.map((el) => el.id));
  for (const id of chapters) {
    await page.evaluate((from) => {
      let hide = false;
      for (const el of document.querySelectorAll('.chapter')) {
        if (el.id === from) hide = true;
        el.style.display = hide ? 'none' : '';
      }
    }, id);
    const first = countPages(await page.pdf(pdfOptions)) + 1;
    await page.evaluate(
      ([target, n]) => {
        const cell = document.querySelector(`[data-page-of="${target}"]`);
        if (!cell) throw new Error(`the contents page has no entry for ${target}`);
        cell.textContent = String(n);
      },
      [id, first],
    );
  }
  await page.evaluate(() => {
    for (const el of document.querySelectorAll('.chapter')) el.style.display = '';
  });

  const pdf = await page.pdf(pdfOptions);
  await writeFile(output, pdf);
  const facts = {
    source: 'guide/guide.html',
    sha256: createHash('sha256').update(html).digest('hex'),
    pages: countPages(pdf),
    bytes: pdf.length,
  };
  await writeFile(lock, `${JSON.stringify(facts, null, 2)}\n`);
  console.log(`${output}\n${facts.pages} pages, ${Math.round(facts.bytes / 1000)} KB, ${chapters.length} chapters`);
} finally {
  await browser.close();
}
