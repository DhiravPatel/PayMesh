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

/* ───────────── Gateway switch: a selector that moves the traffic between gateways ───────────── */
const GATEWAYS = ['Razorpay', 'Cashfree', 'Stripe'] as const;
/** The diagram's geometry, in the units of its viewBox. */
const SW = { start: 124, pivot: 290, end: 466, feedY: 150, laneY: [60, 150, 240], speed: 150, every: 470, mark: 9 };
const SW_HALF_OPEN_MS = 4600;
const SW_RECOVER_MS = 6600;
const FLAP_LETTERS = 'ABCDEFGHIJKLMNOPQRSTUVWXYZ';
type GatewayHealth = 'up' | 'down' | 'half';

function initSwitch() {
  const root = $<HTMLElement>('#switch');
  const controls = $<HTMLElement>('.sw__controls');
  const layer = $<SVGGElement>('#sw-packets');
  const knob = $<SVGGElement>('#sw-knob');
  const route = $<SVGPathElement>('#sw-route');
  const badge = $<HTMLElement>('#sw-badge');
  const outage = $<HTMLButtonElement>('#sw-outage');
  const outageText = $<HTMLElement>('#sw-outage-text');
  if (!root || !controls || !layer || !knob || !route || !badge || !outage || !outageText) return;
  const boxes = GATEWAYS.map((_, i) => $<SVGGElement>(`#sw-gw-${i}`));
  const options = $$<HTMLLabelElement>('.sw__opt', root);
  const radios = $$<HTMLInputElement>('input[name="sw-gateway"]', root);
  if (boxes.some((box) => !box) || options.length !== GATEWAYS.length || radios.length !== GATEWAYS.length) return;
  const tiles = $$<HTMLElement>('#sw-flap i');
  const switchCount = $<HTMLElement>('#sw-switches');
  const openCount = $<HTMLElement>('#sw-open');
  const live = $<HTMLElement>('#sw-live');

  const health: GatewayHealth[] = GATEWAYS.map(() => 'up');
  const timers: number[][] = GATEWAYS.map(() => []);
  let preferred = 0; // the gateway the rule sends payments to
  let active = 0; // the gateway that is getting them: the preferred one, or the next healthy one
  let probe: number | null = null; // a half-open gateway waiting for its one probe payment
  let switches = 0;

  /* ── Moving payments (only when motion is allowed) ── */
  type Packet = { el: SVGRectElement; s: number; lane: number | null; back: boolean };
  const packets: Packet[] = [];
  const feed = SW.pivot - SW.start;
  const rise = (lane: number) => Math.abs(SW.laneY[lane]! - SW.feedY);
  const place = (p: Packet) => {
    let x = SW.start + Math.min(p.s, feed);
    let y = SW.feedY;
    if (p.lane !== null && p.s > feed) {
      const laneY = SW.laneY[p.lane]!;
      const along = p.s - feed;
      if (along <= rise(p.lane)) {
        x = SW.pivot;
        y = SW.feedY + Math.sign(laneY - SW.feedY) * along;
      } else {
        x = SW.pivot + (along - rise(p.lane));
        y = laneY;
      }
    }
    p.el.setAttribute('x', String(x - SW.mark / 2));
    p.el.setAttribute('y', String(y - SW.mark / 2));
  };
  const spawn = () => {
    const el = document.createElementNS(SVG_NS, 'rect');
    el.setAttribute('width', String(SW.mark));
    el.setAttribute('height', String(SW.mark));
    el.setAttribute('class', 'flow__pulse');
    const packet: Packet = { el, s: 0, lane: null, back: false };
    place(packet);
    layer.append(el);
    packets.push(packet);
  };
  const advance = (dt: number) => {
    for (let i = packets.length - 1; i >= 0; i--) {
      const p = packets[i]!;
      if (p.back) {
        // Its gateway went down: back to the switch, then out again on the lane now selected.
        p.s -= SW.speed * 1.7 * dt;
        if (p.s <= feed) {
          p.s = feed;
          p.back = false;
          p.lane = active;
          p.el.setAttribute('class', 'flow__pulse');
        }
      } else {
        p.s += SW.speed * dt;
        if (p.lane === null && p.s >= feed) {
          p.lane = probe ?? active;
          probe = null;
        }
        if (p.lane !== null && p.s >= feed + rise(p.lane) + (SW.end - SW.pivot)) {
          p.el.remove();
          packets.splice(i, 1);
          continue;
        }
      }
      place(p);
    }
  };

  /* ── The letter board ── */
  const flapRun = tiles.map(() => 0);
  const setFlap = (text: string) => {
    tiles.forEach((tile, i) => {
      const target = text[i] ?? '';
      const run = ++flapRun[i]!;
      if (tile.textContent === target) return;
      if (still()) {
        tile.textContent = target;
        return;
      }
      // Each tile flips through a few letters before it lands, a little later than the one before.
      const hops = 2 + (i % 3);
      let hop = 0;
      const flip = () => {
        hop += 1;
        const landing = hop >= hops;
        const next = landing ? target : FLAP_LETTERS[(i * 7 + hop * 11 + switches * 5) % FLAP_LETTERS.length]!;
        const away = tile.animate([{ transform: 'rotateX(0deg)' }, { transform: 'rotateX(-90deg)' }], {
          duration: 75,
          delay: hop === 1 ? i * 45 : 0,
          easing: 'ease-in',
          fill: 'forwards',
        });
        away.onfinish = () => {
          if (flapRun[i] !== run) {
            away.cancel();
            return;
          }
          tile.textContent = next;
          const back = tile.animate([{ transform: 'rotateX(90deg)' }, { transform: 'rotateX(0deg)' }], {
            duration: 75,
            easing: 'ease-out',
          });
          away.cancel();
          back.onfinish = () => {
            if (!landing && flapRun[i] === run) flip();
          };
        };
      };
      flip();
    });
  };

  /* ── State and drawing ── */
  const upCount = () => health.filter((h) => h === 'up').length;
  const firstHealthy = () => {
    for (let k = 0; k < GATEWAYS.length; k++) {
      const i = (preferred + k) % GATEWAYS.length;
      if (health[i] === 'up') return i;
    }
    return active;
  };
  const look = (i: number) => (health[i] === 'down' ? 'down' : health[i] === 'half' ? 'half' : i === active ? 'active' : 'standby');
  const word = (i: number) =>
    health[i] === 'down' ? 'breaker open' : health[i] === 'half' ? 'half-open' : i === active ? 'active' : 'standby';

  const render = (moved: boolean) => {
    const y = SW.laneY[active]!;
    knob.style.transform = `translate(${SW.pivot}px, ${y}px)`;
    route.setAttribute('d', `M${SW.pivot} ${SW.feedY} V${y} H${SW.end}`);
    if (moved && !still()) {
      const length = route.getTotalLength();
      route.animate(
        [
          { strokeDasharray: `${length}`, strokeDashoffset: length },
          { strokeDasharray: `${length}`, strokeDashoffset: 0 },
        ],
        { duration: 520, easing: 'cubic-bezier(0.2, 0.7, 0.2, 1)' },
      );
    }
    GATEWAYS.forEach((_, i) => {
      const box = boxes[i]!;
      box.dataset.state = look(i);
      const sub = box.querySelector('.flow__sub');
      if (sub) sub.textContent = word(i);
      const option = options[i]!;
      option.dataset.state = look(i);
      const tag = option.querySelector('em');
      if (tag) tag.textContent = i === active && i !== preferred ? 'active (failover)' : word(i);
      radios[i]!.checked = i === preferred;
      radios[i]!.disabled = health[i] !== 'up';
    });
    const last = upCount() <= 1;
    outageText.textContent = last ? 'One gateway has to stay up' : `Take ${GATEWAYS[active]} down`;
    outage.setAttribute('aria-disabled', String(last));
    const unwell = health.findIndex((h) => h !== 'up');
    if (unwell < 0) {
      badge.textContent = 'All gateways healthy';
      delete badge.dataset.tone;
    } else {
      badge.textContent = `${GATEWAYS[unwell]} ${health[unwell] === 'half' ? 'half-open' : 'down'} · using ${GATEWAYS[active]}`;
      badge.dataset.tone = 'warn';
    }
    if (switchCount) switchCount.textContent = String(switches);
    if (openCount) openCount.textContent = String(health.filter((h) => h === 'down').length);
    setFlap(GATEWAYS[active]!.toUpperCase());
  };

  /** Works out which gateway gets the payments now and redraws. */
  const sync = () => {
    const next = firstHealthy();
    const moved = next !== active;
    if (moved) {
      active = next;
      switches += 1;
    }
    render(moved);
  };

  // Until the visitor uses the controls, the switch demonstrates itself.
  let auto = !still();
  const takeOver = () => {
    auto = false;
  };
  const announce = (text: string) => {
    if (live && !auto) live.textContent = text;
  };

  /** Takes a gateway down. Its breaker opens, later lets one probe payment through, then closes. */
  const fail = (i: number) => {
    if (health[i] !== 'up' || upCount() <= 1) return;
    health[i] = 'down';
    for (const p of packets) {
      if (p.lane === i && !p.back) {
        p.back = true;
        p.el.setAttribute('class', 'flow__pulse flow__pulse--hollow');
      }
    }
    if (!still()) {
      boxes[i]!.querySelector('.sw__gw-in')?.animate(
        [
          { transform: 'translateX(0)' },
          { transform: 'translateX(-5px)' },
          { transform: 'translateX(5px)' },
          { transform: 'translateX(-3px)' },
          { transform: 'translateX(0)' },
        ],
        { duration: 340 },
      );
    }
    timers[i]!.forEach((id) => window.clearTimeout(id));
    timers[i] = [
      window.setTimeout(() => {
        health[i] = 'half';
        probe = i;
        sync();
      }, SW_HALF_OPEN_MS),
      window.setTimeout(() => {
        health[i] = 'up';
        if (probe === i) probe = null;
        sync();
        announce(`${GATEWAYS[i]} has recovered. Payments go to ${GATEWAYS[active]}.`);
      }, SW_RECOVER_MS),
    ];
    sync();
  };

  controls.addEventListener('pointerdown', takeOver);
  controls.addEventListener('keydown', takeOver);
  controls.addEventListener('focusin', takeOver);
  radios.forEach((radio, i) => {
    radio.addEventListener('change', () => {
      if (!radio.checked) return;
      takeOver();
      preferred = i;
      sync();
      announce(`Payments now go to ${GATEWAYS[active]}.`);
    });
  });
  outage.addEventListener('click', () => {
    takeOver();
    if (upCount() <= 1) {
      announce('One gateway has to stay up.');
      return;
    }
    const name = GATEWAYS[active]!;
    fail(active);
    announce(`${name} is down. Its breaker is open, so payments switched to ${GATEWAYS[active]}.`);
  });
  render(false);
  if (still()) return;

  const visible = watchVisible(root);
  let before = performance.now();
  let sinceSpawn = SW.every;
  const frame = (now: number) => {
    window.requestAnimationFrame(frame);
    const dt = Math.min(0.05, (now - before) / 1000);
    before = now;
    if (!visible()) return;
    sinceSpawn += dt * 1000;
    if (sinceSpawn >= SW.every) {
      sinceSpawn = 0;
      spawn();
    }
    advance(dt);
  };
  window.requestAnimationFrame(frame);

  const onScreen = async () => {
    while (auto && !visible()) await sleep(400);
  };
  const demo = async () => {
    while (auto) {
      await onScreen();
      await sleep(2800);
      if (!auto) return;
      fail(active); // an outage: the breaker opens, traffic moves, the gateway recovers
      await sleep(SW_RECOVER_MS + 1800);
      if (!auto) return;
      await onScreen();
      preferred = 2; // a change of rule: send payments to another gateway
      sync();
      await sleep(3400);
      if (!auto) return;
      preferred = 0;
      sync();
      await sleep(900);
    }
  };
  void demo();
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
initSwitch();
initLab();
initMesh();
initFlow();
