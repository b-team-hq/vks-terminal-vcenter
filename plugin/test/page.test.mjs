// © Broadcom. All Rights Reserved.
// The term "Broadcom" refers to Broadcom Inc. and/or its subsidiaries.
// SPDX-License-Identifier: Apache-2.0

// Tests of the built page (dist/) in a real browser. The vSphere Client SDK, the server's API and
// the shell are made up, so that each test can delay, refuse or drop what it likes. Nothing leaves
// the browser.
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { after, before, test } from 'node:test';
import { setTimeout as sleep } from 'node:timers/promises';
import { chromium } from 'playwright-core';

const ORIGIN = 'http://vks.test';
const dist = new URL('../dist/', import.meta.url);
const types = { html: 'text/html', js: 'text/javascript', css: 'text/css', png: 'image/png' };
let browser;

before(async () => {
  const executablePath = process.env.CHROME;
  // Without WebGL the terminal's text is in the page, where the tests can read it.
  const args = ['--disable-3d-apis'];
  browser = await chromium.launch(executablePath ? { executablePath, args } : { channel: 'chrome', args });
});
after(() => browser?.close());

/**
 * Opens the page with a made-up server. `api` holds the answers by path, each [status, body] or a
 * function that returns one; every path has a working default. `shells` are the terminal
 * connections, newest last, each with the bytes it got in `typed`. A connection opens at once,
 * unless `hold` is set: then it waits for open().
 */
async function open(t, { api = {}, signedIn = true, size = { width: 900, height: 600 } } = {}) {
  const context = await browser.newContext({ viewport: size });
  t.after(() => context.close());
  const page = await context.newPage();
  page.setDefaultTimeout(5000);
  const errors = [];
  page.on('pageerror', (e) => errors.push(e));
  t.after(() => assert.deepEqual(errors, []));

  const s = { page, api, shells: [], calls: [], hold: false, signedIn };
  const info = () => [200, { user: 'u@test', signedIn: s.signedIn, pod: 'toolbox-u', version: 'test', ...(s.signedIn && { expires: '2030-01-01T00:00:00Z' }) }];
  const defaults = {
    session: info,
    signin: () => ((s.signedIn = true), info()),
    signout: () => ((s.signedIn = false), info()),
    'toolbox/delete': info,
    ticket: () => [200, { ticket: 'one' }],
  };
  await page.route('**/*', async (route) => {
    const path = new URL(route.request().url()).pathname.slice(1);
    if (path === 'api/ui/htmlClientSdk.js') {
      const body = `window.htmlClientSdk = { initialize: (f) => f(), app: { getSessionInfo: (f) => f({ sessionToken: 'made-up' }) } };`;
      return route.fulfill({ contentType: types.js, body });
    }
    if (path.startsWith('api/')) {
      const name = path.slice(4);
      s.calls.push(name);
      const answer = s.api[name] ?? defaults[name];
      const out = await (typeof answer === 'function' ? answer() : answer);
      if (!out) {
        return route.abort();
      }
      return route.fulfill({ status: out[0], json: out[1] });
    }
    const file = path || 'index.html';
    return route.fulfill({ contentType: types[file.split('.').pop()], body: readFileSync(new URL(file, dist)) });
  });
  await page.routeWebSocket(/api\/terminal/, (ws) => {
    const shell = {
      typed: '',
      url: ws.url(),
      say: (m) => ws.send(JSON.stringify(m)),
      print: (text) => ws.send(Buffer.from(text)),
      open: () => shell.say({ type: 'open' }),
      drop: () => ws.close(),
    };
    ws.onMessage((m) => (shell.typed += m.toString()));
    s.shells.push(shell);
    if (!s.hold) {
      shell.open();
    }
  });
  await page.goto(`${ORIGIN}/`, { timeout: 30_000 });
  return s;
}

const status = (page) => page.locator('#status');
const NOT_SENT = 'what you type is not sent';
/** Waits until ok() holds. */
async function until(ok, what) {
  for (let i = 0; i < 100; i++) {
    if (await ok()) {
      return;
    }
    await sleep(50);
  }
  assert.fail(`timed out: ${what}`);
}
/** Waits until the page sends what is typed: a key typed now reaches the newest shell. */
async function taking(s) {
  const shell = s.shells.at(-1);
  for (let i = 0; i < 40; i++) {
    await s.page.keyboard.type('.');
    await sleep(50);
    if (shell.typed.endsWith('.')) {
      shell.typed = '';
      return;
    }
  }
  assert.fail('the page never took input');
}
/** A terminal that is open, has the focus, and takes input. */
async function connected(t, options) {
  const s = await open(t, options);
  await until(() => s.shells.length === 1, 'the terminal');
  await s.page.locator('.xterm-helper-textarea').focus();
  await taking(s);
  return s;
}

test('what is typed while reconnecting is dropped, said so, and never sent later', async (t) => {
  const s = await connected(t);
  await s.page.keyboard.type('a');
  await until(() => s.shells[0].typed === 'a', 'a typed');
  s.hold = true;
  await s.page.setViewportSize({ width: 700, height: 500 });
  await until(() => s.shells.length === 2, 'the reconnection');
  await s.page.keyboard.type('kubectl delete ');
  await status(s.page).filter({ hasText: NOT_SENT }).waitFor();
  s.shells[1].open();
  // The notice goes once the terminal takes input again.
  await until(async () => !(await status(s.page).innerText()).includes(NOT_SENT), 'the notice gone');
  await s.page.keyboard.type('ok');
  await until(() => s.shells[1].typed === 'ok', 'ok typed');
  assert.equal(s.shells[0].typed, 'a');
});

test('the end of a word typed through a reconnection does not reach the shell', async (t) => {
  const s = await connected(t);
  s.hold = true;
  await s.page.setViewportSize({ width: 700, height: 500 });
  await until(() => s.shells.length === 2, 'the reconnection');
  s.shells[1].open();
  // Typed right after the shell is back: the pod would hold it for the shell.
  await s.page.keyboard.type('pod\n');
  await sleep(700);
  assert.equal(s.shells[1].typed, '');
  await s.page.keyboard.type('ok');
  await until(() => s.shells[1].typed === 'ok', 'ok typed');
});

test('a paste while not connected is dropped too', async (t) => {
  const s = await connected(t);
  s.shells[0].say({ type: 'exit', text: 'The shell ended.' });
  await status(s.page).filter({ hasText: 'The shell ended.' }).waitFor();
  await s.page.evaluate(() => {
    const clipboardData = new DataTransfer();
    clipboardData.setData('text/plain', 'pasted');
    document.querySelector('.xterm-helper-textarea').dispatchEvent(new ClipboardEvent('paste', { clipboardData, bubbles: true, cancelable: true }));
  });
  await sleep(200);
  assert.equal(s.shells[0].typed, '');
  // The reason the terminal ended stays in the status line.
  assert.equal(await status(s.page).innerText(), 'The shell ended.');
});

test('a dropped connection reconnects, back to taking input', async (t) => {
  const s = await connected(t);
  s.shells[0].drop();
  await until(() => s.shells.length === 2, 'the reconnection');
  await taking(s);
});

test('the terminal follows the window both ways', async (t) => {
  const s = await connected(t);
  const cols = (shell) => Number(new URL(shell.url).searchParams.get('cols'));
  await s.page.setViewportSize({ width: 600, height: 400 });
  await until(() => s.shells.length === 2, 'smaller');
  assert.ok(cols(s.shells[1]) < cols(s.shells[0]), `${cols(s.shells[1])} < ${cols(s.shells[0])}`);
  await s.page.setViewportSize({ width: 1000, height: 700 });
  await until(() => s.shells.length === 3, 'larger');
  assert.ok(cols(s.shells[2]) > cols(s.shells[1]), `${cols(s.shells[2])} > ${cols(s.shells[1])}`);
  await sleep(700);
  assert.equal(s.shells.length, 3);
});
