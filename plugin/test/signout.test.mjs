// © Broadcom. All Rights Reserved.
// The term "Broadcom" refers to Broadcom Inc. and/or its subsidiaries.
// SPDX-License-Identifier: Apache-2.0

// Tests of Sign out and delete toolbox on the built page (dist/), in a real browser. The vSphere
// Client SDK, the server's API and the shell are made up. Nothing leaves the browser.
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
 * Opens the page, signed in, with a made-up server whose answers `api` may replace, by path. `calls`
 * are the API paths called, in order; `shells` the terminal connections, newest last.
 */
async function open(t, api = {}) {
  const context = await browser.newContext({ viewport: { width: 900, height: 600 } });
  t.after(() => context.close());
  const page = await context.newPage();
  page.setDefaultTimeout(5000);
  const errors = [];
  page.on('pageerror', (e) => errors.push(e));
  t.after(() => assert.deepEqual(errors, []));

  const s = { page, api, calls: [], shells: [], signedIn: true };
  const info = () => [200, { user: 'u@test', signedIn: s.signedIn, pod: 'toolbox-u', version: 'test', ...(s.signedIn && { expires: '2030-01-01T00:00:00Z' }) }];
  const defaults = {
    session: info,
    signin: () => ((s.signedIn = true), info()),
    signout: () => ((s.signedIn = false), info()),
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
      const out = await (s.api[name] ?? defaults[name])();
      return route.fulfill({ status: out[0], json: out[1] });
    }
    const file = path || 'index.html';
    return route.fulfill({ contentType: types[file.split('.').pop()], body: readFileSync(new URL(file, dist)) });
  });
  await page.routeWebSocket(/api\/terminal/, (ws) => {
    const shell = {
      say: (m) => ws.send(JSON.stringify(m)),
      print: (text) => ws.send(Buffer.from(text)),
    };
    s.shells.push(shell);
    shell.say({ type: 'open' });
  });
  await page.goto(`${ORIGIN}/`, { timeout: 30_000 });
  await until(() => s.shells.length === 1, 'the terminal');
  return s;
}

async function until(ok, what) {
  for (let i = 0; i < 100; i++) {
    if (await ok()) {
      return;
    }
    await sleep(50);
  }
  assert.fail(`timed out: ${what}`);
}
const shown = (page) => page.locator('.xterm-rows').innerText();
const button = (page) => page.locator('#signout');
/** Prints a marker in the newest shell and waits until the terminal shows it. */
async function mark(s) {
  s.shells.at(-1).print('MARKER-1234\r\n');
  await until(async () => (await shown(s.page)).includes('MARKER-1234'), 'the marker');
}
/** Waits until the marker is gone from the terminal, scrollback included. */
async function cleared(s, what) {
  await until(async () => {
    const buf = await s.page.evaluate(() => document.querySelector('.xterm-rows')?.textContent ?? '');
    return !buf.includes('MARKER-1234') && !(await shown(s.page)).includes('MARKER-1234');
  }, what);
}

test('the button says what it does, and the first click only asks', async (t) => {
  const s = await open(t);
  assert.equal((await button(s.page).innerText()).trim(), 'Sign out and delete toolbox');
  assert.match(await button(s.page).getAttribute('title'), /deletes your toolbox pod/);
  assert.equal(await s.page.locator('#delete').count(), 0, 'no separate Delete toolbox button');
  await button(s.page).click();
  assert.equal((await button(s.page).innerText()).trim(), 'Click again: delete pod, files and shell');
  await sleep(200);
  assert.ok(!s.calls.includes('signout'), String(s.calls));
});

test('signing out clears the terminal, scrollback included, and asks for the password', async (t) => {
  const s = await open(t);
  await mark(s);
  for (let i = 0; i < 60; i++) {
    s.shells[0].print(`line ${i}\r\n`); // push the marker into the scrollback
  }
  await button(s.page).click();
  await button(s.page).click();
  await s.page.locator('#signin').waitFor();
  assert.deepEqual(s.calls.filter((c) => c === 'signout'), ['signout']);
  await cleared(s, 'the terminal cleared');
  assert.match(await s.page.locator('#status').innerText(), /toolbox pod was deleted/);
  // Signing in again shows a new terminal without the old output.
  await s.page.locator('#password').fill('pw');
  await s.page.locator('#signin-button').click();
  await until(() => s.shells.length === 2, 'the new terminal');
  await sleep(200);
  // Nor in the scrollback: scroll all the way up.
  await s.page.locator('.xterm').hover();
  for (let i = 0; i < 10; i++) {
    await s.page.mouse.wheel(0, -2000);
  }
  await sleep(200);
  assert.doesNotMatch(await shown(s.page), /MARKER-1234|line 0\b/);
});

test('a sign-out by the server (idle time, expiry) clears the terminal too', async (t) => {
  const s = await open(t);
  await mark(s);
  s.signedIn = false;
  s.shells[0].say({ type: 'exit', code: 'signin', text: 'Signed out after 1h0m0s without use.' });
  await s.page.locator('#signin').waitFor();
  await cleared(s, 'the terminal cleared');
  assert.match(await s.page.locator('#status').innerText(), /without use/);
});

test('a pod that could not be deleted is said, and the button tries again without asking', async (t) => {
  let fail = true;
  const s = await open(t, {
    signout: () =>
      fail
        ? [502, { error: 'You are signed out, but your toolbox pod could not be deleted yet: boom.', code: 'pending' }]
        : [200, { user: 'u@test', signedIn: false, pod: 'toolbox-u', version: 'test' }],
  });
  await mark(s);
  await button(s.page).click();
  await button(s.page).click();
  await until(async () => (await s.page.locator('#status').innerText()).includes('could not be deleted yet'), 'the error');
  await s.page.locator('#signin').waitFor();
  await cleared(s, 'the terminal cleared');
  assert.equal((await button(s.page).innerText()).trim(), 'Try deleting again');
  fail = false;
  await button(s.page).click();
  await until(async () => (await s.page.locator('#status').innerText()).includes('toolbox pod was deleted'), 'deleted');
  assert.equal(s.calls.filter((c) => c === 'signout').length, 2);
  assert.equal((await button(s.page).innerText()).trim(), 'Sign out and delete toolbox');
});
