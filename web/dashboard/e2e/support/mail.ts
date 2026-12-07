import { readFileSync, readdirSync } from 'node:fs';
import { join } from 'node:path';
import { expect } from '@playwright/test';

/**
 * E-mail of the local deployment: the development file transport writes one RFC 5322 message
 * per file, <unix-nanoseconds>-<8 hex>.eml, into <PAYMESH_E2E_LOCAL_DIR>/mail.
 */
export interface Mail {
  to: string;
  subject: string;
  text: string;
}

export function parseMail(raw: string): Mail {
  const src = raw.replace(/\r\n/g, '\n');
  const split = src.indexOf('\n\n');
  const headers = new Map<string, string>();
  for (const line of src.slice(0, split).replace(/\n[ \t]+/g, ' ').split('\n')) {
    const i = line.indexOf(':');
    if (i > 0) headers.set(line.slice(0, i).toLowerCase(), line.slice(i + 1).trim());
  }
  let text = src.slice(split + 2);
  if (headers.get('content-transfer-encoding')?.toLowerCase() === 'quoted-printable') {
    const latin1 = text.replace(/=\n/g, '').replace(/=([0-9A-Fa-f]{2})/g, (_, h: string) => String.fromCharCode(parseInt(h, 16)));
    text = Buffer.from(latin1, 'latin1').toString('utf8');
  }
  return { to: headers.get('to') ?? '', subject: headers.get('subject') ?? '', text };
}

/** Waits for a message to `to` with this subject (delivery goes through the jobs queue). */
export async function waitForMail(to: string, subject: RegExp): Promise<Mail> {
  const dir = join(process.env.PAYMESH_E2E_LOCAL_DIR!, 'mail');
  let found: Mail | undefined;
  await expect
    .poll(
      () => {
        let files: string[] = [];
        try {
          files = readdirSync(dir).filter((f) => f.endsWith('.eml'));
        } catch {
          // created with the first message
        }
        found = files
          .sort()
          .reverse()
          .map((f) => parseMail(readFileSync(join(dir, f), 'utf8')))
          .find((m) => m.to.includes(to) && subject.test(m.subject));
        return found !== undefined;
      },
      { message: `e-mail to ${to} with subject ${subject}`, timeout: 30_000 },
    )
    .toBe(true);
  return found!;
}
