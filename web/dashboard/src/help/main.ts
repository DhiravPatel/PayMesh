/*
 * PayMesh Help page behaviour. Progressive enhancement only: the page reads the same without
 * this script. It adds copy buttons to the command blocks, moves the marker in the side rail
 * to the step being read, and states the size of the PDF guide. No dependencies, no network
 * requests, no storage.
 */
import guide from '../../guide/guide.lock.json';

function $$<T extends Element>(selector: string, root: ParentNode = document): T[] {
  return Array.from(root.querySelectorAll<T>(selector));
}

/* ───────────── Navigation rule once the page is scrolled ───────────── */
function initScrollChrome() {
  const nav = document.getElementById('nav');
  if (!nav) return;
  let queued = false;
  const update = () => {
    queued = false;
    nav.classList.toggle('is-stuck', window.scrollY > 12);
  };
  window.addEventListener(
    'scroll',
    () => {
      if (!queued) {
        queued = true;
        window.requestAnimationFrame(update);
      }
    },
    { passive: true },
  );
  update();
}

/* ───────────── Copy buttons ───────────── */
function initCopy() {
  const status = document.getElementById('copy-status');
  // The Clipboard API needs a secure context (HTTPS or localhost). Without it the buttons stay
  // hidden and the commands are selected and copied by hand.
  if (!navigator.clipboard) return;
  for (const btn of $$<HTMLButtonElement>('button[data-copy]')) {
    const source = document.getElementById(btn.dataset.copy ?? '');
    if (!source) continue;
    btn.hidden = false;
    let timer = 0;
    btn.addEventListener('click', () => {
      void navigator.clipboard.writeText(source.textContent ?? '').then(
        () => {
          btn.textContent = 'Copied';
          btn.dataset.done = '';
          if (status) status.textContent = 'Copied to the clipboard.';
          window.clearTimeout(timer);
          timer = window.setTimeout(() => {
            btn.textContent = 'Copy';
            delete btn.dataset.done;
            if (status) status.textContent = '';
          }, 1800);
        },
        () => {
          // Permission refused: select the text so Ctrl/Cmd+C works.
          const range = document.createRange();
          range.selectNodeContents(source);
          const selection = window.getSelection();
          selection?.removeAllRanges();
          selection?.addRange(range);
          if (status) status.textContent = 'The text is selected. Copy it with your keyboard.';
        },
      );
    });
  }
}

/* ───────────── Side rail: mark the section being read ───────────── */
function initRail() {
  const rail = document.getElementById('rail');
  if (!rail || !('IntersectionObserver' in window)) return;
  const links = $$<HTMLAnchorElement>('a[href^="#"]', rail);
  const sections = links
    .map((a) => document.getElementById(a.hash.slice(1)))
    .filter((el): el is HTMLElement => el !== null);
  if (sections.length !== links.length) return;

  const mark = (index: number) => {
    links.forEach((a, i) => {
      if (i === index) a.setAttribute('aria-current', 'location');
      else a.removeAttribute('aria-current');
    });
    rail.style.setProperty('--at', String(index));
  };

  // The current section is the last one whose top has passed a line a third of the way down.
  const visible = new Set<number>();
  const observer = new IntersectionObserver(
    (entries) => {
      for (const entry of entries) {
        const i = sections.indexOf(entry.target as HTMLElement);
        if (entry.isIntersecting) visible.add(i);
        else visible.delete(i);
      }
      if (visible.size > 0) mark(Math.min(...visible));
    },
    { rootMargin: '-33% 0px -60% 0px' },
  );
  sections.forEach((s) => observer.observe(s));
  mark(0);
}

/* ───────────── PDF facts (written by `npm run guide`) ───────────── */
function initGuideFacts() {
  const el = document.getElementById('pdf-meta');
  if (!el || !guide.pages || !guide.bytes) return;
  const size = guide.bytes >= 1_000_000 ? `${(guide.bytes / 1_000_000).toFixed(1)} MB` : `${Math.round(guide.bytes / 1000)} KB`;
  el.textContent = `PDF · A4 · ${guide.pages} pages · ${size}`;
}

initScrollChrome();
initCopy();
initRail();
initGuideFacts();
