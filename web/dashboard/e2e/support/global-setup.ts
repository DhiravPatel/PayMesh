import { execFileSync, spawn } from 'node:child_process';
import type { ChildProcess } from 'node:child_process';
import { randomBytes } from 'node:crypto';
import { createWriteStream, existsSync, rmSync, writeFileSync } from 'node:fs';
import { createServer } from 'node:http';
import type { Server } from 'node:http';
import { join, resolve } from 'node:path';
import { fileURLToPath } from 'node:url';
import { LOCAL_OWNER_EMAIL, LOCAL_PASSWORD, ROLES, roleEmail } from './constants';
import type { LocalState, Role } from './constants';

/**
 * Global setup of the self-contained E2E suite (playwright.local.config.ts).
 *
 *  1. `npm run build` of the dashboard and checkout.js (skip with PAYMESH_E2E_SKIP_BUILD=1);
 *  2. `go build ./cmd/paymesh` (the binary embeds web/dashboard/dist and web/checkout/dist);
 *  3. a scratch database owned by the non-superuser role paymesh_test_app, created through the
 *     admin DSN in PAYMESH_TEST_DATABASE_URL (same convention as internal/testdb; needs psql,
 *     override with PAYMESH_PSQL);
 *  4. `paymesh sandbox start` (init + serve all) listening on 127.0.0.1:PAYMESH_E2E_PORT,
 *     opened as http://localhost:PAYMESH_E2E_PORT, with e-mail written to <dir>/mail;
 *  5. one dashboard user per role (invited by the owner and accepted through the API) and a
 *     saved session per role.
 *
 * The returned function tears everything down: server, receiver, database, scratch directory
 * (kept with PAYMESH_E2E_KEEP=1 for debugging; the server log is <dir>/server.log).
 */

const here = fileURLToPath(new URL('.', import.meta.url));
const dashboardDir = resolve(here, '../..');
const repoDir = resolve(dashboardDir, '../..');
const APP_ROLE = 'paymesh_test_app';
const APP_PASSWORD = 'paymesh_test_app_pw'; // internal/testdb's fixed throwaway role password

function run(cmd: string, args: string[], cwd: string, env: NodeJS.ProcessEnv = process.env) {
  execFileSync(cmd, args, { cwd, env, stdio: ['ignore', 'inherit', 'inherit'] });
}

function psql(admin: string, sql: string[]) {
  const bin = process.env.PAYMESH_PSQL ?? 'psql';
  const args = [admin, '-X', '-q', '-v', 'ON_ERROR_STOP=1'];
  for (const s of sql) args.push('-c', s);
  execFileSync(bin, args, { stdio: ['ignore', 'ignore', 'inherit'] });
}

/** A random address in 10/8, sent as X-Forwarded-For (the server trusts loopback) so the
 *  per-IP sign-in rate limit (10/min) does not throttle the suite's many sign-ins. */
export function freshIP(): string {
  const b = randomBytes(3);
  return `10.${b.readUInt8(0)}.${b.readUInt8(1)}.${Math.max(1, b.readUInt8(2))}`;
}

async function waitReady(base: string, proc: ChildProcess, log: string) {
  const deadline = Date.now() + 90_000;
  for (;;) {
    if (proc.exitCode !== null) throw new Error(`paymesh exited with code ${proc.exitCode}; see ${log}`);
    try {
      const r = await fetch(`${base}/health/ready`);
      if (r.ok) return;
    } catch {
      // not listening yet
    }
    if (Date.now() > deadline) throw new Error(`paymesh did not become ready in 90 s; see ${log}`);
    await new Promise((r) => setTimeout(r, 250));
  }
}

interface Session {
  cookie: string;
  csrf: string;
}

async function login(base: string, email: string, password: string): Promise<Session> {
  const r = await fetch(`${base}/v1/auth/login`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json', 'X-Forwarded-For': freshIP() },
    body: JSON.stringify({ email, password }),
  });
  if (!r.ok) throw new Error(`login ${email}: ${r.status} ${await r.text()}`);
  const set = r.headers.getSetCookie().find((c) => c.startsWith('paymesh_session='));
  if (!set) throw new Error(`login ${email}: no session cookie`);
  const body = (await r.json()) as { csrf_token: string };
  return { cookie: set.split(';')[0]!.slice('paymesh_session='.length), csrf: body.csrf_token };
}

async function invite(base: string, owner: Session, role: Role): Promise<void> {
  const email = roleEmail(role);
  const r = await fetch(`${base}/v1/admin/users`, {
    method: 'POST',
    headers: {
      'Content-Type': 'application/json',
      Cookie: `paymesh_session=${owner.cookie}`,
      'X-CSRF-Token': owner.csrf,
      'Idempotency-Key': `e2e-invite-${role}`,
    },
    body: JSON.stringify({ email, role }),
  });
  if (r.status !== 201) throw new Error(`invite ${role}: ${r.status} ${await r.text()}`);
  const u = (await r.json()) as { id: string; invite_url: string };
  const token = decodeURIComponent(new URL(u.invite_url).hash.replace(/^#token=/, ''));
  const a = await fetch(`${base}/v1/auth/invitations/accept`, {
    method: 'POST',
    headers: { 'Content-Type': 'application/json', 'X-Forwarded-For': freshIP() },
    body: JSON.stringify({ token, password: LOCAL_PASSWORD }),
  });
  if (a.status !== 204) throw new Error(`accept ${role}: ${a.status} ${await a.text()}`);
  if (role === 'support') {
    // Support refunds "≤ limit" (spec 09 §9.4) and cannot refund until a limit is set.
    const p = await fetch(`${base}/v1/admin/users/${u.id}`, {
      method: 'PATCH',
      headers: {
        'Content-Type': 'application/json',
        Cookie: `paymesh_session=${owner.cookie}`,
        'X-CSRF-Token': owner.csrf,
        'Idempotency-Key': 'e2e-support-refund-limit',
      },
      body: JSON.stringify({ refund_limit: 1_000_000 }),
    });
    if (p.status !== 200) throw new Error(`support refund_limit: ${p.status} ${await p.text()}`);
  }
}

function storageState(dir: string, role: Role, s: Session): string {
  const file = join(dir, `storage-${role}.json`);
  writeFileSync(
    file,
    JSON.stringify({
      cookies: [
        { name: 'paymesh_session', value: s.cookie, domain: 'localhost', path: '/', expires: -1, httpOnly: true, secure: false, sameSite: 'Lax' },
      ],
      origins: [],
    }),
  );
  return file;
}

function startReceiver(): Promise<Server> {
  // Answers every webhook delivery with 200.
  const srv = createServer((req, res) => {
    req.resume();
    req.on('end', () => {
      res.writeHead(200, { 'Content-Type': 'application/json' });
      res.end('{"received":true}');
    });
  });
  return new Promise((ok) => srv.listen(0, '127.0.0.1', () => ok(srv)));
}

function assertPortFree(port: number): Promise<void> {
  return new Promise((ok, fail) => {
    const s = createServer();
    s.once('error', () => fail(new Error(`port ${port} is in use; set PAYMESH_E2E_PORT to a free port`)));
    s.listen(port, '127.0.0.1', () => s.close(() => ok()));
  });
}

export default async function globalSetup() {
  const dir = process.env.PAYMESH_E2E_LOCAL_DIR;
  const port = Number(process.env.PAYMESH_E2E_PORT);
  const base = process.env.PAYMESH_E2E_URL;
  if (!dir || !port || !base) throw new Error('run the local suite with: npm run e2e:local (playwright.local.config.ts)');
  const admin = process.env.PAYMESH_TEST_DATABASE_URL;
  if (!admin) {
    throw new Error('PAYMESH_TEST_DATABASE_URL (admin DSN, e.g. postgres://postgres@localhost:5432/paymesh_test) is required');
  }
  const started = Date.now();
  await assertPortFree(port);

  if (process.env.PAYMESH_E2E_SKIP_BUILD !== '1') {
    run('npm', ['run', 'build'], dashboardDir);
    run('npm', ['run', 'build'], resolve(repoDir, 'web/checkout'));
  }
  const bin = join(dir, 'paymesh');
  run('go', ['build', '-o', bin, './cmd/paymesh'], repoDir);

  // Scratch database, as internal/testdb does it (serialised role setup, non-superuser owner).
  const dbName = `paymesh_e2e_${randomBytes(6).toString('hex')}`;
  psql(admin, [
    'SELECT pg_advisory_lock(7140431)',
    `DO $$ BEGIN
       IF NOT EXISTS (SELECT 1 FROM pg_roles WHERE rolname = '${APP_ROLE}') THEN
         CREATE ROLE ${APP_ROLE} LOGIN NOSUPERUSER NOBYPASSRLS PASSWORD '${APP_PASSWORD}';
       ELSE
         ALTER ROLE ${APP_ROLE} LOGIN NOSUPERUSER NOBYPASSRLS PASSWORD '${APP_PASSWORD}';
       END IF; END $$`,
    'SELECT pg_advisory_unlock(7140431)',
    `CREATE DATABASE ${dbName} OWNER ${APP_ROLE}`,
  ]);
  const dbURL = new URL(admin);
  dbURL.username = APP_ROLE;
  dbURL.password = APP_PASSWORD;
  dbURL.pathname = `/${dbName}`;
  if (!dbURL.searchParams.get('sslmode')) dbURL.searchParams.set('sslmode', 'disable');

  const receiver = await startReceiver();
  const recvAddr = receiver.address();
  const receiverURL = `http://127.0.0.1:${typeof recvAddr === 'object' && recvAddr ? recvAddr.port : 0}/hooks`;

  const logFile = join(dir, 'server.log');
  const log = createWriteStream(logFile);
  let stdout = '';
  const proc = spawn(bin, ['sandbox', 'start', '--admin-email', LOCAL_OWNER_EMAIL], {
    cwd: dir,
    env: {
      ...process.env,
      PAYMESH_DATABASE_URL: dbURL.toString(),
      PAYMESH_MASTER_KEY_FILE: join(dir, 'master.key'),
      PAYMESH_PUBLIC_BASE_URL: base,
      PAYMESH_HTTP_ADDR: `127.0.0.1:${port}`,
      PAYMESH_INIT_ADMIN_PASSWORD: LOCAL_PASSWORD,
      PAYMESH_TRUSTED_PROXIES: '127.0.0.1/32,::1/128',
      PAYMESH_LOG_LEVEL: process.env.PAYMESH_E2E_LOG_LEVEL ?? 'warn',
      PAYMESH_DATA_DIR: dir,
      PAYMESH_EMAIL_FILE_DIR: join(dir, 'mail'), // read by support/mail.ts
    },
    stdio: ['ignore', 'pipe', 'pipe'],
  });
  proc.stdout!.on('data', (b: Buffer) => {
    stdout += b.toString();
    log.write(b);
  });
  proc.stderr!.on('data', (b: Buffer) => log.write(b));

  const teardown = async () => {
    if (proc.exitCode === null) {
      proc.kill('SIGTERM');
      await new Promise((r) => {
        const t = setTimeout(() => {
          proc.kill('SIGKILL');
          r(null);
        }, 15_000);
        proc.once('exit', () => {
          clearTimeout(t);
          r(null);
        });
      });
    }
    await new Promise((r) => receiver.close(() => r(null)));
    log.end();
    try {
      psql(admin, [`DROP DATABASE IF EXISTS ${dbName} WITH (FORCE)`]);
    } catch (e) {
      console.warn(`e2e teardown: could not drop ${dbName}: ${String(e)}`);
    }
    if (process.env.PAYMESH_E2E_KEEP !== '1') rmSync(dir, { recursive: true, force: true });
    else console.log(`e2e: kept ${dir}`);
  };

  try {
    await waitReady(base, proc, logFile);
    const pick = (label: string) => {
      const m = new RegExp(`${label}:\\s+(\\S+)`).exec(stdout);
      if (!m?.[1]) throw new Error(`"${label}" not found in paymesh init output; see ${logFile}`);
      return m[1];
    };
    const owner = await login(base, LOCAL_OWNER_EMAIL, LOCAL_PASSWORD);
    const storage = { owner: storageState(dir, 'owner', owner) } as Record<Role, string>;
    for (const role of ROLES) {
      if (role === 'owner') continue;
      await invite(base, owner, role);
      storage[role] = storageState(dir, role, await login(base, roleEmail(role), LOCAL_PASSWORD));
    }
    const state: LocalState = {
      baseURL: base,
      tenantId: pick('Tenant'),
      secretKey: pick('Test secret key'),
      publishableKey: pick('Test publishable key'),
      sandboxConnectionId: pick('Sandbox connection'),
      receiverURL,
      storageState: storage,
    };
    writeFileSync(join(dir, 'state.json'), JSON.stringify(state, null, 2));
    if (!existsSync(join(dir, 'state.json'))) throw new Error('state.json not written');
    console.log(`e2e: paymesh sandbox ready at ${base} (db ${dbName}) in ${((Date.now() - started) / 1000).toFixed(1)} s`);
  } catch (e) {
    await teardown();
    throw e;
  }
  return teardown;
}
