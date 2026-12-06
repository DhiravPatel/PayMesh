import { createHash } from 'node:crypto';
import { readFileSync } from 'node:fs';
import { resolve } from 'node:path';
import lock from '../../guide/guide.lock.json';

// The production setup guide is a PDF printed from guide/guide.html by `npm run guide` and
// committed in public/, so that building the dashboard needs no browser. These tests notice a
// guide that was edited and not printed again, and a Help page that points somewhere else.
const root = resolve(import.meta.dirname, '../..');
const pdfName = 'paymesh-production-setup-guide.pdf';

describe('production setup guide (PDF)', () => {
  it('was printed from the current guide.html', () => {
    const source = readFileSync(resolve(root, lock.source));
    const sha256 = createHash('sha256').update(source).digest('hex');
    expect(sha256, 'guide/guide.html changed: run `npm run guide` to print the PDF again').toBe(lock.sha256);
  });

  it('is the file the lock describes', () => {
    const pdf = readFileSync(resolve(root, 'public', pdfName));
    expect(pdf.subarray(0, 5).toString('latin1')).toBe('%PDF-');
    expect(pdf.length).toBe(lock.bytes);
    expect(lock.pages).toBeGreaterThan(10);
  });

  it('lists every chapter on its contents page, with a page number filled in by the build', () => {
    const html = readFileSync(resolve(root, lock.source), 'utf8');
    const chapters = [...html.matchAll(/<section class="chapter" id="([^"]+)"/g)].map((m) => m[1]);
    const listed = [...html.matchAll(/data-page-of="([^"]+)"/g)].map((m) => m[1]);
    expect(chapters.length).toBeGreaterThan(0);
    expect(listed).toEqual(chapters);
  });

  it('is what the Help page and the landing page link to', () => {
    const help = readFileSync(resolve(root, 'help.html'), 'utf8');
    const links = [...help.matchAll(/href="([^"]+\.pdf)"/g)].map((m) => m[1]);
    expect(links.length).toBeGreaterThanOrEqual(2);
    expect(new Set(links)).toEqual(new Set([`/dashboard/${pdfName}`]));
    const landing = readFileSync(resolve(root, 'landing.html'), 'utf8');
    expect(landing).toContain('<a class="nav__keep" href="/help">Help</a>');
  });

  it('gives every copy button on the Help page a command to copy', () => {
    const help = readFileSync(resolve(root, 'help.html'), 'utf8');
    const targets = [...help.matchAll(/data-copy="([^"]+)"/g)].map((m) => m[1]);
    expect(targets.length).toBeGreaterThan(5);
    expect(new Set(targets).size).toBe(targets.length);
    for (const id of targets) expect(help, `no element with id ${id}`).toContain(`<code id="${id}">`);
  });
});
