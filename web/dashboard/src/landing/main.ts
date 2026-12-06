/*
 * PayMesh landing page behaviour. Everything here is progressive enhancement: the page is
 * complete and readable without this script, and all motion stops under
 * prefers-reduced-motion. No dependencies, no network requests, no storage.
 */
const reduceMotion = window.matchMedia('(prefers-reduced-motion: reduce)');
const still = () => reduceMotion.matches;

document.documentElement.classList.add('js');

function $<T extends Element>(selector: string, root: ParentNode = document): T | null {
  return root.querySelector<T>(selector);
}
function $$<T extends Element>(selector: string, root: ParentNode = document): T[] {
  return Array.from(root.querySelectorAll<T>(selector));
}
const sleep = (ms: number) => new Promise<void>((done) => window.setTimeout(done, ms));

/** Resolves true while the element is on screen and the tab is visible. */
function watchVisible(el: Element): () => boolean {
  let onScreen = false;
  new IntersectionObserver(
    (entries) => {
      for (const e of entries) onScreen = e.isIntersecting;
    },
    { threshold: 0.05 },
  ).observe(el);
  return () => onScreen && !document.hidden;
}

/* ───────────── Navigation state ───────────── */
function initScrollChrome() {
  const nav = $<HTMLElement>('#nav');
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

/* ───────────── Scroll reveal and counters ───────────── */
function countUp(el: HTMLElement) {
  const target = Number(el.dataset.count);
  if (!Number.isFinite(target) || still()) return;
  const started = performance.now();
  const duration = 1100 + Math.min(900, target * 6);
  const tick = (now: number) => {
    const t = Math.min(1, (now - started) / duration);
    const eased = 1 - Math.pow(1 - t, 3);
    el.textContent = String(Math.round(target * eased));
    if (t < 1) window.requestAnimationFrame(tick);
  };
  el.textContent = '0';
  window.requestAnimationFrame(tick);
}

function initReveal() {
  const items = $$<HTMLElement>('.reveal');
  const io = new IntersectionObserver(
    (entries) => {
      for (const e of entries) {
        if (!e.isIntersecting) continue;
        const el = e.target as HTMLElement;
        el.classList.add('is-in');
        const num = $<HTMLElement>('[data-count]', el);
        if (num) countUp(num);
        io.unobserve(el);
      }
    },
    { threshold: 0.18, rootMargin: '0px 0px -6% 0px' },
  );
  items.forEach((el) => io.observe(el));
}

/* ───────────── Closing band: a drifting mesh of connected points ───────────── */
function initMesh() {
  const canvas = $<HTMLCanvasElement>('#mesh');
  const ctx = canvas?.getContext('2d');
  if (!canvas || !ctx) return;

  const visible = watchVisible(canvas);
  const LINK = 150;
  const REACH = 190;
  let w = 0;
  let h = 0;
  let points: { x: number; y: number; vx: number; vy: number; r: number }[] = [];
  const pointer = { x: -9999, y: -9999 };

  const draw = () => {
    ctx.clearRect(0, 0, w, h);
    ctx.lineWidth = 1;
    for (let i = 0; i < points.length; i++) {
      const a = points[i]!;
      for (let j = i + 1; j < points.length; j++) {
        const b = points[j]!;
        const d = Math.hypot(a.x - b.x, a.y - b.y);
        if (d < LINK) {
          ctx.strokeStyle = `rgba(255, 255, 255, ${(1 - d / LINK) * 0.2})`;
          ctx.beginPath();
          ctx.moveTo(a.x, a.y);
          ctx.lineTo(b.x, b.y);
          ctx.stroke();
        }
      }
      const near = Math.hypot(a.x - pointer.x, a.y - pointer.y);
      if (near < REACH) {
        ctx.strokeStyle = `rgba(255, 255, 255, ${(1 - near / REACH) * 0.55})`;
        ctx.beginPath();
        ctx.moveTo(a.x, a.y);
        ctx.lineTo(pointer.x, pointer.y);
        ctx.stroke();
      }
      ctx.fillStyle = near < REACH ? 'rgba(255, 255, 255, 0.95)' : 'rgba(255, 255, 255, 0.5)';
      ctx.fillRect(a.x - a.r, a.y - a.r, a.r * 2, a.r * 2);
    }
  };

  const resize = () => {
    const dpr = Math.min(window.devicePixelRatio || 1, 2);
    const rect = canvas.getBoundingClientRect();
    w = rect.width;
    h = rect.height;
    canvas.width = Math.round(w * dpr);
    canvas.height = Math.round(h * dpr);
    ctx.setTransform(dpr, 0, 0, dpr, 0, 0);
    const count = Math.max(22, Math.min(80, Math.round((w * h) / 9000)));
    points = Array.from({ length: count }, () => ({
      x: Math.random() * w,
      y: Math.random() * h,
      vx: (Math.random() - 0.5) * 0.3,
      vy: (Math.random() - 0.5) * 0.3,
      r: 1 + Math.random() * 1.5,
    }));
    draw();
  };

  const frame = () => {
    window.requestAnimationFrame(frame);
    if (!visible()) return;
    for (const p of points) {
      p.x += p.vx;
      p.y += p.vy;
      if (p.x < -20) p.x = w + 20;
      else if (p.x > w + 20) p.x = -20;
      if (p.y < -20) p.y = h + 20;
      else if (p.y > h + 20) p.y = -20;
    }
    draw();
  };

  window.addEventListener('resize', resize);
  resize();
  // With reduced motion the mesh is a still picture: one frame, no pointer tracking.
  if (still()) return;

  const band = canvas.parentElement;
  band?.addEventListener('pointermove', (e) => {
    const r = canvas.getBoundingClientRect();
    pointer.x = e.clientX - r.left;
    pointer.y = e.clientY - r.top;
  });
  band?.addEventListener('pointerleave', () => {
    pointer.x = pointer.y = -9999;
  });
  frame();
}

/* ───────────── Hero diagram: routing, outage, failover, recovery ───────────── */
const SVG_NS = 'http://www.w3.org/2000/svg';
const PROVIDERS = ['razorpay', 'cashfree', 'stripe', 'payu'] as const;
const AMOUNTS = ['₹2,500.00', '₹1,299.00', '₹899.00', '₹12,499.00', '₹5,600.00', '₹349.00', '₹21,000.00'];

function initFlow() {
  const root = $<HTMLElement>('#flow');
  const pulses = $<SVGGElement>('#pulses');
  const log = $<HTMLOListElement>('#flow-log');
  const badge = $<HTMLElement>('#flow-badge');
  const wireIn = $<SVGPathElement>('#w-in');
  if (!root || !pulses || !log || !badge || !wireIn || still()) return;

  const wires = PROVIDERS.map((_, i) => $<SVGPathElement>(`#w-${i}`));
  const nodes = PROVIDERS.map((_, i) => $<SVGGElement>(`#p-${i}`));
  if (wires.some((w) => !w) || nodes.some((n) => !n)) return;

  const visible = watchVisible(root);
  const waitVisible = async () => {
    while (!visible()) await sleep(400);
  };
  let clock = new Date(2026, 0, 1, 12, 4, 3, 0).getTime();
  let n = 0;

  /** The counters under the diagram. They count this demo, starting from the lines already shown. */
  const counters = {
    routed: $<HTMLElement>('#t-routed'),
    ok: $<HTMLElement>('#t-ok'),
    failover: $<HTMLElement>('#t-failover'),
    breakers: $<HTMLElement>('#t-breakers'),
  };
  const count = (key: keyof typeof counters, change: 1 | -1 = 1) => {
    const el = counters[key];
    if (!el) return;
    el.textContent = String(Math.max(0, Number(el.textContent) + change));
    el.classList.remove('is-bump');
    void el.offsetWidth; // restart the highlight animation
    el.classList.add('is-bump');
  };

  const stamp = () => {
    clock += 180 + Math.round(Math.random() * 900);
    const d = new Date(clock);
    const p = (v: number, l = 2) => String(v).padStart(l, '0');
    return `${p(d.getHours())}:${p(d.getMinutes())}:${p(d.getSeconds())}.${p(d.getMilliseconds(), 3)}`;
  };

  const write = (kind: string, text: string, tone: '' | 'ok' | 'bad' | 'warn' = '') => {
    const li = document.createElement('li');
    const time = document.createElement('time');
    time.textContent = stamp();
    const b = document.createElement('b');
    if (tone) b.className = tone;
    b.textContent = kind;
    const span = document.createElement('span');
    span.textContent = text;
    li.append(time, b, span);
    log.append(li);
    while (log.children.length > 4) log.firstElementChild?.remove();
  };

  /**
   * Moves a square marker along a wire; resolves when it arrives. The page is black and white,
   * so a marker says what it is by form: solid for a payment on its way, hollow for an attempt
   * that fails (it stops short of the provider).
   */
  const MARK = 9;
  const travel = (path: SVGPathElement, kind: 'solid' | 'hollow', ms: number, stopAt = 1) =>
    new Promise<void>((done) => {
      const mark = document.createElementNS(SVG_NS, 'rect');
      mark.setAttribute('width', String(MARK));
      mark.setAttribute('height', String(MARK));
      mark.setAttribute('class', kind === 'hollow' ? 'flow__pulse flow__pulse--hollow' : 'flow__pulse');
      const place = (at: number) => {
        const pt = path.getPointAtLength(at);
        mark.setAttribute('x', String(pt.x - MARK / 2));
        mark.setAttribute('y', String(pt.y - MARK / 2));
      };
      const length = path.getTotalLength();
      place(0);
      pulses.append(mark);
      const started = performance.now();
      path.classList.add('is-hot');
      const step = (now: number) => {
        const t = Math.min(1, (now - started) / ms);
        const eased = t < 0.5 ? 2 * t * t : 1 - Math.pow(-2 * t + 2, 2) / 2;
        place(length * eased * stopAt);
        if (t < 1) {
          window.requestAnimationFrame(step);
        } else {
          mark.remove();
          path.classList.remove('is-hot');
          done();
        }
      };
      window.requestAnimationFrame(step);
    });

  const setState = (i: number, state: 'ok' | 'down' | 'half', label: string) => {
    const node = nodes[i]!;
    if (state === 'ok') node.removeAttribute('data-state');
    else node.setAttribute('data-state', state);
    const sub = node.querySelector('.flow__sub');
    if (sub) sub.textContent = label;
    wires[i]!.classList.toggle('is-down', state === 'down');
  };

  const flash = async (i: number) => {
    nodes[i]!.classList.add('is-hit');
    await sleep(420);
    nodes[i]!.classList.remove('is-hit');
  };

  /** One payment that succeeds on its first attempt. */
  const pay = async (i: number, rule = 'upi-default') => {
    const amount = AMOUNTS[n++ % AMOUNTS.length]!;
    await travel(wireIn, 'solid', 520);
    write('routing', `rule "${rule}" → ${PROVIDERS[i]}`);
    count('routed');
    await travel(wires[i]!, 'solid', 760);
    void flash(i);
    write('payment.succeeded', `${amount} · ${PROVIDERS[i]} · attempt 1`, 'ok');
    count('ok');
  };

  /** One payment whose first provider is unavailable: it fails over to the next one. */
  const payWithFailover = async (from: number, to: number) => {
    const amount = AMOUNTS[n++ % AMOUNTS.length]!;
    await travel(wireIn, 'solid', 520);
    write('routing', `rule "upi-default" → ${PROVIDERS[from]}`);
    count('routed');
    await travel(wires[from]!, 'hollow', 700, 0.62);
    write('attempt.failed', `${PROVIDERS[from]} · provider_unavailable`, 'bad');
    setState(from, 'down', 'breaker open');
    badge.textContent = '1 breaker open';
    badge.dataset.tone = 'warn';
    count('breakers');
    await sleep(380);
    write('failover', `safe to retry → ${PROVIDERS[to]}`, 'warn');
    count('failover');
    await travel(wires[to]!, 'solid', 780);
    void flash(to);
    write('payment.succeeded', `${amount} · ${PROVIDERS[to]} · attempt 2`, 'ok');
    count('ok');
  };

  const story = async () => {
    for (;;) {
      await waitVisible();
      await pay(0);
      await sleep(650);
      await pay(0);
      await sleep(650);
      await waitVisible();
      await payWithFailover(0, 1);
      await sleep(750);
      await pay(1);
      await sleep(600);
      await pay(2, 'cards-global');
      await sleep(600);
      await waitVisible();
      setState(0, 'half', 'half-open');
      write('breaker', 'razorpay half-open: one probe payment', 'warn');
      await sleep(900);
      await pay(0);
      setState(0, 'ok', 'healthy');
      badge.textContent = 'All providers healthy';
      delete badge.dataset.tone;
      count('breakers', -1);
      write('breaker', 'razorpay closed: back in rotation', 'ok');
      await sleep(1100);
      await pay(3, 'wallets');
      await sleep(900);
    }
  };
  void story();
}

/* ───────────── Code tabs (WAI-ARIA tabs with arrow keys) ───────────── */
function initTabs() {
  const tabs = $$<HTMLButtonElement>('#code [role="tab"]');
  if (tabs.length === 0) return;
  const select = (tab: HTMLButtonElement, focus = false) => {
    for (const t of tabs) {
      const on = t === tab;
      t.setAttribute('aria-selected', String(on));
      t.tabIndex = on ? 0 : -1;
      const panel = document.getElementById(t.getAttribute('aria-controls') ?? '');
      if (panel) panel.hidden = !on;
    }
    if (focus) tab.focus();
  };
  tabs.forEach((tab, i) => {
    tab.addEventListener('click', () => select(tab));
    tab.addEventListener('keydown', (e) => {
      let next = -1;
      if (e.key === 'ArrowRight') next = (i + 1) % tabs.length;
      else if (e.key === 'ArrowLeft') next = (i - 1 + tabs.length) % tabs.length;
      else if (e.key === 'Home') next = 0;
      else if (e.key === 'End') next = tabs.length - 1;
      if (next >= 0) {
        e.preventDefault();
        select(tabs[next]!, true);
      }
    });
  });
}

/** The snippets call this installation: show its real address instead of the documented default. */
function initOrigin() {
  if (!/^https?:$/.test(window.location.protocol)) return;
  for (const el of $$<HTMLElement>('[data-origin]')) el.textContent = window.location.origin;
}

/* ───────────── Sandbox scenarios (docs/guides/sandbox.md, "Magic values") ───────────── */
type Outcome = 'ok' | 'bad' | 'warn';
const SCENARIOS: Record<string, { amount: string; steps: string[]; end: [Outcome, string] }> = {
  '00': {
    amount: '250000',
    steps: [
      'Payment created and routed to the sandbox connection',
      'The customer approves it in the simulated UPI app',
      'The provider sends a success webhook',
    ],
    end: ['ok', 'Status: succeeded'],
  },
  '01': {
    amount: '250001',
    steps: ['Payment created and routed to the sandbox connection', 'The provider declines it immediately'],
    end: ['bad', 'Status: failed (card_declined or upi_customer_declined)'],
  },
  '06': {
    amount: '250006',
    steps: [
      'The provider accepts the request, then the connection times out',
      'The outcome is unknown, so PayMesh does not retry and does not fail over',
      'A status inquiry asks the provider what happened',
    ],
    end: ['ok', 'Status: succeeded, with no second charge'],
  },
  '10': {
    amount: '250010',
    steps: [
      'Payment created; the customer approves it',
      'The provider sends the same success webhook three times',
      'PayMesh processes the first and ignores the duplicates',
    ],
    end: ['ok', 'Status: succeeded, and your server gets one event'],
  },
  '12': {
    amount: '250012',
    steps: [
      'The provider reports the payment as failed',
      'Five minutes later it reports the same payment as succeeded',
      'PayMesh records the change and flags the payment as a late success',
    ],
    end: ['warn', 'Status: succeeded (late success, for you to review)'],
  },
  '17': {
    amount: '250017',
    steps: [
      'The first attempt is soft-declined: authentication_required',
      'PayMesh re-attempts on the same connection with 3-D Secure',
      'The customer completes the challenge',
    ],
    end: ['ok', 'Status: succeeded on the 3-D Secure attempt'],
  },
};

function initLab() {
  const chips = $$<HTMLButtonElement>('.chip[data-scenario]');
  const list = $<HTMLOListElement>('#lab-steps');
  const amount = $<HTMLElement>('#lab-amount');
  if (!list || !amount) return;
  const show = (chip: HTMLButtonElement) => {
    const scenario = SCENARIOS[chip.dataset.scenario ?? ''];
    if (!scenario) return;
    for (const c of chips) {
      const on = c === chip;
      c.classList.toggle('is-on', on);
      c.setAttribute('aria-pressed', String(on));
    }
    amount.textContent = scenario.amount;
    const items = [...scenario.steps.map((text) => ({ text, cls: '' })), { text: scenario.end[1], cls: `is-${scenario.end[0]}` }];
    list.replaceChildren(
      ...items.map((item, i) => {
        const li = document.createElement('li');
        li.textContent = item.text;
        if (item.cls) li.className = item.cls;
        li.style.setProperty('--i', String(i));
        return li;
      }),
    );
  };
  chips.forEach((chip) => chip.addEventListener('click', () => show(chip)));
}

initScrollChrome();
initReveal();
initOrigin();
initTabs();
initLab();
initMesh();
initFlow();
