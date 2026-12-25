import { expect, Locator, Page, test } from '@playwright/test';
import { createHash } from 'node:crypto';
import { readFileSync } from 'node:fs';

// The test server runs against the Auth and Firestore emulators (make
// test-server). Data the laptop agent would publish is seeded through the
// emulator's REST API with the admin token, which bypasses the rules.
const PROJECT = 'peyk-test';
const FIRESTORE = `http://127.0.0.1:8181/v1/projects/${PROJECT}/databases/(default)/documents`;
const AUTH = `http://127.0.0.1:9190`;
const admin = { Authorization: 'Bearer owner' };
const EMAIL = 'owner@example.com';
const PNG = Buffer.from('iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNk+M9QDwADhgGAWjR9awAAAABJRU5ErkJggg==', 'base64');
const PNG2 = Buffer.from('iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAQAAAC1HAwCAAAAC0lEQVR42mP8/x8AAwMCAO+ip1sAAAAASUVORK5CYII=', 'base64');

type Value = string | number | boolean | Date | Buffer | null | Value[] | { [k: string]: Value };

function encode(v: Value): Record<string, unknown> {
  if (v === null) return { nullValue: null };
  if (Buffer.isBuffer(v)) return { bytesValue: v.toString('base64') };
  if (v instanceof Date) return { timestampValue: v.toISOString() };
  if (Array.isArray(v)) return { arrayValue: { values: v.map(encode) } };
  if (typeof v === 'string') return { stringValue: v };
  if (typeof v === 'boolean') return { booleanValue: v };
  if (typeof v === 'number') return Number.isInteger(v) ? { integerValue: String(v) } : { doubleValue: v };
  return { mapValue: { fields: Object.fromEntries(Object.entries(v).map(([k, x]) => [k, encode(x)])) } };
}

async function put(page: Page, path: string, data: Record<string, Value>) {
  const res = await page.request.patch(`${FIRESTORE}/${path}`, {
    headers: admin,
    data: { fields: Object.fromEntries(Object.entries(data).map(([k, v]) => [k, encode(v)])) },
  });
  expect(res.ok(), await res.text()).toBe(true);
}

async function get(page: Page, path: string) {
  const res = await page.request.get(`${FIRESTORE}/${path}`, { headers: admin });
  expect(res.ok(), await res.text()).toBe(true);
  return (await res.json()).fields;
}

async function list(page: Page, collection: string) {
  const res = await page.request.get(`${FIRESTORE}/${collection}`, { headers: admin });
  return ((await res.json()).documents ?? []) as { name: string; fields: Record<string, any> }[];
}

async function signIn(page: Page) {
  const popupPromise = page.waitForEvent('popup');
  await page.getByRole('button', { name: 'Sign in with Google' }).click();
  const popup = await popupPromise;
  await popup.waitForLoadState();
  const existing = popup.getByText(EMAIL);
  if (await existing.isVisible().catch(() => false)) {
    await existing.click();
  } else {
    await popup.getByText('Add new account').click();
    await popup.getByLabel('Email').fill(EMAIL);
    await popup.getByRole('button', { name: /Sign in with Google\.com/ }).click();
  }
  await popup.waitForEvent('close');
}

// A cleared worker takes a task where a reply would go, so the reply tests
// give it a conversation and hand it back cleared, as the tests after expect.
async function setCleared(page: Page, cleared: boolean) {
  const res = await page.request.patch(`${FIRESTORE}/sessions/k?updateMask.fieldPaths=cleared`, { headers: admin, data: { fields: { cleared: encode(cleared) } } });
  expect(res.ok()).toBe(true);
}

async function makeOwner(page: Page) {
  const lookup = await page.request.post(`${AUTH}/identitytoolkit.googleapis.com/v1/projects/${PROJECT}/accounts:lookup`, {
    headers: admin, data: { email: [EMAIL] },
  });
  const uid = (await lookup.json()).users[0].localId;
  const update = await page.request.post(`${AUTH}/identitytoolkit.googleapis.com/v1/projects/${PROJECT}/accounts:update`, {
    headers: admin, data: { localId: uid, customAttributes: JSON.stringify({ owner: true }) },
  });
  expect(update.ok()).toBe(true);
}

// Passkeys need a real domain, and the test server is reached by IP, so the
// browser's assertion is stubbed; Go tests verify real signatures. The stub
// counts its prompts in window.prompts.
async function passkeyOn(page: Page) {
  await page.evaluate(() => {
    const bytes = () => new Uint8Array([1, 2, 3]).buffer;
    (window as any).prompts = 0;
    Object.defineProperty(navigator.credentials, 'get', {
      configurable: true,
      value: async () => {
        (window as any).prompts++;
        return { rawId: bytes(), response: { authenticatorData: bytes(), clientDataJSON: bytes(), signature: bytes() } };
      },
    });
  });
}

const prompts = (page: Page) => page.evaluate(() => (window as any).prompts as number);

async function seed(page: Page) {
  const now = new Date();
  const minutesAgo = (m: number) => new Date(now.getTime() - m * 60_000);
  await put(page, 'laptop/status', { online: true, seen_at: now });
  await put(page, 'laptop/usage', {
    five_hour: { used: 23.4, resets_at: new Date(now.getTime() + 2 * 3600_000) },
    seven_day: { used: 95, resets_at: new Date(now.getTime() + 50 * 3600_000) },
    antigravity: [{
      name: 'Gemini',
      five_hour: { used: 100, resets_at: new Date(now.getTime() + 25 * 60_000) },
      seven_day: { used: 97, resets_at: new Date(now.getTime() + 3 * 86400_000) },
    }],
  });
  await put(page, 'laptop/actions', {
    included: 2000, used: 760, resets_at: new Date(now.getTime() + 10 * 86400_000),
    repos: [{ repo: 'maclir/hamta', minutes: 410 }, { repo: 'maclir/knip', minutes: 250 }],
  });
  await put(page, 'sessions/k', {
    id: 'k', title: 'knip', path: '/c/knip', aoe_status: 'idle', state: 'unpushed', updated_at: now,
    git: {
      branch: 'main', upstream: 'origin/main', unpushed: 2, dirty: 0, last: { hash: '3f2a1c4', subject: 'Report unused exports', at: minutesAgo(12) },
      pending: [{ hash: '3f2a1c4', subject: 'Report unused exports', at: minutesAgo(12) }, { hash: '9b0e7d2', subject: 'Scan barrel files', at: minutesAgo(40) }],
    },
    message: { text: '## Done\n\nCommitted **3f2a1c4**.\n\n- `make test` passes', at: minutesAgo(12) },
    prompt: { text: 'Detect unused exports', at: minutesAgo(20) },
  });
  await put(page, 'sessions/h', {
    id: 'h', title: 'hamta', path: '/c/hamta', aoe_status: 'waiting', state: 'needs_input', updated_at: now,
    message: { text: 'Include archived rows?', at: minutesAgo(4) },
  });
  await put(page, 'projects/knip', { name: 'knip', path: '/c/knip', session_id: 'k', free: true, busy: '', active: minutesAgo(12) });
  await put(page, 'projects/hamta', { name: 'hamta', path: '/c/hamta', session_id: 'h', free: false, busy: 'needs input', active: minutesAgo(4) });
  await put(page, 'tasks/sent', { project: 'hamta', text: 'Add CSV export', status: 'dispatched', session_id: 'h', created_at: minutesAgo(60), dispatched_at: minutesAgo(30) });
  await put(page, 'tasks/old', { project: 'knip', text: 'Detect unused exports', status: 'done', session_id: 'k', conversation_id: 'c-old', created_at: minutesAgo(90), done_at: minutesAgo(12), commit: '3f2a1c4' });
}

test.describe('signed in', () => {
  test.describe.configure({ mode: 'serial' });
  // One browser stays signed in across these steps, as a phone would.
  let page: Page;

  test.beforeAll(async ({ browser, request }) => {
    await request.delete(`http://127.0.0.1:8181/emulator/v1/projects/${PROJECT}/databases/(default)/documents`);
    await request.delete(`${AUTH}/emulator/v1/projects/${PROJECT}/accounts`);
    page = await (await browser.newContext()).newPage();
  });

  test.afterAll(async () => page.context().close());

  test('a new account is not the owner until the laptop says so', async () => {
    await seed(page);
    await page.goto('/');
    await signIn(page);
    await expect(page.getByText(`${EMAIL} is signed in but is not the owner.`)).toBeVisible();
    await expect(page.getByText(`make owner EMAIL=${EMAIL}`)).toBeVisible();

    await makeOwner(page);
    await page.getByRole('button', { name: 'Sign out' }).click();
    await signIn(page);
    await expect(page.locator('#home')).toHaveClass(/\bon\b/);
    const usage = page.getByRole('button', { name: 'Laptop online; Usage: Claude 5h 77% left, 7d 5% left; Antigravity Gemini 5h 0% left, 7d 3% left; Actions 1,240 of 2,000 minutes left' });
    await expect(usage.locator('.meter')).toHaveCount(5);
    await expect(usage.locator('.meter.low')).toHaveCount(2);
    await expect(usage.locator('.meter.out')).toHaveCount(1);
    await expect(usage.locator('.meter.cc i').first()).toHaveAttribute('style', 'width: 23%;');
    await expect(usage.locator('.meter.ag.out i')).toHaveAttribute('style', 'width: 100%;');
    await expect(usage.locator('.meter.gh i')).toHaveAttribute('style', 'width: 38%;');

    await usage.click();
    const pop = page.getByRole('dialog', { name: 'Status and usage' });
    await expect(pop.locator('.upstat.on')).toHaveText('Online');
    const claude = pop.getByRole('link', { name: 'Claude Code: 5h 77% left, 7d 5% left' });
    await expect(claude).toHaveAttribute('href', 'https://claude.ai/settings/usage');
    await expect(claude.locator('.upct')).toHaveText(['77%', '5%']);
    await expect(claude.locator('.unote')).toHaveText([/^1h$/, /^2d$/]);
    await expect(claude.locator('.unote.low')).toHaveText('2d');
    const gemini = pop.getByRole('link', { name: 'Antigravity Gemini: 5h 0% left, 7d 3% left' });
    await expect(gemini.locator('.upct')).toHaveText(['0%', '3%']);
    await expect(gemini.locator('.unote.out')).toHaveText(/^2\dm$/);
    await expect(gemini.locator('.unote.low')).toHaveText(/^2d$/);
    const actions = pop.getByRole('link', { name: 'GitHub Actions: 1,240 of 2,000 minutes left' });
    await expect(actions).toHaveAttribute('href', 'https://github.com/settings/billing');
    await expect(actions.locator('.upct')).toHaveText('1,240 / 2,000 min');
    await expect(actions.locator('.unote')).toHaveText(/^9d$/);
    await expect(pop.locator('.urepos')).toContainText('hamta 410m');
    await page.keyboard.press('Escape');
    await expect(pop).toBeHidden();

    const viewport = page.viewportSize()!;
    for (const [width, fits] of [[375, 344], [360, 336], [300, 276]]) {
      await page.setViewportSize({ width, height: viewport.height });
      await usage.click();
      const box = (await pop.boundingBox())!;
      expect(box.x).toBeGreaterThanOrEqual(12);
      expect(box.width).toBe(fits);
      await page.keyboard.press('Escape');
    }
    await page.setViewportSize(viewport);
  });

  test('the board groups sessions and shows what each is doing', async () => {
    await page.goto('/');
    await expect(page.getByRole('heading', { name: 'Needs you' })).toBeVisible();
    await expect(page.locator('nav.tabs')).toHaveCount(0);
    await expect(page.locator('.hpage').getByRole('button', { name: 'New task' })).toBeVisible();
    const hamta = page.locator('.card', { hasText: 'hamta' });
    await expect(hamta.getByText('needs input')).toBeVisible();
    await expect(hamta.getByText('Task: Add CSV export')).toBeVisible();
    const knip = page.locator('.card', { hasText: 'knip' });
    await expect(knip.getByLabel('2 unpushed commits')).toHaveText('2');
    await expect(knip.locator('.chip')).toHaveCount(0);
    const menuBlocked = (el: Element) => !el.dispatchEvent(new MouseEvent('contextmenu', { bubbles: true, cancelable: true }));
    expect(await knip.evaluate(menuBlocked)).toBe(true);
    expect(await page.locator('.hpage').getByRole('button', { name: 'New task' }).evaluate(menuBlocked)).toBe(true);

    await knip.click();
    // A link in a reply keeps the browser's menu so it can be copied.
    expect(await page.locator('.reply').first().evaluate((reply) => {
      const link = reply.appendChild(Object.assign(document.createElement('a'), { href: '/x', textContent: 'x' }));
      const blocked = !link.dispatchEvent(new MouseEvent('contextmenu', { bubbles: true, cancelable: true }));
      link.remove();
      return blocked;
    })).toBe(false);
    await expect(page.getByRole('heading', { name: 'Unpushed commits · 2' })).toBeVisible();
    await expect(page.locator('.pending li')).toHaveText([/3f2a1c4 Report unused exports/, /9b0e7d2 Scan barrel files/]);
    await expect(page.getByRole('heading', { name: 'Done' })).toBeVisible();
    await expect(page.locator('.reply.sent')).toHaveText('Detect unused exports');
    await expect(page.locator('.reply strong')).toHaveText('3f2a1c4');
    await expect(page.locator('.reply code')).toHaveText('make test');

    await page.getByRole('link', { name: 'Back to workers' }).click();
    await expect(page).toHaveURL(/\/#$/);
    await expect(page.getByRole('link', { name: 'peyk' })).toBeVisible();
    await expect(page.getByRole('heading', { name: 'Needs you' })).toBeVisible();
  });

  test('push asks the laptop and shows its answer', async () => {
    await page.goto('/app/#s-k');
    await expect(page.locator('.facts')).toHaveCount(0);
    await page.getByRole('button', { name: 'Worker details and actions' }).click();
    await expect(page.getByRole('group', { name: 'Details' })).toContainText('main → origin/main');
    await page.getByRole('button', { name: 'Worker details and actions' }).click();
    await expect(page.getByRole('menu')).toHaveCount(0);
    await expect(page.locator('.dhead .tag.branch')).toHaveCount(0);
    const push = page.getByRole('button', { name: 'Push 2 commits' });
    await expect(push).toHaveText('2');
    // The icon and count are centred in the button, not pushed to one side.
    const [button, content] = await push.evaluate((b) => {
      const r = b.getBoundingClientRect();
      const parts = [...b.children].map((c) => c.getBoundingClientRect());
      const left = Math.min(...parts.map((x) => x.left));
      const right = Math.max(...parts.map((x) => x.right));
      return [r.left + r.width / 2, (left + right) / 2];
    });
    expect(Math.abs(button - content)).toBeLessThanOrEqual(1);
    await push.click();
    await expect(page.locator('.pushcard .outcome')).toHaveText('Waiting for the laptop…');
    const [cmd] = await list(page, 'commands');
    expect(cmd.fields.type.stringValue).toBe('push');
    expect(JSON.parse(cmd.fields.payload.stringValue)).toMatchObject({ type: 'push', session: 'k' });
    expect(cmd.fields.assertion).toBeUndefined();
    await put(page, `commands/${cmd.name.split('/').pop()}`, { ...plain(cmd.fields), status: 'done' });
    await expect(page.locator('.pushcard .outcome')).toHaveText('Pushed');

    // A failure stays beside the button until it is dismissed.
    await page.getByRole('button', { name: 'Push 2' }).click();
    await expect(page.locator('.pushcard .outcome')).toHaveText('Waiting for the laptop…');
    const again = (await list(page, 'commands')).find((c) => c.fields.status.stringValue === 'pending')!;
    await put(page, `commands/${again.name.split('/').pop()}`, { ...plain(again.fields), status: 'failed', error: 'rejected (fetch first)' });
    const failure = page.locator('.pushcard .outcome');
    await expect(failure).toHaveText('Push failed: rejected (fetch first)');
    await expect(failure).toHaveAttribute('data-tone', 'bad');
    await page.waitForTimeout(3500);
    await expect(failure).toBeVisible();
    await failure.getByRole('button', { name: 'Dismiss' }).click();
    await expect(failure).toHaveCount(0);
    for (const c of await list(page, 'commands')) await page.request.delete(`${FIRESTORE}/${c.name.split('/documents/')[1]}`, { headers: admin });
  });

  test('a wide window lists the workers beside the shown worker and its project', async () => {
    const viewport = page.viewportSize()!;
    await put(page, 'tasks/wide', { project: 'knip', text: 'Wide queued', status: 'queued', created_at: new Date() });
    await put(page, 'ideas/wide', { project: 'knip', task: 'run', lens: 'reuse', title: 'Wide idea', why: '', prompt: 'Do the wide idea', status: 'open', created_at: new Date() });
    await page.setViewportSize({ width: 1440, height: 900 });
    await page.goto('/app/#s-k');
    const rail = page.getByRole('complementary', { name: 'Workers' });
    const side = page.getByRole('complementary', { name: 'Project' });
    await expect(rail.locator('a.card[aria-current="page"]')).toContainText('knip');
    await expect(side.getByRole('heading', { name: 'Unpushed commits · 2' })).toBeVisible();
    await expect(page.locator('.facts')).toHaveCount(0);
    await expect(page.locator('footer.foot')).toHaveCount(0);
    await expect(page.locator('#hstat > #rev')).toHaveCount(0);
    await page.locator('#usage').click();
    const widePop = page.getByRole('dialog', { name: 'Status and usage' });
    await expect(widePop.locator('#rev')).toBeVisible();
    const revBox = await widePop.locator('#rev').evaluate((rev) => {
      const before = rev.getBoundingClientRect();
      rev.classList.add('busy');
      const after = rev.getBoundingClientRect();
      const line = getComputedStyle(rev, '::after').animationName;
      rev.classList.remove('busy');
      return { dx: Math.abs(after.left - before.left), dw: Math.abs(after.width - before.width), line };
    });
    expect(revBox.dx).toBe(0);
    expect(revBox.dw).toBe(0);
    expect(revBox.line).toBe('hairline');
    await page.keyboard.press('Escape');
    await expect(page.locator('#app .pushcard')).toHaveCount(0);
    await expect(side.locator('.task:not(.idea) .ttext')).toHaveText(['Wide queued']);
    await expect(side.locator('.task.idea .ititle')).toHaveText(['Wide idea']);
    await expect(side.getByRole('button', { name: 'Done' })).toHaveAttribute('aria-expanded', 'false');
    await side.getByRole('button', { name: 'Done' }).click();
    await expect(side.locator('.task.row.done')).toContainText(['Detect unused exports']);

    // A wider screen widens the panes instead of leaving empty margins.
    await page.setViewportSize({ width: 2000, height: 1100 });
    const widths = await page.evaluate(() => ['rail', 'app', 'side'].map((id) => document.getElementById(id)!.getBoundingClientRect().width));
    expect(widths[0]).toBeGreaterThan(300);
    expect(widths[1]).toBeGreaterThan(900);
    expect(widths[2]).toBeGreaterThan(500);
    await page.setViewportSize({ width: 1440, height: 900 });

    await rail.locator('a.card', { hasText: 'hamta' }).click();
    await expect(page).toHaveURL(/#s-h$/);
    await expect(rail.locator('a.card[aria-current="page"]')).toContainText('hamta');

    // The inbox is the workers page itself, not a sheet over it.
    await page.locator('.hpage').getByRole('button', { name: /^Inbox/ }).click();
    const inbox = page.getByRole('region', { name: 'Inbox' });
    await expect(inbox).toBeVisible();
    await expect(side).toBeHidden();
    await inbox.getByRole('button', { name: /^All/ }).click();
    await expect(inbox.locator('.task:not(.idea) .ttext')).toContainText(['Wide queued']);
    await expect(page.getByRole('dialog')).toHaveCount(0);
    await page.goto('/app/#inbox');
    await expect(inbox).toBeVisible();
    await expect(page.getByRole('dialog')).toHaveCount(0);

    // Narrowing the window brings back the phone's single column.
    await page.setViewportSize(viewport);
    await expect(rail).toBeHidden();
    await expect(page.getByRole('heading', { name: 'Needs you' })).toBeVisible();
    await page.request.delete(`${FIRESTORE}/tasks/wide`, { headers: admin });
    await page.request.delete(`${FIRESTORE}/ideas/wide`, { headers: admin });
    for (const d of await list(page, 'seen')) await page.request.delete(`${FIRESTORE}/${d.name.split('/documents/')[1]}`, { headers: admin });
  });

  // Headless Chromium refuses notification permission, so the registration's
  // notifications are stubbed: one per tag, each recording its own close.
  test("opening a worker dismisses its notifications and no one else's", async () => {
    await page.goto('/');
    await expect(page.locator('.card', { hasText: 'knip' })).toBeVisible();
    await page.evaluate(() => {
      const open = new Set(['k', 'h']);
      (window as any).open_notes = open;
      ServiceWorkerRegistration.prototype.getNotifications = async (filter?: { tag?: string }) =>
        [...open].filter((t) => !filter?.tag || t === filter.tag).map((tag) => ({ tag, close: () => open.delete(tag) }) as any);
    });

    await page.evaluate(() => { location.hash = '#s-k'; });
    await expect(page.locator('.reply.sent')).toHaveText('Detect unused exports');
    await expect.poll(() => page.evaluate(() => [...(window as any).open_notes])).toEqual(['h']);
  });

  test('opening a worker tells the laptop, so other devices close its notifications', async () => {
    await page.goto('/app/#s-k');
    await expect(page.locator('.reply.sent')).toHaveText('Detect unused exports');
    await expect.poll(async () => (await list(page, 'seen')).map((d) => [d.name.split('/').pop(), Boolean(d.fields.seen_at)])).toEqual([['k', true]]);
  });

  test('a dismissal closes its worker\'s notification without showing one', async () => {
    await page.goto('/');
    await page.waitForFunction(() => navigator.serviceWorker.controller);
    const [worker] = page.context().serviceWorkers();
    const got = await worker.evaluate(async () => {
      const reg = (self as any).registration;
      const open = new Set(['k', 'h']);
      const shown: string[] = [];
      reg.showNotification = async (_: string, o: any) => { open.add(o.tag); shown.push(`${o.tag}${o.silent ? ' silently' : ''}`); };
      reg.getNotifications = async ({ tag }: { tag: string }) => (open.has(tag) ? [{ close: () => open.delete(tag) }] : []);
      await (self as any).notify({ session: 'k', dismiss: true });
      await (self as any).notify({ session: 'z', dismiss: true });
      return { open: [...open], shown };
    });
    expect(got).toEqual({ open: ['h'], shown: [] });
  });

  test("a push for the worker on screen is shown silently and closed, others with sound", async () => {
    await page.goto('/');
    await page.waitForFunction(() => navigator.serviceWorker.controller);
    await page.evaluate(() => { location.hash = '#s-k'; });
    await expect(page.locator('.reply.sent')).toHaveText('Detect unused exports');
    const [worker] = page.context().serviceWorkers();
    const shown = await worker.evaluate(async () => {
      const reg = (self as any).registration;
      const out: Record<string, { silent: boolean; renotify: boolean; closed: boolean }> = {};
      reg.showNotification = async (_: string, o: any) => { out[o.tag] = { silent: o.silent, renotify: o.renotify, closed: false }; };
      reg.getNotifications = async ({ tag }: { tag: string }) => [{ close: () => { out[tag].closed = true; } }];
      for (const session of ['k', 'h']) await (self as any).notify({ title: 't', body: '', url: `/app/#s-${session}`, session });
      return out;
    });
    expect(shown).toEqual({
      k: { silent: true, renotify: false, closed: true },
      h: { silent: false, renotify: true, closed: false },
    });
  });

  test("on Android a push for the worker on screen shows nothing", async () => {
    await page.goto('/');
    await page.waitForFunction(() => navigator.serviceWorker.controller);
    await page.evaluate(() => { location.hash = '#s-k'; });
    await expect(page.locator('.reply.sent')).toHaveText('Detect unused exports');
    const [worker] = page.context().serviceWorkers();
    const shown = await worker.evaluate(async () => {
      const reg = (self as any).registration;
      const out: string[] = [];
      reg.showNotification = async (_: string, o: any) => { out.push(o.tag); };
      reg.getNotifications = async () => [];
      // @ts-ignore the worker's top-level binding
      closeLeavesNote = true;
      try {
        for (const session of ['k', 'h']) await (self as any).notify({ title: 't', body: '', url: `/app/#s-${session}`, session });
      } finally {
        // @ts-ignore
        closeLeavesNote = false;
      }
      return out;
    });
    expect(shown).toEqual(['h']);
  });

  test("a notification click shows its worker in the open window and is logged", async () => {
    await page.goto('/');
    await page.waitForFunction(() => navigator.serviceWorker.controller);
    await expect(page.locator('.card', { hasText: 'knip' })).toBeVisible();
    const [worker] = page.context().serviceWorkers();
    await worker.evaluate(() => (self as any).open('/app/#s-k', 'k'));
    await expect(page).toHaveURL(/#s-k$/);
    await expect(page.locator('.reply.sent')).toHaveText('Detect unused exports');

    await page.evaluate(() => { location.hash = '#log'; });
    const click = page.locator('.notelog li', { hasText: '"event":"click"' });
    await expect(click).toContainText('"answered":true');
    await expect(page.locator('.notelog li', { hasText: '"event":"opened"' })).toContainText('#s-k');
  });

  test('app service worker is scoped to /app/ and migrates a legacy root push subscription', async () => {
    await page.goto('/app/');
    await page.waitForFunction(() => navigator.serviceWorker.controller);
    // Wait for page's own checkPush to finish before seeding the legacy root worker.
    await expect(page.getByRole('button', { name: 'Turn on notifications' })).toBeVisible();
    const scope = await page.evaluate(async () => (await navigator.serviceWorker.ready).scope);
    expect(new URL(scope).pathname).toBe('/app/');

    // Seed a legacy root / worker and its Firestore subscription, stubbing
    // PushManager since headless Chromium has no push service.
    const oldEndpoint = 'https://push.example/legacy-root';
    const newEndpoint = 'https://push.example/scoped-app';
    const subId = (endpoint: string) => createHash('sha256').update(endpoint).digest('base64url');
    const oldId = subId(oldEndpoint);
    const newId = subId(newEndpoint);
    const vapidKey = Buffer.alloc(65, 7).toString('base64url');
    await put(page, 'laptop/push', { vapid_public_key: vapidKey });
    await put(page, `subscriptions/${oldId}`, { endpoint: oldEndpoint, p256dh: 'old-p256dh', auth: 'old-auth', created_at: new Date() });

    await page.evaluate(async () => {
      const reg = await navigator.serviceWorker.register('/sw.js', { scope: '/' });
      const sw = reg.installing || reg.waiting;
      if (!reg.active && sw) {
        await new Promise<void>((resolve) => {
          const done = () => { if (reg.active || sw.state === 'activated') { sw.removeEventListener('statechange', done); resolve(); } };
          sw.addEventListener('statechange', done);
          done();
        });
      }
    });

    const migrated = await page.context().newPage();
    try {
      await migrated.addInitScript(({ oldEndpoint, newEndpoint }) => {
        Object.defineProperty(Notification, 'permission', { configurable: true, get: () => 'granted' });
        const subs = new Map<string, any>([
          [new URL('/', location.href).href, {
            endpoint: oldEndpoint,
            options: { applicationServerKey: null },
            toJSON: () => ({ endpoint: oldEndpoint, keys: { p256dh: 'old-p256dh', auth: 'old-auth' } }),
            unsubscribe: async () => { (window as any).unsubscribed = true; subs.delete(new URL('/', location.href).href); return true; },
          }],
        ]);
        Object.defineProperty(ServiceWorkerRegistration.prototype, 'pushManager', {
          configurable: true,
          get() {
            const scope = this.scope;
            return {
              getSubscription: async () => subs.get(scope) ?? null,
              subscribe: async ({ applicationServerKey }: { applicationServerKey: ArrayBuffer | Uint8Array }) => {
                const sub = {
                  endpoint: newEndpoint,
                  options: { applicationServerKey },
                  toJSON: () => ({ endpoint: newEndpoint, keys: { p256dh: 'new-p256dh', auth: 'new-auth' } }),
                  unsubscribe: async () => { subs.delete(scope); return true; },
                };
                subs.set(scope, sub);
                return sub;
              },
            };
          },
        });
      }, { oldEndpoint, newEndpoint });

      await migrated.goto('/app/');
      await expect(migrated.locator('.card', { hasText: 'knip' })).toBeVisible();
      await expect.poll(async () => (await list(migrated, 'subscriptions')).map((d) => d.name.split('/').pop())).toEqual([newId]);
      expect(await migrated.evaluate(() => (window as any).unsubscribed)).toBe(true);
      await expect.poll(async () =>
        migrated.evaluate(async () => (await navigator.serviceWorker.getRegistrations()).map((r) => new URL(r.scope).pathname)),
      ).toEqual(['/app/']);
    } finally {
      await migrated.close();
      await page.request.delete(`${FIRESTORE}/subscriptions/${oldId}`, { headers: admin });
      await page.request.delete(`${FIRESTORE}/subscriptions/${newId}`, { headers: admin });
      await page.request.delete(`${FIRESTORE}/laptop/push`, { headers: admin });
    }
  });

  // A phone that freezes the app leaves its Firestore connection dead without
  // an offline event, and the SDK's next retry can be a minute away. Held
  // requests stand in for that dead connection.
  test('coming back to the app reconnects at once', async () => {
    await page.goto('/app/#s-k');
    await expect(page.locator('.reply.sent')).toHaveText('Detect unused exports');
    let frozen = true;
    await page.context().route(/:8181/, (route) => (frozen ? undefined : route.continue()));
    await page.context().setOffline(true);
    await page.context().setOffline(false);
    await put(page, 'sessions/k', { id: 'k', title: 'knip', path: '/c/knip', aoe_status: 'running', state: 'working', updated_at: new Date(),
      prompt: { text: 'Now add --json', at: new Date() }, message: { text: 'Halfway there', at: new Date() } });
    await page.waitForTimeout(3000);
    await expect(page.locator('.reply.sent')).toHaveText('Detect unused exports');

    frozen = false;
    await page.evaluate(() => document.dispatchEvent(new Event('visibilitychange')));
    await expect(page.locator('.reply.sent')).toHaveText('Now add --json', { timeout: 3000 });
    await expect(page.locator('.reply').last()).toHaveText('Halfway there');
    await page.context().unrouteAll({ behavior: 'ignoreErrors' });

    await put(page, 'sessions/k', { id: 'k', title: 'knip', path: '/c/knip', aoe_status: 'running', state: 'working', updated_at: new Date(),
      prompt: { text: 'And --yaml', at: new Date() }, message: { text: 'Halfway there', at: new Date(Date.now() - 60000) } });
    await expect(page.locator('.reply.sent')).toHaveText('And --yaml');
    await expect(page.locator('.reply.pending')).toHaveText('Working…');
  });

  test('a stopped worker can be started and a running one restarted, each signed from the menu on a narrow header', async () => {
    await page.setViewportSize({ width: 390, height: page.viewportSize()!.height });
    await put(page, 'sessions/z', { id: 'z', title: 'zzz', path: '/c/zzz', aoe_status: 'stopped', state: 'idle', updated_at: new Date() });
    await page.goto('/app/#s-z');
    await passkeyOn(page);
    const actions = page.getByRole('button', { name: 'Worker details and actions' });
    await actions.click();
    await expect(page.getByRole('menuitem', { name: 'Restart worker' })).toHaveCount(0);
    await expect(page.getByRole('menuitem', { name: 'Stop worker' })).toHaveCount(0);
    await page.getByRole('menuitem', { name: 'Start worker', exact: true }).click();
    await expect(page.getByRole('menu')).toHaveCount(0);
    await expect(page.locator('.dhead .outcome')).toHaveText('Waiting for the laptop…');
    const start = (await list(page, 'commands')).find((c) => c.fields.type.stringValue === 'start')!;
    expect(JSON.parse(start.fields.payload.stringValue)).toMatchObject({ type: 'start', session: 'z' });
    expect(start.fields.grant).toBeDefined();
    await put(page, `commands/${start.name.split('/').pop()}`, { ...plain(start.fields), status: 'done' });
    await expect(page.locator('.dhead .outcome')).toHaveText('Started');
    await put(page, 'sessions/z', { id: 'z', title: 'zzz', path: '/c/zzz', aoe_status: 'idle', state: 'idle', updated_at: new Date() });
    await actions.click();
    await expect(page.getByRole('menuitem', { name: 'Stop worker' })).toBeVisible();
    await expect(page.getByRole('menuitem', { name: 'Start worker', exact: true })).toHaveCount(0);
    await page.locator('.detail h2').click();
    await expect(page.getByRole('menu')).toHaveCount(0);
    await actions.click();
    await page.getByRole('menuitem', { name: 'Restart worker' }).click();
    await expect(page.locator('.dhead .outcome')).toHaveText('Waiting for the laptop…');
    const restart = (await list(page, 'commands')).find((c) => c.fields.type.stringValue === 'restart')!;
    expect(JSON.parse(restart.fields.payload.stringValue)).toMatchObject({ type: 'restart', session: 'z' });
    await put(page, `commands/${restart.name.split('/').pop()}`, { ...plain(restart.fields), status: 'done' });
    await expect(page.locator('.dhead .outcome')).toHaveText('Restarted');
    await page.request.delete(`${FIRESTORE}/sessions/z`, { headers: admin });
    await page.setViewportSize({ width: 1024, height: page.viewportSize()!.height });
  });

  test('a worker names its model, switches it, and moves to another tool from the sheet, signed', async () => {
    await put(page, 'sessions/m', { id: 'm', title: 'mdl', path: '/c/mdl', aoe_status: 'idle', state: 'idle', updated_at: new Date(),
      model: 'claude-opus-5-5', cleared: true });
    await page.goto('/app/#s-m');
    await passkeyOn(page);
    const chip = page.getByRole('button', { name: 'Model: Opus 5.5. Change model' });
    await expect(chip).toBeVisible();
    // Even without other tags, the model chip keeps its row height, does not
    // collide with the title, and lines its dot up with the title's left edge.
    const layout = await page.evaluate(() => {
      const h2 = document.querySelector('.dtitle h2')!.getBoundingClientRect();
      const tags = document.querySelector('.dtitle .tags')!.getBoundingClientRect();
      const btn = document.querySelector('.modelchip')!.getBoundingClientRect();
      const dot = document.querySelector('.modelchip .mdot')!.getBoundingClientRect();
      return { h2Left: h2.left, h2Bottom: h2.bottom, tagsHeight: tags.height, btnHeight: btn.height, dotLeft: dot.left, dotTop: dot.top };
    });
    expect(layout.tagsHeight).toBeGreaterThanOrEqual(18);
    expect(layout.btnHeight).toBeGreaterThanOrEqual(40);
    expect(layout.dotTop).toBeGreaterThanOrEqual(layout.h2Bottom);
    expect(Math.abs(layout.dotLeft - layout.h2Left)).toBeLessThanOrEqual(1);

    await chip.click();
    const sheet = page.getByRole('dialog', { name: 'Model for mdl' });
    // Already-cleared worker hides the mode toggle and switches clean.
    await expect(sheet.getByRole('group', { name: 'Conversation mode' })).toHaveCount(0);
    await expect(sheet.locator('.modenote.clean')).toContainText('already empty');
    await expect(sheet.getByRole('button', { name: /^Opus 5.5,/ })).toHaveAttribute('aria-pressed', 'true');
    await expect(sheet.getByRole('button', { name: 'Fable, uses 5 of 5 of the quota per task' })).toHaveAttribute('aria-pressed', 'false');
    await expect(sheet.getByRole('group', { name: 'Claude Code' }).locator('.mquota .meter')).toHaveCount(2);

    await sheet.getByRole('button', { name: /^Sonnet,/ }).click();
    await expect(sheet).toBeHidden();
    await expect(page.getByRole('button', { name: 'Model: Sonnet. Change model' })).toBeVisible();
    await expect.poll(async () => (await list(page, 'commands')).some((c) => c.fields.type.stringValue === 'model')).toBe(true);
    const sw = (await list(page, 'commands')).find((c) => c.fields.type.stringValue === 'model')!;
    expect(JSON.parse(sw.fields.payload.stringValue)).toMatchObject({ type: 'model', session: 'm', text: 'sonnet', clear: true });
    expect(sw.fields.grant).toBeDefined();
    await put(page, `commands/${sw.name.split('/').pop()}`, { ...plain(sw.fields), status: 'done' });
    await expect(page.locator('.dhead .outcome')).toHaveText('Switched to Sonnet');
    await put(page, 'sessions/m', { id: 'm', title: 'mdl', path: '/c/mdl', aoe_status: 'idle', state: 'idle', updated_at: new Date(),
      model: 'claude-sonnet-5-5', cleared: false, message: { text: 'Done again.', at: new Date(), model: 'claude-sonnet-5-5' } });
    await expect(page.getByRole('button', { name: 'Model: Sonnet 5.5. Change model' })).toBeVisible();

    await put(page, 'laptop/models', { antigravity: [
      { id: 'gemini-4-neon-high', name: 'Gemini 4 Neon (High)' }, { id: 'gemini-4-neon-low', name: 'Gemini 4 Neon (Low)' },
      { id: 'gemini-4-carbon-high', name: 'Gemini 4 Carbon (High)' }, { id: 'claude-opus-5-5-high', name: 'Claude Opus 5.5 (High)' },
      { id: 'gemini-pro-orchestrator', name: 'Orchestrator (Carbon)' },
    ] });
    // Free worker with a conversation defaults to Start fresh; toggling to
    // Bring context omits clear on the signed command.
    await page.getByRole('button', { name: 'Model: Sonnet 5.5. Change model' }).click();
    const mode = sheet.getByRole('group', { name: 'Conversation mode' });
    await expect(mode.getByRole('button', { name: 'Start fresh' })).toHaveAttribute('aria-pressed', 'true');
    await expect(mode.getByRole('button', { name: 'Bring context' })).toHaveAttribute('aria-pressed', 'false');
    await mode.getByRole('button', { name: 'Bring context' }).click();
    await expect(mode.getByRole('button', { name: 'Bring context' })).toHaveAttribute('aria-pressed', 'true');
    await expect(sheet.getByRole('group', { name: 'Antigravity Gemini' }).locator('.mrow')).toHaveText(['4 Neon', '4 Carbon']);
    await sheet.getByRole('group', { name: 'Antigravity Gemini' }).getByRole('button', { name: 'More · 1' }).click();
    await expect(sheet.getByRole('group', { name: 'Antigravity Gemini' }).locator('.mrow')).toHaveText(['4 Neon', '4 Carbon', 'Orchestrator (Carbon)']);
    await expect(sheet.getByRole('group', { name: 'Claude Code' }).locator('img.logo.cc')).toHaveAttribute('src', '/static/logos/claude.svg');
    await expect(sheet.getByRole('group', { name: 'Antigravity Claude' }).getByRole('button', { name: /^Opus|Claude Opus 5.5 in Antigravity/ })).toBeVisible();
    await sheet.getByRole('button', { name: 'Gemini 4 Neon in Antigravity, uses 4 of 5 of the quota per task' }).click();
    await expect.poll(async () => (await list(page, 'commands')).filter((c) => c.fields.type.stringValue === 'model').length).toBe(2);
    const move = (await list(page, 'commands')).filter((c) => c.fields.type.stringValue === 'model')
      .find((c) => JSON.parse(c.fields.payload.stringValue).text === 'gemini-4-neon-high')!;
    expect(JSON.parse(move.fields.payload.stringValue).clear).toBeUndefined();
    await put(page, `commands/${move.name.split('/').pop()}`, { ...plain(move.fields), status: 'done' });
    await page.request.delete(`${FIRESTORE}/sessions/m`, { headers: admin });
    // Before the moved Antigravity worker replies, its model id still names it;
    // while working, switching is disabled in the sheet.
    await put(page, 'sessions/m2', { id: 'm2', title: 'mdl', path: '/c/mdl', aoe_status: 'running', state: 'working', tool: 'antigravity',
      model: 'gemini-4-neon-high', updated_at: new Date() });
    await expect(page).toHaveURL(/#s-m2$/);
    await expect(page.getByRole('button', { name: 'Model: Gemini 4 Neon. Change model' })).toBeVisible();
    await page.getByRole('button', { name: 'Model: Gemini 4 Neon. Change model' }).click();
    await expect(sheet.getByRole('button', { name: /^Gemini 4 Neon in Antigravity/ })).toHaveAttribute('aria-pressed', 'true');
    await expect(sheet.getByRole('button', { name: /^Gemini 4 Neon in Antigravity/ })).toBeDisabled();
    await expect(sheet.locator('.modenote.run')).toContainText('Worker is working');
    await page.keyboard.press('Escape');
    await expect(sheet).toBeHidden();

    // A dirty worker defaults to Bring context and allows cross-tool moves.
    await put(page, 'sessions/m2', { id: 'm2', title: 'mdl', path: '/c/mdl', aoe_status: 'idle', state: 'dirty', tool: 'antigravity',
      model: 'gemini-4-neon-high', cleared: false, updated_at: new Date() });
    await page.getByRole('button', { name: 'Model: Gemini 4 Neon. Change model' }).click();
    await expect(mode.getByRole('button', { name: 'Bring context' })).toHaveAttribute('aria-pressed', 'true');
    await expect(sheet.getByRole('button', { name: /^Opus,/ })).toBeEnabled();
    await mode.getByRole('button', { name: 'Start fresh' }).click();
    await expect(sheet.locator('.modenote.warn')).toContainText('Uncommitted files stay on disk');
    await page.keyboard.press('Escape');
    await page.request.delete(`${FIRESTORE}/sessions/m2`, { headers: admin });
    await page.request.delete(`${FIRESTORE}/laptop/models`, { headers: admin });
  });

  test('a signed-out Antigravity is signed in from the model sheet with the code Google shows, signed', async () => {
    await put(page, 'sessions/m', { id: 'm', title: 'mdl', path: '/c/mdl', aoe_status: 'idle', state: 'idle', updated_at: new Date(),
      model: 'claude-opus-5-5', cleared: true });
    await put(page, 'laptop/models', { antigravity: [] });
    await page.goto('/app/#s-m');
    await passkeyOn(page);
    await page.getByRole('button', { name: 'Model: Opus 5.5. Change model' }).click();
    const box = page.getByRole('dialog', { name: 'Model for mdl' }).getByRole('group', { name: 'Antigravity sign-in' });
    await box.getByRole('button', { name: 'Sign in to Antigravity' }).click();
    await expect.poll(async () => (await list(page, 'commands')).some((c) => c.fields.type.stringValue === 'signin')).toBe(true);
    const start = (await list(page, 'commands')).find((c) => c.fields.type.stringValue === 'signin')!;
    expect(JSON.parse(start.fields.payload.stringValue).text).toBeUndefined();
    expect(start.fields.grant).toBeDefined();
    await put(page, 'laptop/models', { antigravity: [], sign_in: 'https://accounts.google.com/o/oauth2/auth?state=s' });
    await put(page, `commands/${start.name.split('/').pop()}`, { ...plain(start.fields), status: 'done' });
    await expect(box.getByRole('link', { name: 'Open Google sign-in' })).toHaveAttribute('href', 'https://accounts.google.com/o/oauth2/auth?state=s');
    await page.context().grantPermissions(['clipboard-read', 'clipboard-write']);
    await page.evaluate(() => navigator.clipboard.writeText('https://antigravity.google/oauth-callback'));
    await box.getByRole('button', { name: 'Paste & sign in' }).click();
    await expect(box.locator('.outcome')).toContainText("That isn't a Google sign-in code");
    await expect(box.getByRole('textbox', { name: 'Sign-in code' })).toBeVisible();
    await page.evaluate(() => navigator.clipboard.writeText(' 4/0AbcDefGhi \n'));
    await box.getByRole('button', { name: 'Paste & sign in' }).click();
    await expect.poll(async () => (await list(page, 'commands')).filter((c) => c.fields.type.stringValue === 'signin').length).toBe(2);
    const finish = (await list(page, 'commands')).filter((c) => c.fields.type.stringValue === 'signin')
      .find((c) => JSON.parse(c.fields.payload.stringValue).text)!;
    expect(JSON.parse(finish.fields.payload.stringValue).text).toBe('4/0AbcDefGhi');
    await put(page, 'laptop/models', { antigravity: [], sign_in_menu: { prompt: 'Choose a plan:', choices: ['Free', 'Google AI Pro'], selected: 0 } });
    await put(page, `commands/${finish.name.split('/').pop()}`, { ...plain(finish.fields), status: 'done' });
    await expect(box.locator('.modenote')).toHaveText('Choose a plan:');
    await box.getByRole('button', { name: 'Google AI Pro' }).click();
    await expect.poll(async () => (await list(page, 'commands')).filter((c) => c.fields.type.stringValue === 'signin').length).toBe(3);
    const pick = (await list(page, 'commands')).filter((c) => c.fields.type.stringValue === 'signin')
      .find((c) => JSON.parse(c.fields.payload.stringValue).choice)!;
    expect(JSON.parse(pick.fields.payload.stringValue).choice).toBe(2);
    await put(page, 'laptop/models', { antigravity: [{ id: 'gemini-4-neon-high', name: 'Gemini 4 Neon (High)' }] });
    await put(page, `commands/${pick.name.split('/').pop()}`, { ...plain(pick.fields), status: 'done' });
    await expect(box).toBeHidden();
    await expect(page.getByRole('button', { name: /^Gemini 4 Neon in Antigravity/ })).toBeVisible();
    await page.keyboard.press('Escape');
    await page.request.delete(`${FIRESTORE}/sessions/m`, { headers: admin });
    await page.request.delete(`${FIRESTORE}/laptop/models`, { headers: admin });
  });

  test("a tap on a model pool's header updates that tool's CLI, signed, and reports the new version", async () => {
    await put(page, 'sessions/m', { id: 'm', title: 'mdl', path: '/c/mdl', aoe_status: 'idle', state: 'idle', updated_at: new Date(),
      model: 'claude-opus-5-5', cleared: true });
    await put(page, 'laptop/models', { antigravity: [{ id: 'gemini-4-neon-high', name: 'Gemini 4 Neon (High)' }],
      versions: { claude: '2.1.357', antigravity: '1.6.3' } });
    await page.goto('/app/#s-m');
    await passkeyOn(page);
    await page.getByRole('button', { name: 'Model: Opus 5.5. Change model' }).click();
    const sheet = page.getByRole('dialog', { name: 'Model for mdl' });
    const head = sheet.getByRole('button', { name: 'Update Claude Code, installed 2.1.357' });
    await expect(head).toContainText('2.1.357');
    await expect(sheet.getByRole('button', { name: 'Update Antigravity, installed 1.6.3' })).toHaveCount(1);
    await head.click();
    await expect(sheet.getByRole('button', { name: /^Update Claude Code/ })).toHaveAttribute('aria-busy', 'true');
    await expect.poll(async () => (await list(page, 'commands')).some((c) => c.fields.type.stringValue === 'update')).toBe(true);
    const cmd = (await list(page, 'commands')).find((c) => c.fields.type.stringValue === 'update')!;
    expect(JSON.parse(cmd.fields.payload.stringValue).text).toBe('claude');
    expect(cmd.fields.grant).toBeDefined();
    await put(page, 'laptop/models', { antigravity: [{ id: 'gemini-4-neon-high', name: 'Gemini 4 Neon (High)' }],
      versions: { claude: '2.1.360', antigravity: '1.6.3' } });
    await put(page, `commands/${cmd.name.split('/').pop()}`, { ...plain(cmd.fields), status: 'done' });
    await expect(sheet.locator('.outcome')).toContainText('Updated to 2.1.360');
    await expect(sheet.getByRole('button', { name: 'Update Claude Code, installed 2.1.360' })).not.toHaveAttribute('aria-busy', 'true');
    await page.keyboard.press('Escape');
    await page.request.delete(`${FIRESTORE}/commands/${cmd.name.split('/').pop()}`, { headers: admin });
    await page.request.delete(`${FIRESTORE}/sessions/m`, { headers: admin });
    await page.request.delete(`${FIRESTORE}/laptop/models`, { headers: admin });
  });

  test('checking for updates and updating run from the status popover, and Update is signed', async () => {
    await page.goto('/');
    await page.locator('#usage').click();
    const pop = page.getByRole('dialog', { name: 'Status and usage' });
    await expect(pop.getByRole('button', { name: /^Update the laptop/ })).toBeHidden();
    await expect(pop.getByRole('button', { name: 'Check for updates' })).toHaveCount(0);
    await pop.getByRole('button', { name: /Peyk agent/ }).click();
    await expect(pop.locator('.upoutcome')).toHaveText('Waiting for the laptop…');
    const check = (await list(page, 'commands')).find((c) => c.fields.type.stringValue === 'check')!;
    expect(check.fields.assertion).toBeUndefined();
    expect(check.fields.grant).toBeUndefined();
    await put(page, 'laptop/version', { commit: 'abc1234', behind: 2 });
    await put(page, `commands/${check.name.split('/').pop()}`, { ...plain(check.fields), status: 'done' });
    await expect(pop.locator('.upoutcome')).toHaveText('2 new commits to update to');
    await expect(page.locator('#home')).toHaveClass(/\bhas-update\b/);
    await expect(pop.locator('.upcommit')).toHaveCount(0);
    await expect(pop.locator('.upmeta')).not.toContainText('abc1234');
    await expect(page.locator('#usage')).toHaveAttribute('aria-label', /at abc1234/);

    await passkeyOn(page);
    await pop.getByRole('button', { name: 'Update the laptop: 2 new commits' }).click();
    await expect(pop.locator('.upoutcome')).toHaveText('Waiting for the laptop…');
    const upd = (await list(page, 'commands')).find((c) => c.fields.type.stringValue === 'update')!;
    expect(upd.fields.grant).toBeDefined();
    await put(page, 'laptop/version', { commit: 'def5678', behind: 0 });
    await put(page, `commands/${upd.name.split('/').pop()}`, { ...plain(upd.fields), status: 'done' });
    await expect(pop.locator('.upoutcome')).toHaveText('Updated');
    await expect(pop.getByRole('button', { name: /^Update the laptop/ })).toBeHidden();
    await expect(page.locator('#home')).not.toHaveClass(/\bhas-update\b/);
    await page.keyboard.press('Escape');
  });

  test('a send that does not go out says so on its task', async () => {
    await put(page, 'laptop/status', { online: false, seen_at: new Date() });
    await put(page, 'tasks/proto', { project: 'knip', text: 'Open prototypes from a session', status: 'queued', created_at: new Date() });
    await page.goto('/app/#inbox');
    await expect(page.locator('#home')).toHaveClass(/\boff\b/);
    await expect(page.locator('#seen')).toHaveText('seen just now');
    const task = page.locator('.task', { hasText: 'Open prototypes from a session' });
    await task.getByRole('button', { name: /More actions/ }).click();
    await task.getByRole('menuitem', { name: 'Send without clearing' }).click();
    await expect(task.getByRole('status')).toHaveText('Not sent: the laptop is offline.');
    await page.request.delete(`${FIRESTORE}/tasks/proto`, { headers: admin });
    await put(page, 'laptop/status', { online: true, seen_at: new Date() });
  });

  test('a task clears its worker first unless the worker is already cleared', async () => {
    await put(page, 'tasks/ctx', { project: 'knip', text: 'Start fresh', status: 'queued', created_at: new Date() });
    await page.goto('/app/#inbox');
    await passkeyOn(page);
    const task = page.locator('.task', { hasText: 'Start fresh' });
    await expect(task.locator('.tstatus')).toHaveText('Free');
    await expect(task.locator('button.send .ico.broom')).toHaveCount(1);
    await task.getByRole('button', { name: 'Clear and send', exact: true }).click();
    await expect(task.getByRole('status')).toHaveText('Waiting for the laptop…');
    await expect(task.getByRole('button', { name: 'Clear and send', exact: true })).toHaveAttribute('aria-busy', 'true');
    const cmd = (await list(page, 'commands')).find((c) => c.fields.type.stringValue === 'dispatch')!;
    expect(JSON.parse(cmd.fields.payload.stringValue)).toMatchObject({ type: 'dispatch', project: 'knip', task: 'ctx', clear: true });
    expect(cmd.fields.assertion).toBeUndefined();
    expect(Object.keys(cmd.fields.grant.mapValue.fields).sort()).toEqual(['assertion', 'signature', 'statement']);
    expect(JSON.parse(cmd.fields.grant.mapValue.fields.statement.stringValue)).toMatchObject({ kind: 'peyk-session' });
    await put(page, `commands/${cmd.name.split('/').pop()}`, { ...plain(cmd.fields), status: 'done' });
    await expect(task.getByRole('status')).toHaveText('Sent');
    await expect(task.getByRole('button', { name: 'Clear and send', exact: true })).not.toHaveAttribute('aria-busy', 'true');
    await page.request.delete(`${FIRESTORE}/${cmd.name.split('/documents/')[1]}`, { headers: admin });

    // The approval outlives a reload, so the next send asks for no passkey.
    await page.reload();
    await page.locator('.hpage').getByRole('button', { name: /^Inbox/ }).click();
    await passkeyOn(page);
    await task.getByRole('button', { name: 'Clear and send', exact: true }).click();
    await expect(task.getByRole('status')).toHaveText('Waiting for the laptop…');
    expect(await prompts(page)).toBe(0);
    const again = (await list(page, 'commands')).find((c) => c.fields.type.stringValue === 'dispatch')!;
    expect(again.fields.grant.mapValue.fields.statement.stringValue).toBe(cmd.fields.grant.mapValue.fields.statement.stringValue);
    await page.request.delete(`${FIRESTORE}/${again.name.split('/documents/')[1]}`, { headers: admin });

    await put(page, 'sessions/k', { id: 'k', title: 'knip', path: '/c/knip', aoe_status: 'idle', state: 'idle', updated_at: new Date(), cleared: true });
    await task.getByRole('button', { name: /More actions/ }).click();
    await expect(task.getByRole('menuitem', { name: 'Edit task: Start fresh' })).toBeVisible();
    await expect(task.getByRole('menuitem', { name: 'Send without clearing' })).toHaveCount(0);
    // A tap outside the menu closes it.
    await task.locator('.ttext').click();
    await expect(task.getByRole('menu')).toHaveCount(0);
    await expect(task.locator('button.send .ico.broom')).toHaveCount(0);
    await expect(task.getByRole('button', { name: 'Send', exact: true })).toBeVisible();
    await page.request.delete(`${FIRESTORE}/tasks/ctx`, { headers: admin });
  });

  test('the inbox adds, edits and deletes tasks', async () => {
    await page.goto('/app/#inbox');
    await expect(page.getByRole('button', { name: /^Ready/ })).toHaveAttribute('aria-pressed', 'true');
    await page.getByRole('dialog', { name: 'Inbox' }).getByRole('button', { name: 'New task' }).click();
    const compose = page.getByRole('dialog', { name: 'New task' });
    await compose.getByRole('button', { name: 'Project: hamta' }).click();
    const sheet = page.getByRole('dialog', { name: 'Choose a project' });
    await expect(sheet.getByRole('radio', { name: /hamta/ })).toHaveAttribute('aria-checked', 'true');
    // Keys typed one at a time land in the same input.
    const search = sheet.getByLabel('Search projects');
    await search.evaluate((el) => { (el as HTMLInputElement & { kept?: boolean }).kept = true; });
    await search.pressSequentially('kn');
    await expect(search).toHaveValue('kn');
    await expect(search).toBeFocused();
    expect(await search.evaluate((el) => (el as HTMLInputElement & { kept?: boolean }).kept)).toBe(true);
    await expect(sheet.getByRole('radio')).toHaveCount(1);
    await sheet.getByRole('radio', { name: /knip/ }).click();
    await expect(sheet).toHaveCount(0);
    await compose.getByLabel('Task description').fill('Add --json output');
    await compose.getByLabel('Task description').press('Meta+Enter');
    await expect(compose).toBeHidden();
    await expect(page.locator('#task-text')).toHaveValue('');

    const task = page.locator('.task', { hasText: 'Add --json output' });
    await expect(task.locator('.proj')).toContainText('knip');
    await expect(task.getByRole('button', { name: 'Send', exact: true })).toBeVisible();

    await task.getByRole('button', { name: /More actions/ }).click();
    await task.getByRole('menuitem', { name: /Edit task/ }).click();
    const editor = page.locator('form.composer.edit');
    await editor.getByLabel('Task text').fill('Add --json and --csv output');
    await editor.getByRole('button', { name: 'Project: knip' }).click();
    await page.getByRole('dialog', { name: 'Choose a project' }).getByRole('radio', { name: /hamta/ }).click();
    await expect(editor.getByRole('button', { name: 'Project: hamta' })).toBeVisible();
    await expect(editor.getByLabel('Task text')).toHaveValue('Add --json and --csv output');
    await editor.getByLabel('Task text').press('Control+Enter');
    const edited = page.locator('.task', { hasText: 'Add --json and --csv output' });
    await expect(edited.locator('.proj')).toContainText('hamta');
    await expect(edited.getByText('needs input')).toBeVisible();
    await expect(page.getByRole('button', { name: /^All/ })).toHaveAttribute('aria-pressed', 'true');

    await expect(page.locator('.task.done')).toHaveCount(0);
    await page.getByRole('button', { name: 'Done', exact: true }).click();
    await expect(page.locator('.task.done', { hasText: 'Detect unused exports' })).toContainText('3f2a1c4');
    await edited.getByRole('button', { name: /More actions/ }).click();
    await edited.getByRole('menuitem', { name: /Delete task/ }).click();
    await expect(edited).toHaveCount(0);
  });

  test('the picker hides projects, finds hidden ones, and undoes a hide', async () => {
    const areh = { name: 'areh', path: '/c/areh', session_id: '', free: true, busy: '' };
    await put(page, 'projects/areh', areh);
    await page.goto('/app/#new');
    await passkeyOn(page);
    await page.getByRole('button', { name: /^Project:/ }).click();
    const sheet = page.getByRole('dialog', { name: 'Choose a project' });
    await expect(sheet.getByLabel('Search projects')).toHaveAttribute('placeholder', 'Search 3 projects');
    await sheet.getByRole('button', { name: 'Edit' }).click();
    await expect(sheet.getByRole('heading', { name: 'Hide projects' })).toBeVisible();
    await expect(sheet.getByRole('button', { name: 'Hide', exact: true })).toBeDisabled();
    await sheet.getByRole('checkbox', { name: /areh/ }).click();
    await expect(sheet.getByRole('checkbox', { name: /areh/ })).toHaveAttribute('aria-checked', 'true');
    await sheet.getByRole('button', { name: 'Hide 1' }).click();

    const sent = async (type: string) => (await list(page, 'commands')).find((c) => c.fields.type.stringValue === type);
    await expect.poll(() => sent('hide')).toBeTruthy();
    const hide = (await sent('hide'))!;
    expect(JSON.parse(hide.fields.payload.stringValue)).toMatchObject({ type: 'hide', projects: ['areh'] });
    await expect(sheet.getByRole('heading', { name: 'Send to' })).toBeVisible();
    await put(page, 'projects/areh', { ...areh, hidden: true });
    await put(page, `commands/${hide.name.split('/').pop()}`, { ...plain(hide.fields), status: 'done' });
    await expect(sheet.getByText('Hid areh.')).toBeVisible();
    await expect(sheet.getByRole('radio', { name: /areh/ })).toHaveCount(0);
    await expect(sheet.getByLabel('Search projects')).toHaveAttribute('placeholder', 'Search 2 projects');

    await expect(sheet.getByRole('button', { name: 'Show areh' })).toHaveCount(0);
    await sheet.getByRole('button', { name: /^Hidden/ }).click();
    await expect(sheet.getByRole('button', { name: 'Show areh' })).toBeVisible();
    await sheet.getByLabel('Search projects').fill('are');
    await expect(sheet.getByText('Matches · 1')).toBeVisible();
    await expect(sheet.getByRole('button', { name: 'Show areh' })).toBeVisible();

    await sheet.getByRole('button', { name: 'Undo' }).click();
    await expect.poll(() => sent('show')).toBeTruthy();
    const show = (await sent('show'))!;
    expect(JSON.parse(show.fields.payload.stringValue)).toMatchObject({ type: 'show', projects: ['areh'] });
    await put(page, 'projects/areh', areh);
    await expect(sheet.getByRole('radio', { name: /areh/ })).toBeVisible();
    await sheet.getByRole('button', { name: 'Cancel' }).click();
    await expect(sheet).toHaveCount(0);

    for (const c of [hide, show]) await page.request.delete(`${FIRESTORE}/${c.name.split('/documents/')[1]}`, { headers: admin });
    await page.request.delete(`${FIRESTORE}/projects/areh`, { headers: admin });
  });

  test('a long press on Add task sends the task when its worker is free', async () => {
    await page.goto('/app/#new');
    await passkeyOn(page);
    const compose = page.getByRole('dialog', { name: 'New task' });
    // The sheet's box outlives the sheet, which leaves the accessibility tree when it closes.
    const box = page.locator('#task-text');
    const button = page.locator('form.add button[type="submit"]');
    // The button shows the send icon during a press only when the press will send.
    const press = async (sends: boolean) => {
      await button.hover();
      await page.mouse.down();
      await page.waitForTimeout(300);
      await expect(button.locator('.ico.held')).toBeVisible({ visible: sends });
      await expect(button.locator('.ico.addtask')).toBeVisible({ visible: !sends });
      await page.waitForTimeout(400);
      await page.mouse.up();
    };

    await compose.getByRole('button', { name: /^Project:/ }).click();
    await page.getByRole('dialog', { name: 'Choose a project' }).getByRole('radio', { name: /hamta/ }).click();
    await box.fill('Wait for hamta');
    await press(false);
    await expect(compose).toBeHidden();
    await page.locator('.hpage').getByRole('button', { name: /^Inbox/ }).click();
    const inbox = page.getByRole('dialog', { name: 'Inbox' });
    await inbox.getByRole('button', { name: /^All/ }).click();
    const waiting = page.locator('.task', { hasText: 'Wait for hamta' });
    await expect(waiting).toContainText('Waiting · needs input');
    expect((await list(page, 'commands')).filter((c) => c.fields.type.stringValue === 'dispatch')).toHaveLength(0);
    // The page shows the task before the server has committed it.
    const stored = async () => (await list(page, 'tasks')).find((t) => t.fields.text.stringValue === 'Wait for hamta');
    await expect.poll(stored).toBeTruthy();
    await page.request.delete(`${FIRESTORE}/${(await stored())!.name.split('/documents/')[1]}`, { headers: admin });

    await inbox.getByRole('button', { name: 'New task' }).click();
    await compose.getByRole('button', { name: /^Project:/ }).click();
    await page.getByRole('dialog', { name: 'Choose a project' }).getByRole('radio', { name: /knip/ }).click();
    await box.fill('Ship it now');
    await press(true);
    await expect(compose).toBeHidden();
    await expect(box).toHaveValue('');
    const task = page.locator('.task', { hasText: 'Ship it now' });
    await expect(task.getByRole('status')).toHaveText('Waiting for the laptop…');
    const cmd = (await list(page, 'commands')).find((c) => c.fields.type.stringValue === 'dispatch')!;
    const payload = JSON.parse(cmd.fields.payload.stringValue);
    expect(payload).toMatchObject({ type: 'dispatch', project: 'knip', text: 'Ship it now', clear: false });
    await page.request.delete(`${FIRESTORE}/${cmd.name.split('/documents/')[1]}`, { headers: admin });
    await page.request.delete(`${FIRESTORE}/tasks/${payload.task}`, { headers: admin });
  });

  test('a worker with no conversation takes a task where a reply would go', async () => {
    await setCleared(page, true);
    await page.goto('/app/#s-k');
    await passkeyOn(page);
    const box = page.locator('form.composer.respond');
    await expect(box.getByRole('button', { name: 'Send reply' })).toHaveCount(0);
    await box.getByRole('button', { name: /^Prototype:/ }).click();
    await expect(box.getByRole('status').filter({ hasText: 'HTML page' })).toBeVisible();
    await box.getByLabel('Task description').fill('Start on the CSV flag');
    await box.getByRole('button', { name: 'Add to inbox and send' }).click();
    await expect(box.getByLabel('Task description')).toHaveValue('');
    await expect(box.getByRole('button', { name: /^Prototype:/ })).toHaveAccessibleName('Prototype: off');
    const dispatch = async () => (await list(page, 'commands')).find((c) => c.fields.type.stringValue === 'dispatch');
    await expect.poll(dispatch).toBeTruthy();
    const cmd = (await dispatch())!;
    const payload = JSON.parse(cmd.fields.payload.stringValue);
    expect(payload).toMatchObject({ type: 'dispatch', project: 'knip', text: 'Start on the CSV flag', clear: false, prototype: 'html' });
    expect((await get(page, `tasks/${payload.task}`)).project.stringValue).toBe('knip');
    await page.request.delete(`${FIRESTORE}/${cmd.name.split('/documents/')[1]}`, { headers: admin });
    await page.request.delete(`${FIRESTORE}/tasks/${payload.task}`, { headers: admin });

    await setCleared(page, false);
    await expect(box.getByRole('button', { name: 'Send reply' })).toBeVisible();
    await setCleared(page, true);
  });

  test('a task asks for a prototype, which its send signs and its done row opens', async () => {
    await page.goto('/app/#new');
    await passkeyOn(page);
    const compose = page.getByRole('dialog', { name: 'New task' });
    const toggle = compose.getByRole('button', { name: /^Prototype:/ });
    await expect(toggle).toHaveAttribute('aria-pressed', 'false');
    for (const name of ['HTML page', 'Design canvas', 'Claude picks the type', 'off', 'HTML page', 'Design canvas']) {
      await toggle.click();
      await expect(toggle).toHaveAccessibleName(`Prototype: ${name}`);
    }
    await expect(compose.getByRole('status').filter({ hasText: 'Design canvas' })).toBeVisible();
    await compose.getByRole('button', { name: /^Project:/ }).click();
    await page.getByRole('dialog', { name: 'Choose a project' }).getByRole('radio', { name: /knip/ }).click();
    await page.locator('#task-text').fill('Try card layouts');
    await compose.getByRole('button', { name: 'Add task' }).click();
    const stored = async () => (await list(page, 'tasks')).find((t) => t.fields.text.stringValue === 'Try card layouts');
    await expect.poll(async () => (await stored())?.fields.prototype?.stringValue).toBe('design');

    await page.goto('/app/#new');
    await expect(page.getByRole('dialog', { name: 'New task' }).getByRole('button', { name: /^Prototype:/ })).toHaveAccessibleName('Prototype: off');
    await page.goto('/app/#inbox');
    const card = page.locator('.task', { hasText: 'Try card layouts' });
    await expect(card.getByLabel('Prototype: Design canvas')).toHaveText('Design');
    await card.getByRole('button', { name: /^(Clear and send|Send)$/ }).click();
    await expect.poll(async () => (await list(page, 'commands')).find((c) => c.fields.type.stringValue === 'dispatch')).toBeTruthy();
    const cmd = (await list(page, 'commands')).find((c) => c.fields.type.stringValue === 'dispatch')!;
    expect(JSON.parse(cmd.fields.payload.stringValue)).toMatchObject({ type: 'dispatch', project: 'knip', text: 'Try card layouts', prototype: 'design' });
    await page.request.delete(`${FIRESTORE}/${cmd.name.split('/documents/')[1]}`, { headers: admin });

    // Deleting the queued task makes the inbox read its done tasks again.
    await put(page, 'tasks/proto-done', { project: 'knip', text: 'Sketch the board', status: 'done', prototype: 'html', prototype_url: 'https://claude.ai/artifact/xyz',
      created_at: new Date(Date.now() - 120_000), dispatched_at: new Date(Date.now() - 90_000), done_at: new Date(Date.now() - 60_000) });
    await page.request.delete(`${FIRESTORE}/${(await stored())!.name.split('/documents/')[1]}`, { headers: admin });
    const fold = page.getByRole('button', { name: 'Done', exact: true });
    if (await fold.getAttribute('aria-expanded') !== 'true') await fold.click();
    const row = page.locator('.task.done', { hasText: 'Sketch the board' });
    await expect(row.getByLabel('Prototype: HTML page')).toBeVisible();
    await row.getByRole('button', { name: /Sketch the board/ }).first().click();
    await expect(row.getByRole('link', { name: 'Open prototype' })).toHaveAttribute('href', 'https://claude.ai/artifact/xyz');
    await page.request.delete(`${FIRESTORE}/tasks/proto-done`, { headers: admin });
  });

  test('a task asks for ideas through lenses, and its send signs them', async () => {
    await page.goto('/app/#new');
    await passkeyOn(page);
    const compose = page.getByRole('dialog', { name: 'New task' });
    const ideate = compose.getByRole('button', { name: /^Ideate:/ });
    const proto = compose.getByRole('button', { name: /^Prototype:/ });
    const submit = compose.getByRole('button', { name: 'Add task' });
    await ideate.click();
    await expect(ideate).toHaveAccessibleName('Ideate: on');
    const lenses = compose.getByRole('group', { name: 'Lenses' });
    await expect(lenses.getByRole('button', { pressed: true })).toHaveCount(0);
    await expect(submit).toBeDisabled();
    await lenses.getByRole('button', { name: 'Reuse' }).click();
    await lenses.getByRole('button', { name: 'Security' }).click();
    await expect(submit).toBeEnabled();
    await compose.getByRole('group', { name: 'At most' }).getByRole('button', { name: '10' }).click();
    await expect(lenses.getByRole('button', { pressed: true })).toHaveText(['Reuse', 'Security']);
    await expect(page.locator('#task-text')).toHaveAttribute('placeholder', /^Focus/);

    // A task asks for a prototype or for ideas; turning one on turns the other off.
    await proto.click();
    await expect(ideate).toHaveAccessibleName('Ideate: off');
    await expect(ideate).toHaveText('');
    await expect(lenses).toHaveCount(0);
    await ideate.click();
    await expect(proto).toHaveAccessibleName('Prototype: off');
    await expect(proto).toHaveText('');
    await expect(lenses.getByRole('button', { pressed: true })).toHaveText(['Reuse', 'Security']);

    await compose.getByRole('button', { name: /^Project:/ }).click();
    await page.getByRole('dialog', { name: 'Choose a project' }).getByRole('radio', { name: /knip/ }).click();
    await submit.click();
    await expect(compose).toBeHidden();
    const stored = async () => (await list(page, 'tasks')).find((t) => t.fields.ideate);
    await expect.poll(stored).toBeTruthy();
    const task = (await stored())!;
    expect(task.fields.text.stringValue).toBe('Look across the whole repository.');
    expect(task.fields.ideate.mapValue.fields.lenses.arrayValue.values.map((v: any) => v.stringValue)).toEqual(['reuse', 'security']);
    expect(task.fields.ideate.mapValue.fields.max.integerValue).toBe('10');

    await page.goto('/app/#inbox');
    const card = page.locator('.task', { hasText: 'Look across the whole repository.' });
    await expect(card.getByLabel('Ideas: Reuse, Security')).toHaveText('Ideas');
    await card.getByRole('button', { name: /^(Clear and send|Send)$/ }).click();
    await expect.poll(async () => (await list(page, 'commands')).find((c) => c.fields.type.stringValue === 'dispatch')).toBeTruthy();
    const cmd = (await list(page, 'commands')).find((c) => c.fields.type.stringValue === 'dispatch')!;
    expect(JSON.parse(cmd.fields.payload.stringValue)).toMatchObject({ type: 'dispatch', project: 'knip', ideate: { lenses: ['reuse', 'security'], max: 10 } });
    await page.request.delete(`${FIRESTORE}/${cmd.name.split('/documents/')[1]}`, { headers: admin });
    await page.request.delete(`${FIRESTORE}/${task.name.split('/documents/')[1]}`, { headers: admin });
  });

  test('project-specific lenses sit first in a tinted tray, prune on project switch, and keep saved names on ideas', async () => {
    const knipOrig = plain(await get(page, 'projects/knip'));
    await put(page, 'projects/knip', {
      ...knipOrig,
      lenses: [{ id: 'p:invariants', name: 'Invariants' }, { id: 'p:ergonomics', name: 'Ergonomics' }],
      lens_ids: ['p:invariants', 'p:ergonomics'],
    });
    await put(page, 'ideas/proj-1', {
      project: 'knip', task: 'run', lens: 'p:invariants', lens_name: 'Invariants',
      title: 'Ticker in watcher', why: 'Breaks event-only rule', refs: ['agent.go:10'],
      prompt: 'Remove ticker', status: 'open', created_at: new Date(Date.now() - 60_000),
    });
    await put(page, 'ideas/proj-2', {
      project: 'knip', task: 'run', lens: 'p:retired', lens_name: 'Old lens',
      title: 'Removed lens idea', why: 'Still readable after removal', refs: ['app.js:1'],
      prompt: 'Keep name', status: 'open', created_at: new Date(Date.now() - 120_000),
    });

    await page.goto('/app/#new');
    await passkeyOn(page);
    const compose = page.getByRole('dialog', { name: 'New task' });
    await compose.getByRole('button', { name: /^Project:/ }).click();
    await page.getByRole('dialog', { name: 'Choose a project' }).getByRole('radio', { name: /knip/ }).click();
    await compose.getByRole('button', { name: /^Ideate:/ }).click();

    // Project lenses render in their tinted tray before built-ins, with none selected by default.
    const tray = compose.getByRole('group', { name: 'knip lenses' });
    const builtIns = compose.getByRole('group', { name: 'Lenses' });
    await expect(tray).toBeVisible();
    await expect(tray.getByRole('button')).toHaveText(['Invariants', 'Ergonomics']);
    await expect(tray.getByRole('button', { pressed: true })).toHaveCount(0);
    await expect(builtIns.getByRole('button', { pressed: true })).toHaveCount(0);
    await expect(compose.getByRole('button', { name: 'Add task' })).toBeDisabled();
    const order = await compose.locator('.ideatepanel > [role="group"]').evaluateAll((els) => els.map((e) => e.getAttribute('aria-label')));
    expect(order).toEqual(['knip lenses', 'Lenses', 'At most']);

    await compose.getByRole('group', { name: 'At most' }).getByRole('button', { name: '5' }).click();
    await tray.getByRole('button', { name: 'Invariants' }).click();
    await builtIns.getByRole('button', { name: 'Security' }).click();
    await expect(compose.getByRole('button', { name: 'Add task' })).toBeEnabled();

    // Switching to a project without bespoke lenses hides the tray and drops the foreign project lens.
    await compose.getByRole('button', { name: /^Project:/ }).click();
    await page.getByRole('dialog', { name: 'Choose a project' }).getByRole('radio', { name: /hamta/ }).click();
    await expect(compose.locator('.proj-lenses')).toHaveCount(0);
    await expect(builtIns.getByRole('button', { pressed: true })).toHaveText(['Security']);

    // Switch back to knip, pick Invariants, and submit: project lens stays first in payload and label.
    await compose.getByRole('button', { name: /^Project:/ }).click();
    await page.getByRole('dialog', { name: 'Choose a project' }).getByRole('radio', { name: /knip/ }).click();
    await tray.getByRole('button', { name: 'Invariants' }).click();
    await compose.getByRole('button', { name: 'Add task' }).click();
    await expect(compose).toBeHidden();

    const stored = async () => (await list(page, 'tasks')).find((t) => t.fields.ideate);
    await expect.poll(stored).toBeTruthy();
    const task = (await stored())!;
    expect(task.fields.ideate.mapValue.fields.lenses.arrayValue.values.map((v: any) => v.stringValue)).toEqual(['p:invariants', 'security']);

    await page.goto('/app/#inbox');
    const card = page.locator('.task', { hasText: 'Look across the whole repository.' });
    await expect(card.getByLabel('Ideas: Invariants, Security')).toHaveText('Ideas');
    await card.getByRole('button', { name: /^(Clear and send|Send)$/ }).click();
    await expect.poll(async () => (await list(page, 'commands')).find((c) => c.fields.type.stringValue === 'dispatch')).toBeTruthy();
    const cmd = (await list(page, 'commands')).find((c) => c.fields.type.stringValue === 'dispatch')!;
    expect(JSON.parse(cmd.fields.payload.stringValue)).toMatchObject({ type: 'dispatch', project: 'knip', ideate: { lenses: ['p:invariants', 'security'], max: 5 } });

    // Filed ideas from project lenses show the project-lens tag and keep saved lens_name even after removal.
    await page.goto('/app/#s-k');
    await page.locator('.hpage').getByRole('button', { name: /^Inbox/ }).click();
    const sheet = page.getByRole('dialog', { name: 'knip inbox' });
    const invIdea = sheet.locator('.task.idea', { hasText: 'Ticker in watcher' });
    await expect(invIdea.locator('.tag.ideas.proj')).toContainText('Invariants');
    const oldIdea = sheet.locator('.task.idea', { hasText: 'Removed lens idea' });
    await expect(oldIdea.locator('.tag.ideas.proj')).toContainText('Old lens');

    await page.request.delete(`${FIRESTORE}/${cmd.name.split('/documents/')[1]}`, { headers: admin });
    await page.request.delete(`${FIRESTORE}/${task.name.split('/documents/')[1]}`, { headers: admin });
    await page.request.delete(`${FIRESTORE}/ideas/proj-1`, { headers: admin });
    await page.request.delete(`${FIRESTORE}/ideas/proj-2`, { headers: admin });
    await put(page, 'projects/knip', knipOrig);
  });

  test("a project's ideas wait in its inbox to be added, sent or dismissed", async () => {
    const idea = (title: string, lens: string, prompt: string, m: number, extra: Record<string, unknown> = {}) => ({
      project: 'knip', task: 'run', lens, title, why: `Why ${title}`, refs: ['app.js:88'], prompt, status: 'open', created_at: new Date(Date.now() - m * 60_000), ...extra,
    });
    await put(page, 'ideas/run-1', idea('Three confirm patterns', 'experience', 'Unify the confirmations', 3));
    await put(page, 'ideas/run-2', idea('Two date formatters', 'reuse', 'Merge the formatters', 2, {
      commit: 'c368a11',
      value: 'Keeps timestamps consistent across every screen.',
    }));
    await put(page, 'ideas/run-3', idea('Pair link expiry', 'security', 'Expire the pair link', 1));
    await put(page, 'ideas/gone', { ...idea('Old idea', 'reuse', 'x', 9), status: 'dismissed' });
    await page.goto('/');
    await expect(page.locator('a.card', { hasText: 'knip' }).getByRole('img', { name: '3 open ideas' })).toBeVisible();

    await page.goto('/app/#s-k');
    await passkeyOn(page);
    const tray = page.locator('.hpage').getByRole('button', { name: /^Inbox/ });
    await expect(tray).toHaveAccessibleName(/, 3 ideas$/);
    await expect(tray.locator('.icount')).toHaveText('3');
    await tray.click();
    const sheet = page.getByRole('dialog', { name: 'knip inbox' });
    await expect(sheet.getByRole('heading', { name: 'Ideas 3' })).toBeVisible();
    await expect(sheet.locator('.task.idea .ititle')).toHaveText(['Pair link expiry', 'Two date formatters', 'Three confirm patterns']);
    const formatters = sheet.locator('.task.idea', { hasText: 'Two date formatters' });
    await expect(formatters).toContainText('Reuse');
    await expect(formatters.locator('.ivalue')).toHaveText('Keeps timestamps consistent across every screen.');
    await expect(formatters.locator('details.iprompt summary')).toHaveText('Details');
    await expect(formatters.locator('.iwhy')).toBeHidden();
    await formatters.locator('details.iprompt summary').click();
    await expect(formatters.locator('.iwhy')).toBeVisible();
    await expect(formatters.locator('.iwhy')).toHaveText('Why Two date formatters');
    await expect(formatters.locator('code')).toHaveText('app.js:88');
    await expect(formatters.locator('details.iprompt .ttext')).toHaveText('Merge the formatters');

    // A live snapshot redrawing the inbox must not close an expanded idea or reopen a closed one.
    await put(page, 'laptop/version', { commit: 'deadbee', behind: 0 });
    await expect(page.locator('#usage')).toHaveAttribute('aria-label', /at deadbee/);
    await expect(formatters.locator('details.iprompt')).toHaveAttribute('open', '');
    await expect(formatters.locator('details.iprompt .ttext')).toBeVisible();
    await formatters.locator('details.iprompt summary').click();
    await put(page, 'laptop/version', { commit: 'cafebab', behind: 0 });
    await expect(page.locator('#usage')).toHaveAttribute('aria-label', /at cafebab/);
    await expect(formatters.locator('details.iprompt')).not.toHaveAttribute('open', '');
    await page.request.delete(`${FIRESTORE}/laptop/version`, { headers: admin });

    // An older idea without a value blurb still shows its why and refs directly.
    const expiry = sheet.locator('.task.idea', { hasText: 'Pair link expiry' });
    await expect(expiry.locator('.iwhy')).toBeVisible();
    await expect(expiry.locator('details.iprompt summary')).toHaveText('Task');

    const note = (at: string) => `An agent investigation${at} proposed this, and the user chose to pursue it. Treat its findings as unverified starting points and choose your own approach. If the goal no longer holds in the current code, explain why instead of making changes.`;
    const wantMerged = `Merge the formatters\n\nFindings:\nWhy Two date formatters\n\nRefs: app.js:88\n\n${note(' at commit c368a11')}`;
    const wantExpiry = `Expire the pair link\n\nFindings:\nWhy Pair link expiry\n\nRefs: app.js:88\n\n${note('')}`;

    await formatters.getByRole('button', { name: 'Add task' }).click();
    // The added idea keeps its place, showing where it went, until the result settles.
    await expect(formatters.getByRole('status')).toHaveText("Added to knip's inbox");
    await expect(formatters.getByRole('button', { name: 'Add task' })).toHaveCount(0);
    await expect(formatters).toHaveCount(0);
    await expect.poll(async () => (await get(page, 'ideas/run-2')).status.stringValue).toBe('added');
    const added = (await get(page, 'ideas/run-2')).added_task.stringValue;
    expect((await get(page, `tasks/${added}`)).text.stringValue).toBe(wantMerged);
    await expect(sheet.locator('.task:not(.idea) .ttext')).toContainText(['Merge the formatters']);

    // A long press adds the idea and sends it when the worker is free.
    const go = expiry.getByRole('button', { name: 'Add task' });
    await go.hover();
    await page.mouse.down();
    await page.waitForTimeout(700);
    await page.mouse.up();
    await expect.poll(async () => (await list(page, 'commands')).find((c) => c.fields.type.stringValue === 'dispatch')).toBeTruthy();
    const cmd = (await list(page, 'commands')).find((c) => c.fields.type.stringValue === 'dispatch')!;
    expect(JSON.parse(cmd.fields.payload.stringValue)).toMatchObject({ type: 'dispatch', project: 'knip', text: wantExpiry });
    expect((await get(page, 'ideas/run-3')).status.stringValue).toBe('added');
    await expect(expiry.getByRole('status')).toHaveText('Waiting for the laptop…');
    await put(page, `commands/${cmd.name.split('/').pop()}`, { ...plain(cmd.fields), status: 'done' });
    await expect(expiry.getByRole('status')).toHaveText('Sent');
    await expect(expiry).toHaveCount(0);

    const confirms = sheet.locator('.task.idea', { hasText: 'Three confirm patterns' });
    await confirms.getByRole('button', { name: 'More actions: Three confirm patterns' }).click();
    await confirms.getByRole('menuitem', { name: 'Dismiss' }).click();
    await confirms.getByLabel('Why dismiss it (optional)').fill('confirm() is fine for unpair');
    await confirms.getByRole('button', { name: 'Dismiss' }).click();
    await expect(confirms).toHaveCount(0);
    const gone = await get(page, 'ideas/run-1');
    expect(gone.status.stringValue).toBe('dismissed');
    expect(gone.note.stringValue).toBe('confirm() is fine for unpair');
    await expect(sheet.getByRole('heading', { name: /^Ideas/ })).toHaveCount(0);
    await page.goto('/');
    await expect(page.locator('a.card', { hasText: 'knip' }).getByRole('img', { name: /open idea/ })).toHaveCount(0);

    await page.request.delete(`${FIRESTORE}/${cmd.name.split('/documents/')[1]}`, { headers: admin });
    for (const t of await list(page, 'tasks')) {
      if ([wantMerged, wantExpiry].includes(t.fields.text.stringValue)) await page.request.delete(`${FIRESTORE}/${t.name.split('/documents/')[1]}`, { headers: admin });
    }
  });

  test('an idea can be discussed with its worker, updated in place, and added from the discussion', async () => {
    const base = {
      project: 'knip', task: 'run', lens: 'reuse', title: 'Two date formatters',
      value: 'Keeps timestamps consistent across every screen.',
      why: 'Two formatters drift.', refs: ['board.js:67'], prompt: 'Merge the formatters',
      status: 'open', created_at: new Date(Date.now() - 60_000),
    };
    await put(page, 'ideas/disc-1', base);
    await page.goto('/app/#inbox');
    await passkeyOn(page);
    const sheet = page.getByRole('dialog', { name: 'Inbox' });
    const card = sheet.locator('.task.idea', { hasText: 'Two date formatters' });
    await card.getByRole('button', { name: 'Discuss idea: Two date formatters' }).click();
    await card.getByLabel('Question or feedback (optional)').fill('Scope this to mobile only');
    await card.getByRole('button', { name: 'Discuss', exact: true }).click();

    await expect.poll(async () => (await list(page, 'commands')).find((c) => c.fields.type.stringValue === 'discuss')).toBeTruthy();
    const cmd = (await list(page, 'commands')).find((c) => c.fields.type.stringValue === 'discuss')!;
    expect(JSON.parse(cmd.fields.payload.stringValue)).toMatchObject({
      type: 'discuss', project: 'knip', idea: 'disc-1', text: 'Scope this to mobile only',
    });

    // Simulate the laptop starting the discussion and finishing the command.
    const discussion = { session_id: 'k', started_at: new Date(), applied_at: new Date() };
    await put(page, 'ideas/disc-1', { ...base, discussing: true, discussion });
    await put(page, `commands/${cmd.name.split('/').pop()}`, { ...plain(cmd.fields), status: 'done' });

    await expect(page).toHaveURL(/#s-k$/);
    const banner = page.locator('.task.idea.banner');
    await expect(banner).toBeVisible();
    await expect(banner.locator('.ititle')).toHaveText('Two date formatters');
    await expect(banner.locator('.ivalue')).toHaveText('Keeps timestamps consistent across every screen.');

    // Simulate the worker refining the idea after feedback: the banner updates live.
    await put(page, 'ideas/disc-1', {
      ...base, discussing: true, discussion,
      title: 'Mobile date formatter',
      value: 'Fixes timestamp drift on mobile screens.',
      prompt: 'Merge the mobile formatters',
    });
    await expect(banner.locator('.ititle')).toHaveText('Mobile date formatter');
    await expect(banner.locator('.ivalue')).toHaveText('Fixes timestamp drift on mobile screens.');

    // Opening the inbox shows the idea linked to its active discussion.
    await page.locator('.hpage').getByRole('button', { name: /^Inbox/ }).click();
    const projSheet = page.getByRole('dialog', { name: 'knip inbox' });
    const discBtn = projSheet.locator('.task.idea', { hasText: 'Mobile date formatter' }).getByRole('button', { name: 'Discussing' });
    await expect(discBtn).toBeVisible();
    await discBtn.click();
    await expect(projSheet).toBeHidden();

    // Add the refined idea to the inbox directly from the discussion banner.
    await banner.getByRole('button', { name: 'Add task' }).click();
    await expect(banner.getByRole('status')).toHaveText("Added to knip's inbox");
    await expect(banner).toHaveCount(0);
    await expect.poll(async () => (await get(page, 'ideas/disc-1')).status.stringValue).toBe('added');
    const addedTask = (await get(page, 'ideas/disc-1')).added_task.stringValue;
    expect((await get(page, `tasks/${addedTask}`)).text.stringValue).toContain('Merge the mobile formatters');

    await page.request.delete(`${FIRESTORE}/${cmd.name.split('/documents/')[1]}`, { headers: admin });
    await page.request.delete(`${FIRESTORE}/ideas/disc-1`, { headers: admin });
    await page.request.delete(`${FIRESTORE}/tasks/${addedTask}`, { headers: admin });
  });

  test('a sent task stays in the inbox, linked to its worker once the worker appears', async () => {
    await put(page, 'tasks/starting', { project: 'lala', text: 'Set up the repo', status: 'dispatched', session_id: 'new', created_at: new Date(Date.now() - 120_000), dispatched_at: new Date(Date.now() - 60_000) });
    await put(page, 'tasks/gone', { project: 'knip', text: 'Run the old check', status: 'dispatched', session_id: 'replaced', created_at: new Date(Date.now() - 3_600_000), dispatched_at: new Date(Date.now() - 1_800_000) });
    await page.goto('/app/#inbox');
    await expect(page.getByRole('heading', { name: 'Sent 3' })).toBeVisible();
    const starting = page.locator('.task.sent', { hasText: 'Set up the repo' });
    await expect(starting.locator('.rstat')).toHaveText('starting · 1m');
    await expect(starting.locator('.rstat.busy')).toHaveCount(1);
    const gone = page.locator('.task.sent', { hasText: 'Run the old check' });
    await expect(gone.locator('.rstat')).toHaveText('worker gone · 30m');
    await expect(gone.locator('.rstat.busy')).toHaveCount(0);
    await gone.getByRole('button', { name: /^knip Run the old check/ }).click();
    await expect(gone.getByText('Its worker is gone.')).toBeVisible();
    const csv = page.locator('.task.sent', { hasText: 'Add CSV export' });
    await expect(csv.getByRole('link', { name: 'hamta · needs input' })).toBeHidden();
    await csv.getByRole('button', { name: /^hamta Add CSV export/ }).click();
    await expect(csv.getByRole('button', { name: /^hamta Add CSV export/ })).toHaveAttribute('aria-expanded', 'true');
    await csv.getByRole('link', { name: 'hamta · needs input' }).click();
    await expect(page).toHaveURL(/#s-h$/);
    await page.request.delete(`${FIRESTORE}/tasks/starting`, { headers: admin });
    await page.request.delete(`${FIRESTORE}/tasks/gone`, { headers: admin });
  });

  test('a task carries a screenshot to its worker and drops it when deleted', async () => {
    await page.goto('/app/#new');
    await passkeyOn(page);
    const compose = page.getByRole('dialog', { name: 'New task' });
    await compose.getByRole('button', { name: /^Project:/ }).click();
    await page.getByRole('dialog', { name: 'Choose a project' }).getByRole('radio', { name: /knip/ }).click();
    await compose.getByLabel('Task description').fill('Match this layout');
    await compose.getByLabel('Attach images').setInputFiles({ name: 'shot.png', mimeType: 'image/png', buffer: PNG });
    await expect(page.locator('form.add .thumb img')).toHaveCount(1);
    await compose.getByRole('button', { name: 'Add task' }).click();
    await expect(compose).toBeHidden();
    await expect(page.locator('#task-text')).toHaveValue('');
    await expect(page.locator('form.add .thumb')).toHaveCount(0);
    const tray = page.locator('.hpage').getByRole('button', { name: /^Inbox/ });
    await expect(tray).toHaveAccessibleName(/, added to knip$/);
    await expect(tray.locator('.addedto')).toHaveText('knip +1');
    await expect(page.getByRole('status').filter({ hasText: 'Added to knip' })).toHaveCount(1);
    await tray.click();

    const task = page.locator('.task', { hasText: 'Match this layout' });
    await expect(task.locator('.thumb img')).toHaveCount(1);
    const id = createHash('sha256').update(PNG).digest('hex');
    const stored = await get(page, `attachments/${id}`);
    expect(Buffer.from(stored.data.bytesValue, 'base64')).toEqual(PNG);
    expect(stored.type.stringValue).toBe('image/png');

    // An edit takes images the same way, and drops the ones removed.
    const edit = async () => {
      await task.getByRole('button', { name: /More actions/ }).click();
      await task.getByRole('menuitem', { name: /Edit task/ }).click();
      return page.locator('form.composer.edit');
    };
    let editor = await edit();
    await expect(editor.locator('.thumb img')).toHaveCount(1);
    await editor.getByRole('button', { name: 'Remove image 1' }).click();
    await editor.getByRole('button', { name: 'Save' }).click();
    await expect(editor).toHaveCount(0);
    await expect(task.locator('.thumb')).toHaveCount(0);
    await expect.poll(async () => (await page.request.get(`${FIRESTORE}/attachments/${id}`, { headers: admin })).status()).toBe(404);
    editor = await edit();
    await editor.getByLabel('Attach images').setInputFiles({ name: 'shot.png', mimeType: 'image/png', buffer: PNG });
    await expect(editor.locator('.thumb img')).toHaveCount(1);
    await editor.getByRole('button', { name: 'Save' }).click();
    await expect(editor).toHaveCount(0);
    await expect(task.locator('.thumb img')).toHaveCount(1);

    await task.getByRole('button', { name: 'Send', exact: true }).click();
    await expect(task.getByRole('status')).toHaveText('Waiting for the laptop…');
    const cmd = (await list(page, 'commands')).find((c) => JSON.parse(c.fields.payload.stringValue).text === 'Match this layout')!;
    expect(JSON.parse(cmd.fields.payload.stringValue).images).toEqual([id]);

    await task.getByRole('button', { name: /More actions/ }).click();
    await task.getByRole('menuitem', { name: /Delete task/ }).click();
    await expect(task).toHaveCount(0);
    await expect.poll(async () => (await page.request.get(`${FIRESTORE}/attachments/${id}`, { headers: admin })).status()).toBe(404);
  });

  test("Android's share sheet attaches a screenshot to a new task", async () => {
    await page.goto('/');
    await page.waitForFunction(() => navigator.serviceWorker.controller);
    // The share sheet posts the manifest's share_target form as a navigation.
    await page.evaluate((png) => {
      const form = Object.assign(document.createElement('form'), { method: 'post', action: '/app/share', enctype: 'multipart/form-data' });
      const input = Object.assign(document.createElement('input'), { type: 'file', name: 'images' });
      const files = new DataTransfer();
      files.items.add(new File([Uint8Array.from(atob(png), (c) => c.charCodeAt(0))], 'shot.png', { type: 'image/png' }));
      input.files = files.files;
      const text = Object.assign(document.createElement('input'), { type: 'hidden', name: 'text', value: 'Shared from Photos' });
      form.append(input, text);
      document.body.append(form);
      form.submit();
    }, PNG.toString('base64'));
    const share = page.getByRole('dialog', { name: 'Share to' });
    await expect(share).toBeVisible();
    await expect(page).toHaveURL(/\/app\/$/);
    await expect(share.locator('.shareprev .thumb img')).toHaveCount(1);
    await expect(share.locator('.sharetext')).toHaveText('Shared from Photos');
    await expect(share.getByRole('group', { name: 'Ongoing sessions' }).getByRole('button')).toHaveCount(2);

    await share.getByRole('button', { name: /New inbox task/ }).click();
    const compose = page.getByRole('dialog', { name: 'New task' });
    await expect(compose).toBeVisible();
    await expect(share).toBeHidden();
    await expect(compose.locator('form.add .thumb img')).toHaveCount(1);
    await expect(compose.getByLabel('Task description')).toHaveValue('Shared from Photos');

    // The share is used once; a reload does not reopen the share sheet or
    // duplicate the image, and keeps the shared text and screenshot drafted.
    await page.reload();
    await expect(share).toBeHidden();
    await page.locator('.hpage').getByRole('button', { name: 'New task' }).click();
    await expect(compose).toBeVisible();
    await expect(compose.locator('form.add .thumb img')).toHaveCount(1);
    await expect(page.locator('#task-text')).toHaveValue('Shared from Photos');

    // Going back to another app and sharing a second screenshot appends to the
    // drafted New task across the full /app/share navigation.
    await page.evaluate((png) => {
      const form = Object.assign(document.createElement('form'), { method: 'post', action: '/app/share', enctype: 'multipart/form-data' });
      const input = Object.assign(document.createElement('input'), { type: 'file', name: 'images' });
      const files = new DataTransfer();
      files.items.add(new File([Uint8Array.from(atob(png), (c) => c.charCodeAt(0))], 'shot2.png', { type: 'image/png' }));
      input.files = files.files;
      const text = Object.assign(document.createElement('input'), { type: 'hidden', name: 'text', value: 'Second shot' });
      form.append(input, text);
      document.body.append(form);
      form.submit();
    }, PNG2.toString('base64'));
    await expect(share).toBeVisible();
    await share.getByRole('button', { name: /New inbox task/ }).click();
    await expect(compose).toBeVisible();
    await expect(compose.locator('form.add .thumb img')).toHaveCount(2);
    await expect(page.locator('#task-text')).toHaveValue('Shared from Photos\nSecond shot');

    // Removing thumbnails and clearing text removes the draft across reloads.
    await compose.getByRole('button', { name: 'Remove image 1' }).click();
    await expect(compose.locator('form.add .thumb img')).toHaveCount(1);
    await page.reload();
    await page.locator('.hpage').getByRole('button', { name: 'New task' }).click();
    await expect(compose.locator('form.add .thumb img')).toHaveCount(1);
    await compose.getByRole('button', { name: 'Remove image 1' }).click();
    await expect(compose.locator('form.add .thumb')).toHaveCount(0);
    await page.locator('#task-text').fill('');
  });

  test("Android's share sheet attaches a screenshot to an ongoing session", async () => {
    await page.goto('/app/');
    await page.waitForFunction(() => navigator.serviceWorker.controller);
    const postShare = (buf: Buffer, text: string) => page.evaluate(({ png, text }) => {
      const form = Object.assign(document.createElement('form'), { method: 'post', action: '/app/share', enctype: 'multipart/form-data' });
      const input = Object.assign(document.createElement('input'), { type: 'file', name: 'images' });
      const files = new DataTransfer();
      files.items.add(new File([Uint8Array.from(atob(png), (c) => c.charCodeAt(0))], 'shot.png', { type: 'image/png' }));
      input.files = files.files;
      const hidden = Object.assign(document.createElement('input'), { type: 'hidden', name: 'text', value: text });
      form.append(input, hidden);
      document.body.append(form);
      form.submit();
    }, { png: buf.toString('base64'), text });

    await postShare(PNG, 'Check this layout');
    const share = page.getByRole('dialog', { name: 'Share to' });
    await expect(share).toBeVisible();
    await share.getByRole('group', { name: 'Ongoing sessions' }).getByRole('button', { name: /hamta/ }).click();
    await expect(share).toBeHidden();
    await expect(page).toHaveURL(/\/app\/#s-h$/);
    const reply = page.locator('form.composer.respond');
    await expect(reply.locator('.thumb img')).toHaveCount(1);
    await expect(reply.getByRole('textbox', { name: 'Reply' })).toHaveValue('Check this layout');

    // Back returns directly to the board without reopening the share sheet,
    // and sharing a second screenshot appends to the same session draft.
    await page.goBack();
    await expect(page).toHaveURL(/\/app\/$/);
    await expect(share).toBeHidden();
    await postShare(PNG2, 'And this state');
    await expect(share).toBeVisible();
    await share.getByRole('group', { name: 'Ongoing sessions' }).getByRole('button', { name: /hamta/ }).click();
    await expect(page).toHaveURL(/\/app\/#s-h$/);
    await expect(reply.locator('.thumb img')).toHaveCount(2);
    await expect(reply.getByRole('textbox', { name: 'Reply' })).toHaveValue('Check this layout\nAnd this state');

    await page.reload();
    await expect(reply.locator('.thumb img')).toHaveCount(2);
    await reply.getByRole('button', { name: 'Remove image 1' }).click();
    await reply.getByRole('button', { name: 'Remove image 1' }).click();
    await expect(reply.locator('.thumb')).toHaveCount(0);
    await reply.getByRole('textbox', { name: 'Reply' }).fill('');
  });

  test('a reply carries a screenshot to its worker', async () => {
    await put(page, 'laptop/status', { online: true, seen_at: new Date() });
    await setCleared(page, false);
    await page.goto('/app/#s-k');
    await passkeyOn(page);
    const reply = page.locator('form.composer.respond');
    await reply.getByLabel('Attach images').setInputFiles({ name: 'shot.png', mimeType: 'image/png', buffer: PNG });
    await expect(reply.locator('.thumb img')).toHaveCount(1);
    await reply.getByRole('button', { name: 'Send reply' }).click();
    await expect(page.locator('.waitrow')).toContainText('Sending…');
    await expect(reply.locator('.thumb')).toHaveCount(0);
    const id = createHash('sha256').update(PNG).digest('hex');
    expect((await get(page, `attachments/${id}`)).type.stringValue).toBe('image/png');
    const cmd = (await list(page, 'commands')).find((c) => c.fields.type.stringValue === 'reply')!;
    expect(JSON.parse(cmd.fields.payload.stringValue)).toMatchObject({ type: 'reply', session: 'k', text: '', images: [id] });

    // The laptop has saved the image once it answers, so it is not kept.
    await put(page, `commands/${cmd.name.split('/').pop()}`, { ...plain(cmd.fields), status: 'done' });
    await expect(page.locator('.waitrow')).toHaveCount(0);
    await expect(page.locator('form.composer.respond .outcome')).toHaveCount(0);
    await expect.poll(async () => (await page.request.get(`${FIRESTORE}/attachments/${id}`, { headers: admin })).status()).toBe(404);

    // The delivered reply is the prompt until the laptop publishes its own.
    await expect(page.locator('.reply.sent.queued')).toHaveText('1 image');
    await expect(page.locator('.who.mine')).toHaveText('Typed on the laptop · not in the conversation yet');
    await expect(page.locator('.reply.pending')).toHaveText('Working…');
    const promptOnly = `${FIRESTORE}/sessions/k?updateMask.fieldPaths=prompt`;
    const before = await get(page, 'sessions/k');
    const patched = await page.request.patch(promptOnly, { headers: admin, data: { fields: { prompt: encode({ id: 'p-shot', text: '[Image #1]', at: new Date() }) } } });
    expect(patched.ok()).toBe(true);
    await expect(page.locator('.reply.sent:not(.queued)')).toHaveText('[Image #1]');
    const restored = await page.request.patch(promptOnly, { headers: admin, data: { fields: { prompt: before.prompt } } });
    expect(restored.ok()).toBe(true);
    await page.request.delete(`${FIRESTORE}/${cmd.name.split('/documents/')[1]}`, { headers: admin });
    await setCleared(page, true);
  });

  test('a reply written while the laptop is away waits for it', async () => {
    await put(page, 'laptop/status', { online: false, seen_at: new Date(Date.now() - 3600_000) });
    await setCleared(page, false);
    const bound = await page.request.patch(`${FIRESTORE}/sessions/k?updateMask.fieldPaths=conversation&updateMask.fieldPaths=latest`, {
      headers: admin, data: { fields: { conversation: encode('conv'), latest: encode('m1') } },
    });
    expect(bound.ok()).toBe(true);
    const viewport = page.viewportSize()!;
    await page.setViewportSize({ width: viewport.width, height: 300 });
    await page.goto('/app/#s-k');
    await passkeyOn(page);
    const reply = page.locator('form.composer.respond');
    await reply.getByLabel('Reply', { exact: true }).fill('Also add --csv');
    await page.evaluate(() => window.scrollTo(0, 0));
    await reply.getByRole('button', { name: 'Send reply' }).click();
    await expect(page.getByText('Queued until the laptop is back online')).toBeVisible();
    await expect(page.locator('.reply.queued')).toBeInViewport();
    await page.setViewportSize(viewport);

    // A second reply joins the queued one rather than waiting behind it.
    await reply.getByLabel('Reply', { exact: true }).fill('And --yaml');
    await reply.getByRole('button', { name: 'Send reply' }).click();
    await expect(page.locator('.reply.queued')).toHaveCount(1);
    await expect(page.locator('.reply.queued')).toContainText('And --yaml');
    // The page draws its own batch before the emulator has committed it.
    const queuedReplies = async () => (await list(page, 'commands')).filter((c) => c.fields.type.stringValue === 'reply' && c.fields.payload.stringValue.includes('--csv'));
    await expect.poll(async () => (await queuedReplies()).map((c) => c.fields.status.stringValue).sort()).toEqual(['cancelled', 'pending']);
    const mine = await queuedReplies();
    const waiting = mine.find((c) => c.fields.status.stringValue === 'pending')!;
    expect(JSON.parse(waiting.fields.payload.stringValue)).toMatchObject({ session: 'k', text: 'Also add --csv\n\nAnd --yaml', conversation: 'conv', after: 'm1' });

    // The laptop came back to a conversation that moved on, so it asks first.
    await put(page, `commands/${waiting.name.split('/').pop()}`, { ...plain(waiting.fields), status: 'held' });
    await expect(page.getByText('Held: the conversation moved on since you wrote this')).toBeVisible();
    await page.goto('/app/#');
    await expect(page.locator('.card', { hasText: 'knip' })).toContainText('reply held');
    await page.goto('/app/#s-k');
    await page.getByRole('button', { name: 'Discard' }).click();
    await expect(page.locator('.reply.queued')).toHaveCount(0);
    await expect.poll(async () => (await get(page, `commands/${waiting.name.split('/').pop()}`)).status.stringValue).toBe('cancelled');

    for (const c of mine) await page.request.delete(`${FIRESTORE}/${c.name.split('/documents/')[1]}`, { headers: admin });
    await put(page, 'laptop/status', { online: true, seen_at: new Date() });
    await setCleared(page, true);
  });

  test('a failed reply restores its text and screenshot to the composer', async () => {
    await put(page, 'laptop/status', { online: true, seen_at: new Date() });
    await setCleared(page, false);
    await page.goto('/app/#s-k');
    await passkeyOn(page);
    const reply = page.locator('form.composer.respond');
    await reply.getByLabel('Reply', { exact: true }).fill('Check notifications');
    await reply.getByLabel('Attach images').setInputFiles({ name: 'shot.png', mimeType: 'image/png', buffer: PNG });
    await expect(reply.locator('.thumb img')).toHaveCount(1);
    await reply.getByRole('button', { name: 'Send reply' }).click();
    await expect(reply.getByLabel('Reply', { exact: true })).toHaveValue('');
    await expect(reply.locator('.thumb')).toHaveCount(0);

    const cmd = (await list(page, 'commands')).find((c) => c.fields.type.stringValue === 'reply' && c.fields.payload.stringValue.includes('Check notifications'))!;
    await put(page, `commands/${cmd.name.split('/').pop()}`, {
      ...plain(cmd.fields), status: 'failed', error: 'the session did not record the prompt',
    });
    await expect(reply.locator('.outcome')).toHaveText('Reply failed: the session did not record the prompt');
    await expect(reply.getByLabel('Reply', { exact: true })).toHaveValue('Check notifications');
    await expect(reply.locator('.thumb img')).toHaveCount(1);
    await expect(page.locator('.reply.sent.queued')).toHaveCount(0);
    await page.request.delete(`${FIRESTORE}/${cmd.name.split('/documents/')[1]}`, { headers: admin });

    // Navigating away while waiting still restores the text when returning.
    await reply.getByLabel('Reply', { exact: true }).fill('Second try');
    await reply.locator('.thumb button').click();
    await reply.getByRole('button', { name: 'Send reply' }).click();
    await expect(reply.getByLabel('Reply', { exact: true })).toHaveValue('');
    await page.goto('/app/#');
    const second = (await list(page, 'commands')).find((c) => c.fields.type.stringValue === 'reply' && c.fields.payload.stringValue.includes('Second try'))!;
    await put(page, `commands/${second.name.split('/').pop()}`, {
      ...plain(second.fields), status: 'failed', error: 'the session did not record the prompt',
    });
    await page.goto('/app/#s-k');
    await expect(reply.getByLabel('Reply', { exact: true })).toHaveValue('Second try');
    await expect(reply.locator('.outcome')).toHaveText('Reply failed: the session did not record the prompt');

    // If the prompt appears in the session transcript afterward, the stale error
    // and unmodified restored draft clear instead of showing both sent and failed.
    const orig = plain(await get(page, 'sessions/k'));
    await put(page, 'sessions/k', { ...orig, prompt: { id: 'p-late', text: 'Second try', at: new Date() } });
    await expect(reply.locator('.outcome')).toHaveCount(0);
    await expect(reply.getByLabel('Reply', { exact: true })).toHaveValue('');
    await put(page, 'sessions/k', orig);
    await page.request.delete(`${FIRESTORE}/${second.name.split('/documents/')[1]}`, { headers: admin });
    await setCleared(page, true);
  });

  test('the inbox filters by state and project, and keeps the order you set', async () => {
    await put(page, 'tasks/one', { project: 'knip', text: 'First thing', status: 'queued', created_at: new Date(Date.now() - 3000) });
    await put(page, 'tasks/two', { project: 'knip', text: 'Second thing', status: 'queued', created_at: new Date(Date.now() - 2000) });
    await put(page, 'tasks/wait', { project: 'hamta', text: 'Waits on hamta', status: 'queued', created_at: new Date(Date.now() - 1000) });
    await page.goto('/app/#inbox');
    const texts = page.locator('.tasks .ttext');
    await page.getByRole('button', { name: /^Ready/ }).click();
    await expect(texts).toHaveText(['First thing', 'Second thing']);
    await expect(page.locator('.hpage .inboxbtn .count')).toHaveText('2');
    await page.getByRole('button', { name: /^All/ }).click();
    await expect(texts).toHaveText(['First thing', 'Second thing', 'Waits on hamta']);

    await page.getByRole('button', { name: /^Waiting/ }).click();
    await expect(texts).toHaveText(['Waits on hamta']);
    await expect(page.locator('.task', { hasText: 'Waits on hamta' })).toContainText('Waiting · needs input');
    await page.getByRole('button', { name: /^All/ }).click();
    await page.getByRole('group', { name: 'Filter by project' }).getByRole('button', { name: 'knip' }).click();
    await expect(texts).toHaveText(['First thing', 'Second thing']);
    await page.getByRole('group', { name: 'Filter by project' }).getByRole('button', { name: 'knip' }).click();

    await expect(page.getByRole('button', { name: 'Move up: First thing' })).toBeDisabled();
    await page.getByRole('button', { name: 'Move up: Waits on hamta' }).click();
    await expect(texts).toHaveText(['First thing', 'Waits on hamta', 'Second thing']);
    await expect.poll(async () => (await get(page, 'tasks/wait')).rank).toBeDefined();

    for (const id of ['one', 'two', 'wait']) await page.request.delete(`${FIRESTORE}/tasks/${id}`, { headers: admin });
  });

  test('the project filter keeps its height when the inbox scrolls', async () => {
    const long = Array.from({ length: 60 }, (_, i) => `line ${i}`).join('\n');
    await put(page, 'tasks/tall', { project: 'knip', text: long, status: 'queued', created_at: new Date() });
    await put(page, 'tasks/other', { project: 'hamta', text: 'Other', status: 'queued', created_at: new Date() });
    await page.goto('/app/#inbox');
    const strip = page.getByRole('group', { name: 'Filter by project' });
    const face = strip.getByRole('button', { name: 'knip' });
    await expect(face).toBeVisible();
    const [s, f] = [await strip.boundingBox(), await face.boundingBox()];
    expect(s!.height).toBeGreaterThanOrEqual(f!.height);

    for (const id of ['tall', 'other']) await page.request.delete(`${FIRESTORE}/tasks/${id}`, { headers: admin });
  });

  test("a worker's inbox sheet lists, adds and sends its project's tasks", async () => {
    await put(page, 'tasks/one', { project: 'knip', text: 'First thing', status: 'queued', created_at: new Date(Date.now() - 3000) });
    await put(page, 'tasks/two', { project: 'knip', text: 'Second thing', status: 'queued', created_at: new Date(Date.now() - 2000) });
    await put(page, 'tasks/wait', { project: 'hamta', text: 'Waits on hamta', status: 'queued', created_at: new Date(Date.now() - 1000) });
    await page.goto('/app/#s-h');
    await expect(page.locator('.detail')).toBeVisible();
    await expect(page.locator('nav.tabs')).toHaveCount(0);
    await page.getByRole('button', { name: 'Inbox, 1 queued' }).click();
    let sheet = page.getByRole('dialog', { name: 'hamta inbox' });
    await expect(sheet.locator('.ttext')).toHaveText(['Waits on hamta']);
    await expect(sheet.locator('.sheethead')).toHaveText(/^.?Inbox$/);
    await expect(sheet.getByRole('button', { name: 'Send', exact: true })).toHaveCount(0);
    await sheet.getByRole('button', { name: 'Close' }).click();
    await expect(sheet).toBeHidden();

    await page.goto('/app/#s-k');
    await passkeyOn(page);
    await page.getByRole('button', { name: 'Inbox, 2 queued' }).click();
    sheet = page.getByRole('dialog', { name: 'knip inbox' });
    await expect(sheet.locator('.ttext')).toHaveText(['First thing', 'Second thing']);
    await expect(sheet.getByRole('button', { name: 'Send', exact: true })).toHaveCount(2);

    await sheet.getByRole('button', { name: 'Move down: First thing' }).click();
    await expect(sheet.locator('.ttext')).toHaveText(['Second thing', 'First thing']);
    await sheet.getByRole('button', { name: 'Move up: First thing' }).click();
    await expect(sheet.locator('.ttext')).toHaveText(['First thing', 'Second thing']);
    await expect(sheet.getByRole('button', { name: 'Send', exact: true })).toHaveCount(2);

    // The worker turning busy mid-sentence leaves the same box, text and focus.
    await sheet.getByRole('button', { name: 'New task' }).click();
    const compose = page.getByRole('dialog', { name: 'New task' });
    await expect(compose.getByRole('button', { name: 'Project: knip' })).toBeVisible();
    const box = page.locator('#task-text');
    await box.evaluate((el) => { (el as HTMLTextAreaElement & { kept?: boolean }).kept = true; });
    await box.pressSequentially('Third');
    const knip = { name: 'knip', path: '/c/knip', session_id: 'k', active: new Date() };
    await put(page, 'projects/knip', { ...knip, free: false, busy: 'working' });
    await expect(sheet.getByRole('button', { name: 'Send', exact: true })).toHaveCount(0);
    await box.pressSequentially(' thing');
    await expect(box).toHaveValue('Third thing');
    await expect(box).toBeFocused();
    expect(await box.evaluate((el) => (el as HTMLTextAreaElement & { kept?: boolean }).kept)).toBe(true);
    await put(page, 'projects/knip', { ...knip, free: true, busy: '' });

    await compose.getByRole('button', { name: 'Add task' }).click();
    await expect(compose).toBeHidden();
    await expect(box).toHaveValue('');
    await expect(sheet.locator('.ttext')).toHaveText(['Third thing', 'First thing', 'Second thing']);
    await expect(page.getByRole('button', { name: 'Inbox, 3 queued' })).toBeVisible();
    const stored = async () => (await list(page, 'tasks')).find((t) => t.fields.text.stringValue === 'Third thing');
    await expect.poll(stored).toBeTruthy();
    expect((await stored())!.fields.project.stringValue).toBe('knip');

    await sheet.locator('.task', { hasText: 'First thing' }).getByRole('button', { name: 'Send', exact: true }).click();
    await expect(sheet.locator('.task', { hasText: 'First thing' }).getByRole('status')).toHaveText('Waiting for the laptop…');
    const cmd = (await list(page, 'commands')).find((c) => c.fields.type.stringValue === 'dispatch' && JSON.parse(c.fields.payload.stringValue).task === 'one')!;
    expect(JSON.parse(cmd.fields.payload.stringValue)).toMatchObject({ type: 'dispatch', project: 'knip', task: 'one' });
    await put(page, 'tasks/one', { project: 'knip', text: 'First thing', status: 'dispatched', session_id: 'k', created_at: new Date(Date.now() - 3000), dispatched_at: new Date() });
    await expect(sheet).toBeHidden();
    await expect(page.getByRole('button', { name: 'Inbox, 2 queued' })).toBeVisible();

    await page.request.delete(`${FIRESTORE}/${cmd.name.split('/documents/')[1]}`, { headers: admin });
    await page.request.delete(`${FIRESTORE}/${(await stored())!.name.split('/documents/')[1]}`, { headers: admin });
    for (const id of ['one', 'two', 'wait']) await page.request.delete(`${FIRESTORE}/tasks/${id}`, { headers: admin });
  });

  test("a worker's inbox sheet reads its done tasks only when opened, and resumes one's conversation", async () => {
    const conversation = (id: string) => page.request.patch(`${FIRESTORE}/sessions/k?updateMask.fieldPaths=conversation&updateMask.fieldPaths=cleared`,
      { headers: admin, data: { fields: { conversation: { stringValue: id }, cleared: { booleanValue: false } } } });
    await conversation('c-now');
    await page.goto('/app/#s-k');
    await passkeyOn(page);
    await page.getByRole('button', { name: /^Inbox/ }).click();
    const sheet = page.getByRole('dialog', { name: 'knip inbox' });
    await expect(sheet.locator('.task.done')).toHaveCount(0);
    const fold = sheet.getByRole('button', { name: 'Done', exact: true });
    await fold.click();
    const old = sheet.locator('.task.done', { hasText: 'Detect unused exports' });
    await expect(old).toContainText('3f2a1c4');

    await old.getByRole('button', { name: 'Clear and resume: Detect unused exports' }).click();
    await expect(old.getByRole('status')).toHaveText('Waiting for the laptop…');
    const cmd = (await list(page, 'commands')).find((c) => c.fields.type.stringValue === 'resume')!;
    expect(JSON.parse(cmd.fields.payload.stringValue)).toMatchObject({ type: 'resume', session: 'k', conversation: 'c-old' });
    expect(cmd.fields.grant).toBeDefined();
    await put(page, `commands/${cmd.name.split('/').pop()}`, { ...plain(cmd.fields), status: 'done' });
    await expect(sheet).toBeHidden();
    await expect(page.locator('.task.done .outcome')).toHaveCount(0);

    await conversation('c-old');
    await page.getByRole('button', { name: /^Inbox/ }).click();
    await expect(old).toContainText('current conversation');
    await expect(old.getByRole('button', { name: /resume/i })).toHaveCount(0);
    await fold.click();
    await expect(sheet.locator('.task.done')).toHaveCount(0);
    await sheet.getByRole('button', { name: 'Close' }).click();
    await page.request.delete(`${FIRESTORE}/${cmd.name.split('/documents/')[1]}`, { headers: admin });
  });

  test('Show more shows a loading status until the next page of done tasks arrives', async () => {
    const ids = Array.from({ length: 10 }, (_, i) => `more${i}`);
    for (const [i, id] of ids.entries()) {
      await put(page, `tasks/${id}`, { project: 'knip', text: `Older task ${i}`, status: 'done', created_at: new Date(Date.now() - 3600_000), done_at: new Date(Date.now() - 60_000 * (i + 1)) });
    }
    await page.goto('/app/#inbox');
    await page.getByRole('button', { name: 'Done', exact: true }).click();
    await expect(page.locator('.task.done')).toHaveCount(10);
    await page.evaluate(() => {
      const w = window as any;
      w.sawPending = false;
      new MutationObserver(() => { w.sawPending ||= Boolean(document.querySelector('[aria-label="Loading more done tasks"].more.pending')); })
        .observe(document.body, { childList: true, subtree: true });
    });
    await page.getByRole('button', { name: 'Show more' }).click();
    await expect(page.locator('.task.done')).toHaveCount(11);
    expect(await page.evaluate(() => (window as any).sawPending)).toBe(true);
    await expect(page.getByRole('button', { name: 'Show more' })).toHaveCount(0);
    await expect(page.getByRole('status', { name: 'Loading more done tasks' })).toHaveCount(0);
    await page.getByRole('button', { name: 'Done', exact: true }).click();
    await expect(page.locator('.task.done')).toHaveCount(0);
    for (const id of ids) await page.request.delete(`${FIRESTORE}/tasks/${id}`, { headers: admin });
  });

  test('a sheet goes away with a drag down its top or a tap on its bar, and stays for a short pull', async () => {
    await put(page, 'tasks/one', { project: 'knip', text: 'First thing', status: 'queued', created_at: new Date() });
    const pull = async (from: Locator, to: number) => {
      const box = (await from.boundingBox())!;
      const x = box.x + box.width / 2, y = box.y + box.height / 2;
      await page.mouse.move(x, y);
      await page.mouse.down();
      await page.mouse.move(x, to < 0 ? page.viewportSize()!.height - 2 : y + to, { steps: 10 });
      await page.mouse.up();
    };

    await page.goto('/app/#new');
    const open = () => page.getByRole('button', { name: /^Project: / }).first().click();
    const picker = page.getByRole('dialog', { name: 'Choose a project' });
    await open();
    await pull(picker.locator('.sheethead h2'), 20);
    await expect(picker).toBeVisible();
    expect(await picker.evaluate((el) => (el as HTMLElement).style.transform)).toBe('');
    await pull(picker.locator('.sheethead h2'), -1);
    await expect(picker).toHaveCount(0);
    await open();
    await picker.locator('.grabber').click();
    await expect(picker).toHaveCount(0);

    await page.goto('/app/#s-k');
    await page.getByRole('button', { name: 'Inbox, 1 queued' }).click();
    const sheet = page.getByRole('dialog', { name: 'knip inbox' });
    await expect(sheet).toBeVisible();
    await pull(sheet.locator('.grabber'), -1);
    await expect(sheet).toBeHidden();

    await page.request.delete(`${FIRESTORE}/tasks/one`, { headers: admin });
  });

  test('the reply box tucks while scrolling down and returns at the end without changing the page length', async () => {
    const before = await get(page, 'sessions/k');
    const long = Array.from({ length: 60 }, (_, i) => `Paragraph ${i} of a long reply.`).join('\n\n');
    const message = `${FIRESTORE}/sessions/k?updateMask.fieldPaths=message`;
    expect((await page.request.patch(message, { headers: admin, data: { fields: { message: encode({ id: 'm-long', text: long, at: new Date() }) } } })).ok()).toBe(true);
    await page.goto('/app/#s-k');
    await expect(page.getByText('Paragraph 59 of a long reply.')).toBeAttached();
    await page.locator('#reply-k').blur();
    const edges = await page.evaluate(() => {
      const r = document.querySelector('#app form.composer.respond')!.getBoundingClientRect();
      const y = r.top + r.height / 2;
      return [r.left + 1, r.right - 1].map((x) => !!document.elementFromPoint(x, y)?.closest('.composer'));
    });
    expect(edges).toEqual([true, true]);
    const height = await page.evaluate(() => document.documentElement.scrollHeight);
    await page.mouse.wheel(0, 300);
    await expect(page.locator('html')).toHaveClass(/tuck/);
    expect(await page.evaluate(() => document.documentElement.scrollHeight)).toBe(height);
    for (let i = 0; i < 20; i++) await page.mouse.wheel(0, 400);
    await expect.poll(() => page.evaluate(() => window.innerHeight + window.scrollY >= document.documentElement.scrollHeight - 1)).toBe(true);
    await expect(page.locator('html')).not.toHaveClass(/tuck/);
    expect(await page.evaluate(() => document.documentElement.scrollHeight)).toBe(height);
    // A phone's header scrolls away with the page.
    expect(await page.locator('header.bar').evaluate((el) => el.getBoundingClientRect().bottom)).toBeLessThan(0);

    // A wide window scrolls the three columns independently under the header,
    // keeping the worker's head, the reply box and the top of the side pane intact.
    const viewport = page.viewportSize()!;
    const git = `${FIRESTORE}/sessions/k?updateMask.fieldPaths=git`;
    expect((await page.request.patch(git, { headers: admin, data: { fields: {
      git: encode({ branch: 'main', upstream: 'origin/main', unpushed: 1, dirty: 0,
        pending: [{ hash: '3f2a1c4', subject: 'Report unused exports', at: new Date() }] }),
    } } })).ok()).toBe(true);
    const sideTasks = Array.from({ length: 12 }, (_, i) => `side-${i}`);
    for (const [i, id] of sideTasks.entries()) {
      await put(page, `tasks/${id}`, { project: 'knip', text: `Side task ${i}\n\nMore detail to fill the column.`, status: 'queued', created_at: new Date(Date.now() - i * 1000) });
    }
    await page.setViewportSize({ width: 1440, height: 900 });
    await expect(page.locator('#side .pushcard')).toBeVisible();
    await page.locator('#reply-k').blur();
    const appBox = (await page.locator('#app').boundingBox())!;
    await page.mouse.move(appBox.x + appBox.width / 2, appBox.y + appBox.height / 2);
    for (let i = 0; i < 20; i++) await page.mouse.wheel(0, 400);
    await expect.poll(() => page.evaluate(() => {
      const a = document.getElementById('app')!;
      return a.scrollTop > 600 && a.scrollTop + a.clientHeight >= a.scrollHeight - 1;
    })).toBe(true);
    const wideState = await page.evaluate(() => {
      const bar = document.querySelector('header.bar')!.getBoundingClientRect();
      const head = document.querySelector('#app .dhead')!.getBoundingClientRect();
      const convo = document.querySelector('#app .convobar')?.getBoundingClientRect() ?? null;
      const box = document.querySelector('#app form.composer.respond')!.getBoundingClientRect();
      const push = document.querySelector('#side .pushcard')!.getBoundingClientRect();
      const side = document.getElementById('side')!;
      return {
        winY: window.scrollY,
        railTop: document.getElementById('rail')!.scrollTop,
        sideTop: side.scrollTop,
        sideOverflows: side.scrollHeight > side.clientHeight,
        barTop: bar.top,
        barBottom: bar.bottom,
        headTop: head.top,
        headBottom: head.bottom,
        convoTop: convo?.top ?? null,
        boxBottom: box.bottom,
        pushTop: push.top,
      };
    });
    expect(wideState.winY).toBe(0);
    expect(wideState.railTop).toBe(0);
    expect(wideState.sideTop).toBe(0);
    expect(wideState.sideOverflows).toBe(true);
    expect(wideState.barTop).toBe(0);
    expect(Math.abs(wideState.headTop - wideState.barBottom)).toBeLessThan(1);
    if (wideState.convoTop !== null) expect(wideState.convoTop).toBeGreaterThanOrEqual(wideState.headBottom - 1);
    expect(wideState.boxBottom).toBeLessThanOrEqual(900);
    expect(wideState.pushTop).toBeGreaterThanOrEqual(wideState.barBottom);

    // Scrolling the side pane moves only the side pane.
    const appScrollBefore = await page.evaluate(() => document.getElementById('app')!.scrollTop);
    const sideBox = (await page.locator('#side').boundingBox())!;
    await page.mouse.move(sideBox.x + sideBox.width / 2, sideBox.y + sideBox.height / 2);
    for (let i = 0; i < 3; i++) await page.mouse.wheel(0, 300);
    await expect.poll(() => page.evaluate(() => document.getElementById('side')!.scrollTop)).toBeGreaterThan(200);
    expect(await page.evaluate(() => document.getElementById('app')!.scrollTop)).toBe(appScrollBefore);
    expect(await page.evaluate(() => window.scrollY)).toBe(0);

    for (const id of sideTasks) await page.request.delete(`${FIRESTORE}/tasks/${id}`, { headers: admin });
    await page.setViewportSize(viewport);
    const restore = `${FIRESTORE}/sessions/k?updateMask.fieldPaths=message&updateMask.fieldPaths=git`;
    expect((await page.request.patch(restore, { headers: admin, data: { fields: {
      message: before.message, ...(before.git ? { git: before.git } : {}),
    } } })).ok()).toBe(true);
  });

  test("a worker's New task starts on its project, says when another is picked, and back closes each sheet", async () => {
    await page.goto('/app/#s-k');
    await page.locator('.hpage').getByRole('button', { name: 'New task' }).click();
    const compose = page.getByRole('dialog', { name: 'New task' });
    await expect(compose.getByRole('button', { name: 'Project: knip' })).toBeVisible();
    await expect(compose.locator('.cnote')).toBeHidden();
    await compose.getByRole('button', { name: 'Project: knip' }).click();
    await page.getByRole('dialog', { name: 'Choose a project' }).getByRole('radio', { name: /hamta/ }).click();
    await expect(compose.locator('.cnote')).toHaveText('Goes to hamta, not knip.');
    await page.goBack();
    await expect(compose).toBeHidden();
    await expect(page).toHaveURL(/#s-k$/);
    await expect(page.locator('.detail')).toBeVisible();

    await page.locator('.hpage').getByRole('button', { name: /^Inbox/ }).click();
    const inbox = page.getByRole('dialog', { name: 'knip inbox' });
    await expect(inbox).toBeVisible();
    await page.goBack();
    await expect(inbox).toBeHidden();
    await expect(page).toHaveURL(/#s-k$/);
    await expect(page.locator('.detail')).toBeVisible();
  });

  test('projects show their logo, or their initial when they have none', async () => {
    const logo = `data:image/png;base64,${PNG.toString('base64')}`;
    await put(page, 'projects/knip', { name: 'knip', path: '/c/knip', session_id: 'k', free: true, busy: '', active: new Date(), logo });
    await page.goto('/');
    await expect(page.locator('.card', { hasText: 'knip' }).locator('img.face')).toHaveAttribute('src', logo);
    await expect(page.locator('.card', { hasText: 'hamta' }).locator('.face.mono')).toHaveText('H');
    await page.goto('/app/#new');
    await expect(page.getByRole('button', { name: /^Project:/ }).locator('.face')).toHaveCount(1);
  });

  test('a worker that published a prototype links to it', async () => {
    await put(page, 'sessions/k', { id: 'k', title: 'knip', path: '/c/knip', aoe_status: 'idle', state: 'idle', updated_at: new Date(),
      prototypes: [{ url: 'https://claude.ai/artifact/abc', title: 'Knip table sign', at: new Date() }] });
    await page.goto('/');
    await expect(page.locator('.card', { hasText: 'knip' }).getByLabel('prototype', { exact: true })).toHaveText('');
    await page.locator('.card', { hasText: 'knip' }).click();
    const link = page.getByRole('link', { name: 'Knip table sign' });
    await expect(link).toHaveAttribute('href', 'https://claude.ai/artifact/abc');
    await expect(link).toHaveAttribute('target', '_blank');
  });

  test('a self-hosted prototype opens on a standalone page with strict sandbox isolation', async () => {
    const html = `<!doctype html><html><head><title>Working tag</title></head><body>
      <button id="bump" type="button">Count: 0</button>
      <p id="sec"></p>
      <script>
        let n = 0;
        const btn = document.getElementById('bump');
        btn.addEventListener('click', () => { btn.textContent = 'Count: ' + (++n); });
        let parentBlocked = false;
        try { void window.parent.document.title; } catch { parentBlocked = true; }
        let storageBlocked = false;
        try { void window.localStorage.length; } catch { storageBlocked = true; }
        fetch('/version').then(
          () => { document.getElementById('sec').textContent = 'origin=' + window.origin + ' parentBlocked=' + parentBlocked + ' storageBlocked=' + storageBlocked + ' fetchBlocked=false'; },
          () => { document.getElementById('sec').textContent = 'origin=' + window.origin + ' parentBlocked=' + parentBlocked + ' storageBlocked=' + storageBlocked + ' fetchBlocked=true'; },
        );
      </script>
    </body></html>`;
    const id = createHash('sha256').update(html).digest('hex');
    await put(page, `prototypes/${id}`, { html, title: 'Working tag', kind: 'html', created_at: new Date() });
    await put(page, 'sessions/k', { id: 'k', title: 'knip', path: '/c/knip', aoe_status: 'idle', state: 'idle', updated_at: new Date(),
      prototypes: [{ url: `/p/${id}`, title: 'Working tag', kind: 'html', at: new Date() }] });

    await page.goto('/app/#s-k');
    const link = page.getByRole('link', { name: 'Working tag' });
    await expect(link).toHaveAttribute('href', `/p/${id}`);
    await expect(link).toHaveAttribute('target', '_blank');

    const [protoPage] = await Promise.all([page.waitForEvent('popup'), link.click()]);
    await expect(protoPage).toHaveURL(new RegExp(`/p/${id}$`));
    await expect(protoPage).toHaveTitle('Working tag');
    await expect(protoPage.locator('header.bar')).toHaveCount(0);
    const frame = protoPage.frameLocator('iframe');
    await expect(frame.locator('#bump')).toHaveText('Count: 0');
    await expect(frame.locator('#sec')).toHaveText('origin=null parentBlocked=true storageBlocked=true fetchBlocked=true');
    await frame.locator('#bump').click();
    await expect(frame.locator('#bump')).toHaveText('Count: 1');

    await protoPage.goto(`/p/${'0'.repeat(64)}`);
    await expect(protoPage.getByText('Prototype not found.')).toBeVisible();
    await protoPage.close();
    await page.request.delete(`${FIRESTORE}/prototypes/${id}`, { headers: admin });
  });

  test('a published file downloads under its own name', async () => {
    const file = Buffer.from('<svg xmlns="http://www.w3.org/2000/svg"/>\xff\x00', 'latin1');
    const id = createHash('sha256').update(file).digest('hex');
    await put(page, `prototypes/${id}`, { html: '', file, filename: 'logo.final.svg', title: 'Logo', kind: 'file', created_at: new Date() });
    await put(page, 'sessions/k', { id: 'k', title: 'knip', path: '/c/knip', aoe_status: 'idle', state: 'idle', updated_at: new Date(),
      prototypes: [{ url: `/p/${id}`, title: 'Logo', kind: 'file', filename: 'logo.final.svg', at: new Date() }] });

    await page.goto('/app/#s-k');
    const [filePage] = await Promise.all([page.waitForEvent('popup'), page.getByRole('link', { name: 'Logo' }).click()]);
    const link = filePage.getByRole('link', { name: 'Download logo.final.svg' });
    const [download] = await Promise.all([filePage.waitForEvent('download'), link.click()]);
    expect(download.suggestedFilename()).toBe('logo.final.svg');
    expect(readFileSync(await download.path())).toEqual(file);
    await filePage.close();
    await page.request.delete(`${FIRESTORE}/prototypes/${id}`, { headers: admin });
  });

  test('a worker with a notification waiting to be seen is marked with a bell', async () => {
    await put(page, 'sessions/k', { id: 'k', title: 'knip', path: '/c/knip', aoe_status: 'idle', state: 'idle', updated_at: new Date(),
      message: { text: 'Finished the table', at: new Date() }, notified: true });
    await page.goto('/');
    const knip = page.locator('.card', { hasText: 'knip' });
    await expect(knip).toHaveClass(/notified/);
    await expect(knip.getByRole('img', { name: 'Notified' })).toBeVisible();
    await expect(page.locator('.card', { hasText: 'hamta' }).getByRole('img', { name: 'Notified' })).toHaveCount(0);
    await put(page, 'sessions/k', { id: 'k', title: 'knip', path: '/c/knip', aoe_status: 'idle', state: 'idle', updated_at: new Date(),
      message: { text: 'Finished the table', at: new Date() } });
    await expect(knip.getByRole('img', { name: 'Notified' })).toHaveCount(0);
    await expect(knip).not.toHaveClass(/notified/);
  });

  test("a worker counts its project's queued tasks", async () => {
    await put(page, 'tasks/q1', { project: 'knip', text: 'Count queued', status: 'queued', created_at: new Date() });
    await put(page, 'tasks/q2', { project: 'knip', text: 'Count queued again', status: 'queued', created_at: new Date() });
    await page.goto('/');
    await expect(page.locator('.card', { hasText: 'knip' }).getByRole('img', { name: 'Inbox, 2 queued' })).toHaveText('2');
    await expect(page.locator('.card', { hasText: 'hamta' }).locator('.qcount')).toHaveCount(0);
    for (const id of ['q1', 'q2']) {
      await put(page, `tasks/${id}`, { project: 'knip', text: 'Count queued', status: 'done', created_at: new Date(), done_at: new Date() });
    }
    await expect(page.locator('.card', { hasText: 'knip' }).locator('.qcount')).toHaveCount(0);
  });

  test("a worker shows its pushed commit's CI and links to the run", async () => {
    await put(page, 'sessions/k', { id: 'k', title: 'knip', path: '/c/knip', aoe_status: 'idle', state: 'idle', updated_at: new Date(),
      git: { branch: 'main', upstream: 'origin/main', unpushed: 0, dirty: 0,
        ci: { sha: '3f2a1c4e', workflow: 'Test and deploy', state: 'failure', url: 'https://github.com/o/knip/actions/runs/7' } } });
    await page.goto('/');
    const ci = page.locator('.card', { hasText: 'knip' }).getByLabel('Test and deploy failed');
    await expect(ci).toHaveText('CI');
    await expect(ci).toHaveClass(/ci-failure bad/);
    await page.locator('.card', { hasText: 'knip' }).click();
    const link = page.getByRole('link', { name: 'Test and deploy failed' });
    await expect(link).toHaveAttribute('href', 'https://github.com/o/knip/actions/runs/7');
    await expect(link).toHaveAttribute('target', '_blank');
  });

  test('a worker is cleared on its own and shows a new conversation', async () => {
    await page.setViewportSize({ width: 390, height: page.viewportSize()!.height });
    const git = { branch: 'main', upstream: 'origin/main', unpushed: 0, dirty: 0 };
    await put(page, 'sessions/k', { id: 'k', title: 'knip', path: '/c/knip', aoe_status: 'idle', state: 'idle', updated_at: new Date(), cleared: false, git });
    await page.goto('/app/#s-k');
    await passkeyOn(page);
    await expect(page.locator('.detail h2 .chip.idle')).toHaveText('idle');
    await expect(page.locator('.dhead .tag')).toHaveCount(0);
    await expect(page.locator('.reply.sent.none')).toHaveText('Nothing sent yet.');
    await page.getByRole('button', { name: 'Worker details and actions' }).click();
    await page.getByRole('menuitem', { name: 'Clear conversation' }).click();
    await expect(page.locator('.dhead .outcome')).toHaveText('Waiting for the laptop…');
    const cmd = (await list(page, 'commands')).find((c) => c.fields.type.stringValue === 'clear')!;
    expect(JSON.parse(cmd.fields.payload.stringValue)).toMatchObject({ type: 'clear', session: 'k' });

    await put(page, 'sessions/k', { id: 'k', title: 'knip', path: '/c/knip', aoe_status: 'idle', state: 'idle', updated_at: new Date(), cleared: true, git,
      prompt: { text: '/clear', at: new Date() } });
    await expect(page.locator('.reply.sent:not(.none)')).toHaveText('/clear');
    await expect(page.locator('.reply.pending')).toHaveCount(0);
    await page.getByRole('button', { name: 'Worker details and actions' }).click();
    await expect(page.getByRole('menuitem', { name: 'Clear conversation' })).toHaveCount(0);
    await page.goto('/');
    await expect(page.locator('.card', { hasText: 'knip' }).locator('.msg')).toHaveText('New conversation');
    await expect(page.locator('.card', { hasText: 'knip' }).locator('.tag')).toHaveCount(0);
    await expect(page.locator('.card', { hasText: 'hamta' }).getByText('New conversation')).toHaveCount(0);
    await page.setViewportSize({ width: 1024, height: page.viewportSize()!.height });
  });

  test('Clear and stop in the narrow menu sends one signed stop that clears', async () => {
    await page.setViewportSize({ width: 390, height: page.viewportSize()!.height });
    await put(page, 'sessions/c', { id: 'c', title: 'cleo', path: '/c/cleo', aoe_status: 'idle', state: 'idle', updated_at: new Date(), cleared: false });
    await page.goto('/app/#s-c');
    await passkeyOn(page);
    await page.getByRole('button', { name: 'Worker details and actions' }).click();
    await page.getByRole('menuitem', { name: 'Clear and stop' }).click();
    await expect(page.getByRole('menu')).toHaveCount(0);
    await expect(page.locator('.dhead .outcome')).toHaveText('Waiting for the laptop…');
    const sent = (await list(page, 'commands')).filter((c) => JSON.parse(c.fields.payload.stringValue).session === 'c');
    expect(sent).toHaveLength(1);
    expect(JSON.parse(sent[0].fields.payload.stringValue)).toMatchObject({ type: 'stop', session: 'c', clear: true });
    expect(sent[0].fields.grant).toBeDefined();

    await put(page, 'sessions/c', { id: 'c', title: 'cleo', path: '/c/cleo', aoe_status: 'idle', state: 'idle', updated_at: new Date(), cleared: true });
    await page.getByRole('button', { name: 'Worker details and actions' }).click();
    await expect(page.getByRole('menuitem', { name: 'Stop worker' })).toBeVisible();
    await expect(page.getByRole('menuitem', { name: 'Clear and stop' })).toHaveCount(0);
    await page.request.delete(`${FIRESTORE}/sessions/c`, { headers: admin });
    await page.setViewportSize({ width: 1024, height: page.viewportSize()!.height });
  });

  test('a wide header shows the suggested action tinted, then the other commands as icons, and its menu only the details', async () => {
    await put(page, 'sessions/wa', { id: 'wa', title: 'wide', path: '/c/wide', aoe_status: 'idle', state: 'idle', updated_at: new Date(), cleared: false });
    await page.goto('/app/#s-wa');
    await passkeyOn(page);
    const head = page.locator('.dhead');
    await head.getByRole('button', { name: 'Worker details and actions' }).click();
    await expect(head.getByRole('group', { name: 'Details' })).toContainText('/c/wide');
    await expect(head.getByRole('menuitem')).toHaveCount(0);
    await head.getByRole('button', { name: 'Worker details and actions' }).click();
    await expect(head.locator('button.suggest.danger')).toHaveAccessibleName('Clear and stop');
    await expect(head.locator('.wsep')).toBeVisible();
    for (const name of ['Clear conversation', 'Restart worker', 'Stop worker']) await expect(head.getByRole('button', { name, exact: true })).toBeVisible();
    await head.getByRole('button', { name: 'Restart worker' }).click();
    await expect(head.locator('.outcome')).toHaveText('Waiting for the laptop…');
    const sent = (await list(page, 'commands')).filter((c) => JSON.parse(c.fields.payload.stringValue).session === 'wa');
    expect(sent.map((c) => JSON.parse(c.fields.payload.stringValue))).toEqual([expect.objectContaining({ type: 'restart', session: 'wa' })]);

    await page.setViewportSize({ width: 390, height: page.viewportSize()!.height });
    await expect(head.getByRole('button', { name: 'Restart worker' })).toHaveCount(0);
    await expect(head.locator('.wsep')).toBeHidden();
    await expect(head.locator('button.suggest')).toBeVisible();
    await head.getByRole('button', { name: 'Worker details and actions' }).click();
    await expect(head.getByRole('menuitem', { name: 'Restart worker' })).toBeVisible();
    await expect(head.getByRole('group', { name: 'Details' })).toContainText('/c/wide');
    await head.getByRole('button', { name: 'Worker details and actions' }).click();
    await page.setViewportSize({ width: 1024, height: page.viewportSize()!.height });
    await page.request.delete(`${FIRESTORE}/sessions/wa`, { headers: admin });
  });

  test('the quick action beside the inbox clears and stops a finished worker in one tap', async () => {
    await put(page, 'sessions/f', { id: 'f', title: 'fini', path: '/c/fini', aoe_status: 'idle', state: 'unpushed', updated_at: new Date(), cleared: false });
    await page.goto('/app/#s-f');
    await passkeyOn(page);
    await page.getByRole('button', { name: 'Clear and stop' }).click();
    await expect(page.locator('.dhead .outcome')).toHaveText('Waiting for the laptop…');
    const sent = (await list(page, 'commands')).filter((c) => JSON.parse(c.fields.payload.stringValue).session === 'f');
    expect(sent).toHaveLength(1);
    expect(JSON.parse(sent[0].fields.payload.stringValue)).toMatchObject({ type: 'stop', session: 'f', clear: true });

    await put(page, 'sessions/f', { id: 'f', title: 'fini', path: '/c/fini', aoe_status: 'stopped', state: 'unpushed', updated_at: new Date(), cleared: true });
    await expect(page.getByRole('button', { name: 'Start', exact: true })).toBeVisible();
    await expect(page.getByRole('button', { name: 'Clear and stop' })).toHaveCount(0);
    await put(page, 'sessions/f', { id: 'f', title: 'fini', path: '/c/fini', aoe_status: 'running', state: 'working', updated_at: new Date(), cleared: false });
    await expect(page.getByRole('button', { name: 'Start', exact: true })).toHaveCount(0);
    await page.request.delete(`${FIRESTORE}/sessions/f`, { headers: admin });
  });

  test('a free worker shows its next ready task above the current one, with a send button that clears only a conversation', async () => {
    await put(page, 'sessions/n', { id: 'n', title: 'nesto', path: '/c/nesto', aoe_status: 'idle', state: 'unpushed', updated_at: new Date(), cleared: false });
    await put(page, 'projects/nesto', { name: 'nesto', path: '/c/nesto', session_id: 'n', free: true, busy: '' });
    await put(page, 'tasks/next', { project: 'nesto', text: 'Flag unused types', status: 'queued', created_at: new Date() });
    await page.goto('/app/#s-n');
    await passkeyOn(page);
    const pair = page.locator('.nownext');
    await expect(pair.locator('.nnrow').first()).toContainText('Flag unused types');
    await expect(page.locator('.dhead').getByRole('button', { name: /Clear and send/ })).toHaveCount(0);
    await pair.getByRole('button', { name: 'Clear and send', exact: true }).click();
    const dispatches = async () => (await list(page, 'commands')).filter((c) => c.fields.type.stringValue === 'dispatch' && JSON.parse(c.fields.payload.stringValue).task === 'next');
    await expect.poll(async () => (await dispatches()).length).toBe(1);
    const [cmd] = await dispatches();
    expect(JSON.parse(cmd.fields.payload.stringValue)).toMatchObject({ type: 'dispatch', project: 'nesto', task: 'next', text: 'Flag unused types', clear: true });
    expect(cmd.fields.grant).toBeDefined();
    await put(page, `commands/${cmd.name.split('/').pop()}`, { ...plain(cmd.fields), status: 'done' });
    await expect(pair.getByRole('status')).toHaveText('Sent');
    await page.request.delete(`${FIRESTORE}/${cmd.name.split('/documents/')[1]}`, { headers: admin });

    // A cleared or stopped worker shows its next task too, sent without a clear.
    await put(page, 'sessions/n', { id: 'n', title: 'nesto', path: '/c/nesto', aoe_status: 'idle', state: 'idle', updated_at: new Date(), cleared: true });
    await expect(pair.getByRole('button', { name: 'Send', exact: true })).toBeVisible();
    await expect(pair.locator('button.send .ico.broom')).toHaveCount(0);
    await put(page, 'sessions/n', { id: 'n', title: 'nesto', path: '/c/nesto', aoe_status: 'stopped', state: 'idle', updated_at: new Date(), cleared: true });
    await expect(page.getByRole('button', { name: 'Start', exact: true })).toBeVisible();
    await pair.getByRole('button', { name: 'Send', exact: true }).click();
    await expect.poll(async () => (await dispatches()).length).toBe(1);
    const [plainSend] = await dispatches();
    expect(JSON.parse(plainSend.fields.payload.stringValue)).toMatchObject({ type: 'dispatch', task: 'next', clear: false });
    await page.request.delete(`${FIRESTORE}/${plainSend.name.split('/documents/')[1]}`, { headers: admin });
    await page.request.delete(`${FIRESTORE}/tasks/next`, { headers: admin });
    await expect(page.locator('.nownext')).toHaveCount(0);
    await put(page, 'sessions/n', { id: 'n', title: 'nesto', path: '/c/nesto', aoe_status: 'idle', state: 'unpushed', updated_at: new Date(), cleared: false });
    await expect(page.getByRole('button', { name: 'Clear and stop' })).toBeVisible();
    await page.request.delete(`${FIRESTORE}/projects/nesto`, { headers: admin });
    await page.request.delete(`${FIRESTORE}/sessions/n`, { headers: admin });
  });

  test('a long current task clamps to three lines and expands on tap, while a short one stays plain', async () => {
    const longText = [
      'Audit every verification step that fires and causes retakes or adds latency to quiz generation.',
      '',
      'Propose a lightweight audit loop that improves initial output quality without bloating prompts or context windows, and check actual recent runs.',
    ].join('\n');
    await put(page, 'sessions/tl', { id: 'tl', title: 'popq', path: '/c/popq', aoe_status: 'idle', state: 'idle', updated_at: new Date(), cleared: false });
    await put(page, 'projects/popq', { name: 'popq', path: '/c/popq', session_id: 'tl', free: true, busy: '' });
    await put(page, 'tasks/tl-next', { project: 'popq', text: 'Create text formatter helper', status: 'queued', created_at: new Date() });
    await put(page, 'tasks/tl-cur', { project: 'popq', text: longText, status: 'dispatched', session_id: 'tl', created_at: new Date(Date.now() - 5 * 60_000), dispatched_at: new Date(Date.now() - 2 * 60_000) });
    await page.goto('/app/#s-tl');

    const pair = page.locator('.nownext');
    await expect(pair.locator('.nnrow.nnnext')).toContainText('Create text formatter helper');
    const taskRow = pair.locator('.nnrow.nntask');
    await expect(taskRow).toContainText('Audit every verification step');
    const showFull = taskRow.getByRole('button', { name: 'Show full task' });
    await expect(showFull).toBeVisible();
    const clampedHeight = await taskRow.locator('.nnbody').evaluate((el) => el.clientHeight);
    await showFull.click();
    const showLess = taskRow.getByRole('button', { name: 'Show less' });
    await expect(showLess).toBeVisible();
    const expandedHeight = await taskRow.locator('.nnbody').evaluate((el) => el.clientHeight);
    expect(expandedHeight).toBeGreaterThan(clampedHeight);
    await showLess.click();
    await expect(showFull).toBeVisible();

    // Without a next task, the current task still uses the same card; a short task needs no toggle.
    await page.request.delete(`${FIRESTORE}/tasks/tl-next`, { headers: admin });
    await put(page, 'tasks/tl-cur', { project: 'popq', text: 'Fix reconnect loop', status: 'dispatched', session_id: 'tl', created_at: new Date(Date.now() - 5 * 60_000), dispatched_at: new Date(Date.now() - 2 * 60_000) });
    await expect(pair.locator('.nnrow.nnnext')).toHaveCount(0);
    await expect(taskRow).toContainText('Fix reconnect loop');
    await expect(taskRow.locator('.nnmore')).toBeHidden();

    await page.request.delete(`${FIRESTORE}/tasks/tl-cur`, { headers: admin });
    await page.request.delete(`${FIRESTORE}/projects/popq`, { headers: admin });
    await page.request.delete(`${FIRESTORE}/sessions/tl`, { headers: admin });
  });

  test("a worker's question is answered from the phone", async () => {
    const asking = {
      id: 'q', title: 'quiz', path: '/c/quiz', aoe_status: 'waiting', state: 'needs_input', updated_at: new Date(),
      question: { id: 'toolu_1', at: new Date(), items: [
        { question: 'Which colour?', header: 'Colour', multi_select: false, options: [{ label: 'Red', description: 'warm' }, { label: 'Blue', description: 'cool' }] },
        { question: 'Which pets?', header: 'Pets', multi_select: true, options: [{ label: 'Cat', description: '' }, { label: 'Dog', description: '' }] },
      ] },
    };
    await put(page, 'sessions/q', asking);
    await page.goto('/');
    await expect(page.locator('.card', { hasText: 'quiz' }).locator('.msg')).toHaveText('Asks: Which colour? · Which pets?');
    await page.locator('.card', { hasText: 'quiz' }).click();
    await passkeyOn(page);
    const send = page.getByRole('button', { name: 'Send answers' });
    await expect(send).toBeDisabled();
    await page.getByLabel('Blue').check();
    await expect(send).toBeDisabled();
    await page.getByLabel('Cat').check();
    await page.getByLabel('Own answer: Which pets?').fill('a fish');
    // A redraw keeps the picks made so far.
    await put(page, 'sessions/q', { ...asking, updated_at: new Date() });
    await expect(page.getByLabel('Blue')).toBeChecked();
    await send.click();
    await expect(page.locator('.qcard .outcome')).toHaveText('Waiting for the laptop…');
    const cmd = (await list(page, 'commands')).find((c) => c.fields.type.stringValue === 'answer')!;
    expect(JSON.parse(cmd.fields.payload.stringValue)).toMatchObject({
      type: 'answer', session: 'q', question: 'toolu_1',
      text: 'My answers to your questions:\n- Which colour? Blue\n- Which pets? Cat; a fish',
    });
    await put(page, `commands/${cmd.name.split('/').pop()}`, { ...plain(cmd.fields), status: 'done' });
    await expect(page.locator('.qcard .outcome')).toHaveText('Sent');

    const { question, ...answered } = asking;
    await put(page, 'sessions/q', { ...answered, aoe_status: 'running', state: 'working' });
    await expect(page.locator('.qcard')).toHaveCount(0);
  });

  test('opening the whole conversation keeps the latest messages in view', async () => {
    const viewport = page.viewportSize()!;
    await page.setViewportSize({ width: viewport.width, height: 400 });
    await put(page, 'sessions/w', { id: 'w', title: 'wide', path: '/c/wide', aoe_status: 'idle', state: 'idle', updated_at: new Date(),
      prompt: { text: 'Last ask', at: new Date() }, message: { text: 'Last answer', at: new Date() }, latest: 'r1' });
    await page.goto('/app/#s-w');
    const fromBottom = () => page.evaluate(() => document.documentElement.scrollHeight - window.scrollY);
    await page.evaluate(() => window.scrollTo(0, document.documentElement.scrollHeight));
    const before = await fromBottom();
    // A dispatched click, unlike a pointer click, does not scroll the button into view first.
    await page.getByRole('button', { name: 'Whole conversation' }).dispatchEvent('click');
    await expect.poll(async () => (await list(page, 'history')).length).toBe(1);
    const asked = (await get(page, 'history/w')).requested_at.timestampValue;
    const at = new Date();
    const entries = Array.from({ length: 30 }, (_, i) => ({ kind: i % 2 ? 'reply' : 'prompt', text: `Message ${i}`, at }));
    await put(page, 'history/w', { requested_at: new Date(asked), served_at: new Date(asked), truncated: false,
      entries: [...entries, { kind: 'prompt', text: 'Last ask', at }, { kind: 'reply', text: 'Last answer', at }] });
    await expect(page.getByText('Message 0', { exact: true })).toBeAttached();
    expect(await fromBottom()).toBe(before);
    await page.getByText('Message 15', { exact: true }).evaluate((el) => el.scrollIntoView({ block: 'center' }));
    const less = page.getByRole('button', { name: 'Latest only' });
    await expect(less).toBeInViewport();
    // A dispatched click keeps the scroll position the user closed it from.
    await less.dispatchEvent('click');
    await expect.poll(async () => (await list(page, 'history')).length).toBe(0);
    await expect(page.getByRole('button', { name: 'Whole conversation' })).toBeInViewport();
    await expect(page.getByText('Last ask', { exact: true })).toBeInViewport();
    await page.setViewportSize(viewport);
  });

  test("a worker's whole conversation is read from the laptop only while it is open", async () => {
    const worker = { id: 'w', title: 'wide', path: '/c/wide', aoe_status: 'idle', state: 'idle', updated_at: new Date(),
      prompt: { text: 'Second ask', at: new Date() }, message: { text: 'Second answer', at: new Date() }, latest: 'r2' };
    await put(page, 'sessions/w', worker);
    await page.goto('/app/#s-w');
    await page.getByRole('button', { name: 'Whole conversation' }).click();
    await expect(page.getByText('Reading the conversation on the laptop…')).toBeVisible();
    await expect.poll(async () => (await list(page, 'history')).length).toBe(1);
    const asked = (await get(page, 'history/w')).requested_at.timestampValue;

    // The laptop answers by copying the request time it served.
    const at = new Date();
    await put(page, 'history/w', { requested_at: new Date(asked), served_at: new Date(asked), truncated: false, entries: [
      { kind: 'prompt', text: 'First ask', at },
      { kind: 'reply', text: 'Looking.', at },
      { kind: 'tool', tool: 'Bash', text: 'make test', at },
      { kind: 'tool', tool: 'Edit', text: 'main.go', at },
      { kind: 'reply', text: 'First **answer**', at },
      { kind: 'prompt', text: 'Second ask', at },
      { kind: 'reply', text: 'Second answer', at },
    ] });
    const convo = page.locator('.detail .convo').first();
    await expect(convo.locator('.reply.sent')).toHaveText(['First ask', 'Second ask']);
    await expect(convo.locator('.reply:not(.sent)')).toHaveText(['Looking.', 'First answer', 'Second answer']);
    await expect(convo.locator('.who')).toHaveText([/^You/, /^wide/, /^You/, /^wide/]);
    const tools = convo.locator('details.tools');
    await expect(tools.locator('summary')).toHaveText('2 tool calls');
    await tools.locator('summary').click();
    await expect(tools.locator('li')).toHaveText(['Bash make test', 'Edit main.go']);

    // A new reply asks the laptop again.
    await put(page, 'sessions/w', { ...worker, message: { text: 'Third answer', at: new Date() }, latest: 'r3' });
    await expect.poll(async () => (await get(page, 'history/w')).requested_at.timestampValue).not.toBe(asked);

    await page.getByRole('button', { name: 'Latest only' }).click();
    await expect(page.getByRole('button', { name: 'Whole conversation' })).toBeVisible();
    await expect.poll(async () => (await list(page, 'history')).length).toBe(0);
    await expect(convo.locator('.reply:not(.sent)')).toHaveText('Third answer');
  });

  test('a working session shows live progress on the board and in its conversation', async () => {
    const t0 = new Date(Date.now() - 120_000);
    const t1 = new Date(Date.now() - 60_000);
    const t2 = new Date(Date.now() - 30_000);
    const base = {
      id: 'g', title: 'gemi', path: '/c/gemi', tool: 'antigravity', model: 'Gemini 4 Neon (High)',
      aoe_status: 'running', state: 'working', updated_at: new Date(),
      prompt: { id: '0', text: 'Hold caffeinate across restart', at: t0 },
    };
    await put(page, 'sessions/g', {
      ...base,
      progress: {
        tool: 'run_command',
        detail: 'Run full test suite',
        thinking: 'Executing the full suite to verify sleep assertions across restarts.',
        steps: [
          { title: 'Add sleep assertion', status: 'done' },
          { title: 'Run full test suite', status: 'in_progress' },
          { title: 'Restart agent', status: 'pending' },
        ],
        at: t1,
      },
    });
    await page.goto('/app/');
    const card = page.locator('.card', { hasText: 'gemi' });
    await expect(card.locator('.msg.progline')).toHaveText('2/3 · Run full test suite');

    await card.click();
    const pending = page.locator('.reply.pending.prog');
    await expect(pending.locator('.pstep')).toHaveCount(3);
    await expect(pending.locator('.pstep.in_progress')).toContainText('Run full test suite');
    await expect(pending.locator('.pstep.pending')).toHaveCSS('flex-direction', 'row');
    const stepFonts = await pending.evaluate((el) => ({
      done: getComputedStyle(el.querySelector('.pstep.done')!).fontFamily,
      pending: getComputedStyle(el.querySelector('.pstep.pending')!).fontFamily,
      thinking: getComputedStyle(el.querySelector('.pthink')!).fontFamily,
    }));
    expect(stepFonts.pending).toBe(stepFonts.done);
    expect(stepFonts.thinking).toBe(stepFonts.done);
    await expect(pending.locator('.pthink')).toHaveText('Executing the full suite to verify sleep assertions across restarts.');
    await expect(pending.locator('.ptool')).toHaveText('Running · Run full test suite');

    // Once a mid-turn reply arrives, it shows in the reply bubble with live progress underneath.
    await put(page, 'sessions/g', {
      ...base,
      message: { id: '5', text: 'Added assertions; running `make test`.', at: t1 },
      progress: {
        tool: 'run_command',
        detail: 'Run full test suite',
        steps: [
          { title: 'Add sleep assertion', status: 'done' },
          { title: 'Run full test suite', status: 'in_progress' },
          { title: 'Restart agent', status: 'pending' },
        ],
        at: t2,
      },
    });
    await expect(page.locator('.convo .reply:not(.sent):not(.pending)')).toContainText('Added assertions; running make test.');
    await expect(page.locator('.convo .progstrip .ptool')).toHaveText('Running · Run full test suite');

    // Finishing clears the progress strip and shows the final reply on the board.
    await put(page, 'sessions/g', {
      ...base,
      aoe_status: 'idle', state: 'idle',
      message: { id: '9', text: 'Done and verified.', at: new Date() },
    });
    await expect(page.locator('.convo .progstrip')).toHaveCount(0);
    await expect(page.locator('.convo .reply:not(.sent)')).toHaveText('Done and verified.');
    await page.goto('/app/');
    await expect(page.locator('.card', { hasText: 'gemi' }).locator('.msg')).toHaveText('Done and verified.');

    await page.request.delete(`${FIRESTORE}/sessions/g`, { headers: admin });
  });

  test('unsent text in tasks, replies, edits, dismissals, and questions survives leaving and reload', async () => {
    await put(page, 'tasks/draft-edit', { project: 'knip', text: 'Original task', status: 'queued', created_at: new Date() });
    await put(page, 'ideas/draft-idea', {
      project: 'knip', task: 'run', lens: 'reuse', title: 'Merge helpers', why: 'Duplicate logic',
      refs: ['app.js:1'], prompt: 'Merge them', status: 'open', created_at: new Date(),
    });
    await put(page, 'sessions/dq', {
      id: 'dq', title: 'dquiz', path: '/c/dquiz', aoe_status: 'waiting', state: 'needs_input', updated_at: new Date(),
      question: { id: 'toolu_draft', at: new Date(), items: [
        { question: 'Which format?', header: 'Format', multi_select: false, options: [{ label: 'JSON', description: '' }, { label: 'YAML', description: '' }] },
      ] },
    });

    // Type a reply on hamta, leave for knip (cleared task box), and type there too.
    await setCleared(page, true);
    await page.goto('/app/#s-h');
    await page.locator('#reply-h').fill('Include archived rows too');
    await page.goto('/app/#s-k');
    await page.locator('#reply-k').fill('Add draft support');

    // Type a new task with a screenshot and close the sheet without adding it.
    await page.locator('.hpage').getByRole('button', { name: 'New task' }).click();
    const compose = page.getByRole('dialog', { name: 'New task' });
    await page.locator('#task-text').fill('Ship draft persistence');
    await compose.getByLabel('Attach images').setInputFiles({ name: 'shot.png', mimeType: 'image/png', buffer: PNG });
    await expect(compose.locator('form.add .thumb img')).toHaveCount(1);
    await compose.getByRole('button', { name: 'Close' }).click();
    await expect(compose).toBeHidden();

    // Start editing a task (with a new screenshot) and writing an idea dismissal note, then close the inbox.
    await page.goto('/app/#inbox');
    const inbox = page.getByRole('dialog', { name: 'Inbox' });
    const card = inbox.locator('.task:not(.idea)', { hasText: 'Original task' });
    await card.getByRole('button', { name: /More actions/ }).click();
    await card.getByRole('menuitem', { name: /Edit task/ }).click();
    await inbox.locator('#edit-draft-edit').fill('Original task with details');
    await inbox.locator('form.composer.edit').getByLabel('Attach images').setInputFiles({ name: 'edit.png', mimeType: 'image/png', buffer: PNG2 });
    await expect(inbox.locator('form.composer.edit .thumb img')).toHaveCount(1);
    const idea = inbox.locator('.task.idea', { hasText: 'Merge helpers' });
    await idea.getByRole('button', { name: /More actions/ }).click();
    await idea.getByRole('menuitem', { name: 'Dismiss' }).click();
    await inbox.locator('#dismiss-draft-idea').fill('Already merged');
    await inbox.getByRole('button', { name: 'Close' }).click();

    // Type an own answer on a worker question.
    await page.goto('/app/#s-dq');
    await page.getByLabel('Own answer: Which format?').fill('TOML');

    // Reload the app and verify every draft is restored on its screen.
    await page.reload();
    await expect(page.getByLabel('Own answer: Which format?')).toHaveValue('TOML');
    await page.getByLabel('JSON').check();
    await expect(page.getByLabel('Own answer: Which format?')).toHaveValue('');

    await page.goto('/app/#s-h');
    await expect(page.locator('#reply-h')).toHaveValue('Include archived rows too');
    await page.locator('#reply-h').fill('');

    await page.goto('/app/#s-k');
    await expect(page.locator('#reply-k')).toHaveValue('Add draft support');
    await page.locator('#reply-k').fill('');

    await page.locator('.hpage').getByRole('button', { name: 'New task' }).click();
    await expect(page.locator('#task-text')).toHaveValue('Ship draft persistence');
    await expect(compose.locator('form.add .thumb img')).toHaveCount(1);
    await compose.getByRole('button', { name: 'Remove image 1' }).click();
    await expect(compose.locator('form.add .thumb')).toHaveCount(0);
    await page.locator('#task-text').fill('');
    await compose.getByRole('button', { name: 'Close' }).click();

    await page.goto('/app/#inbox');
    await card.getByRole('button', { name: /More actions/ }).click();
    await card.getByRole('menuitem', { name: /Edit task/ }).click();
    await expect(inbox.locator('#edit-draft-edit')).toHaveValue('Original task with details');
    await expect(inbox.locator('form.composer.edit .thumb img')).toHaveCount(1);
    await inbox.locator('form.composer.edit').getByRole('button', { name: 'Cancel' }).click();
    await card.getByRole('button', { name: /More actions/ }).click();
    await card.getByRole('menuitem', { name: /Edit task/ }).click();
    await expect(inbox.locator('#edit-draft-edit')).toHaveValue('Original task');
    await expect(inbox.locator('form.composer.edit .thumb')).toHaveCount(0);
    await inbox.locator('form.composer.edit').getByRole('button', { name: 'Cancel' }).click();

    await idea.getByRole('button', { name: /More actions/ }).click();
    await idea.getByRole('menuitem', { name: 'Dismiss' }).click();
    await expect(inbox.locator('#dismiss-draft-idea')).toHaveValue('Already merged');
    await idea.locator('form.dismiss').getByRole('button', { name: 'Cancel' }).click();
    await idea.getByRole('button', { name: /More actions/ }).click();
    await idea.getByRole('menuitem', { name: 'Dismiss' }).click();
    await expect(inbox.locator('#dismiss-draft-idea')).toHaveValue('');
    await idea.locator('form.dismiss').getByRole('button', { name: 'Cancel' }).click();

    // Reloading after clearing/cancelling leaves every input empty.
    await page.reload();
    await page.goto('/app/#s-h');
    await expect(page.locator('#reply-h')).toHaveValue('');
    await page.goto('/app/#s-dq');
    await expect(page.getByLabel('Own answer: Which format?')).toHaveValue('');

    await page.request.delete(`${FIRESTORE}/tasks/draft-edit`, { headers: admin });
    await page.request.delete(`${FIRESTORE}/ideas/draft-idea`, { headers: admin });
    await page.request.delete(`${FIRESTORE}/sessions/dq`, { headers: admin });
  });

  test('the status popover checks the deployed revision on tap and reloads when another is deployed', async () => {
    const deployed = (await (await page.request.get('/version')).json()).revision;
    let checks = 0;
    // context.route also sees the request when the service worker makes it.
    await page.context().route('**/version', (route) => { checks++; return route.fallback(); });
    try {
      await page.goto('/');
      await expect(page.locator('footer.foot')).toHaveCount(0);
      await page.locator('#usage').click();
      const pop = page.getByRole('dialog', { name: 'Status and usage' });
      const rev = pop.locator('#rev');
      await expect(rev).toHaveText(deployed);
      await page.evaluate(() => document.dispatchEvent(new Event('visibilitychange')));
      expect(checks).toBe(0);

      await rev.click();
      await expect.poll(() => checks).toBe(1);
      await expect(rev).toBeEnabled();
      await expect(rev).not.toHaveClass(/stale/);
      await expect(rev).toHaveText(deployed);

      await page.context().unroute('**/version');
      await page.context().route('**/version', (route) => route.fulfill({ json: { revision: 'f00dfee' } }));
      await rev.click();
      await expect(rev).toHaveClass(/stale/);
      await page.evaluate(() => caches.open('peyk-old').then((c) => c.put('/x', new Response('x'))));

      await page.context().unroute('**/version');
      await Promise.all([page.waitForEvent('load'), rev.click()]);
      await page.locator('#usage').click();
      await expect(pop.locator('#rev')).not.toHaveClass(/stale/);
      expect(await page.evaluate(() => caches.has('peyk-old'))).toBe(false);
      await page.keyboard.press('Escape');
    } finally {
      await page.context().unroute('**/version');
    }
  });
});

// Strips Firestore's typed values back to plain ones for a rewrite.
function plain(fields: Record<string, any>): Record<string, Value> {
  const out: Record<string, Value> = {};
  for (const [k, v] of Object.entries(fields)) {
    if ('stringValue' in v) out[k] = v.stringValue;
    else if ('timestampValue' in v) out[k] = new Date(v.timestampValue);
    else if ('booleanValue' in v) out[k] = v.booleanValue;
  }
  return out;
}

// An icon on a home screen has no browser chrome behind it, so a launch with no
// signal must reach the app rather than the browser's error page. Data is never
// cached — only this honest stand-in for it.
test('opens with no signal and says so', async ({ browser }) => {
  const context = await browser.newContext();
  const page = await context.newPage();

  await page.goto('/');
  await page.evaluate(() => navigator.serviceWorker.ready);

  await context.setOffline(true);
  await page.reload();

  await expect(page.getByRole('heading', { name: 'Offline' })).toBeVisible();

  await context.close();
});
