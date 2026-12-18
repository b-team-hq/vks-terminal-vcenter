// © Broadcom. All Rights Reserved.
// The term "Broadcom" refers to Broadcom Inc. and/or its subsidiaries.
// SPDX-License-Identifier: Apache-2.0

// What the browser tests of the built page (dist/) share: Chrome, kept off the network, and the page
// with a made-up vSphere Client SDK, server API and shell, so that each test can delay, refuse or
// drop what it likes. Nothing leaves the browser: every request the page makes is answered here, and
// Chrome resolves no host and uses no proxy, so a request this file forgot fails at once.
//
// With TRACE_DIR set (CI sets it), a test that fails leaves a Playwright trace and a screenshot of
// each of its pages there; `npx playwright show-trace FILE` replays the trace.
import assert from 'node:assert/strict';
import { mkdirSync, readFileSync } from 'node:fs';
import { join } from 'node:path';
import { after, test as nodeTest } from 'node:test';
import { setTimeout as sleep } from 'node:timers/promises';
import { chromium } from 'playwright-core';

export const ORIGIN = 'http://vks.test';
const dist = new URL('../dist/', import.meta.url);
const types = { html: 'text/html', js: 'text/javascript', css: 'text/css', png: 'image/png' };
const TRACE_DIR = process.env.TRACE_DIR;

/**
 * Chrome as the tests start it: without WebGL, so that the terminal's text is in the page where the
 * tests can read it, and without any way out to the network.
 */
export function launch() {
  const executablePath = process.env.CHROME;
  const args = ['--disable-3d-apis', '--no-proxy-server', '--host-resolver-rules=MAP * ~NOTFOUND'];
  return chromium.launch(executablePath ? { executablePath, args } : { channel: 'chrome', args });
}

// Started by the first test that needs it: a run that selects no test here (--test-name-pattern)
// starts no Chrome, which node:test's after() would not close.
let browser;
after(() => browser?.close());

/** The browser contexts of the test running now, for the trace of a test that fails. */
const contexts = new Map();

/**
 * node:test's test(), which on failure saves a trace and screenshots to TRACE_DIR. The tests in a
 * file run one at a time, so the contexts made since the test started are its own.
 */
export function test(name, fn) {
  // A bound on each test, so that one that hangs fails rather than holding up the run.
  return nodeTest(name, { timeout: 60_000 }, async (t) => {
    contexts.clear();
    try {
      await fn(t);
    } catch (e) {
      await keep(name);
      throw e;
    }
  });
}

async function keep(name) {
  if (!TRACE_DIR) {
    return;
  }
  mkdirSync(TRACE_DIR, { recursive: true });
  const base = name.replace(/[^A-Za-z0-9]+/g, '-').slice(0, 80);
  let n = 0;
  for (const context of contexts.keys()) {
    n++;
    for (const [i, page] of context.pages().entries()) {
      await page.screenshot({ path: join(TRACE_DIR, `${base}-${n}-${i}.png`) }).catch(() => {});
    }
    await context.tracing.stop({ path: join(TRACE_DIR, `${base}-${n}.zip`) }).catch(() => {});
  }
}

/** The answer of the made-up vSphere Client SDK script: the default one, none (an empty script), or
 * one that gives no session. */
function sdkScript(sdk, theme) {
  if (sdk === 'none') {
    return '';
  }
  const session = sdk === 'no session' ? '{}' : `{ sessionToken: 'made-up' }`;
  return `window.htmlClientSdk = { initialize: (f) => f(), app: {
    getSessionInfo: (f) => f(${session}),
    getTheme: () => (${JSON.stringify(theme ?? null)} ? { name: ${JSON.stringify(theme ?? '')} } : undefined),
  } };`;
}

/**
 * Opens the page with a made-up server. `api` holds the answers by path, each [status, body] or a
 * function (of the request's JSON body) that returns one or a promise of one, or nothing to abort
 * the request; every path has a working default. `calls` are the API paths called, in order,
 * `bodies` their JSON bodies and `headers` their request headers. `shells` are the terminal connections, newest last, each with the
 * bytes it got in `typed` and how many frames in `frames`. A connection opens at once, unless `hold`
 * is set: then it waits for open().
 *
 * clock: true installs Playwright's clock before the page loads, so that a test can move time on
 * with s.page.clock.fastForward() instead of waiting; it runs on by itself meanwhile.
 */
export async function open(
  t,
  { api = {}, signedIn = true, size = { width: 900, height: 600 }, sdk, theme, clock = false, info: more = {} } = {},
) {
  browser ??= await launch();
  const context = await browser.newContext({ viewport: size });
  contexts.set(context, true);
  if (TRACE_DIR) {
    await context.tracing.start({ screenshots: true, snapshots: true });
  }
  t.after(() => context.close(), { timeout: 10_000 });
  const page = await context.newPage();
  page.setDefaultTimeout(5000);
  const errors = [];
  page.on('pageerror', (e) => errors.push(e));
  t.after(() => assert.deepEqual(errors, []));
  if (clock) {
    await page.clock.install();
  }
  // Counts the terminal connections' messages and closes in the page, for seen(): the page's own
  // onmessage and onclose have run for those the counts include.
  await page.addInitScript(() => {
    window.vksTest = { messages: 0, closed: 0 };
    // Playwright puts its own WebSocket in place to route the connections; the page gets one that
    // counts, made from whichever is in place.
    let Current = window.WebSocket;
    const counting = new WeakMap();
    Object.defineProperty(window, 'WebSocket', {
      configurable: true,
      set: (v) => (Current = v),
      get: () => {
        if (!counting.has(Current)) {
          counting.set(
            Current,
            class extends Current {
              constructor(...args) {
                super(...args);
                this.addEventListener('message', () => window.vksTest.messages++);
                this.addEventListener('close', () => window.vksTest.closed++);
              }
            },
          );
        }
        return counting.get(Current);
      },
    });
  });

  const s = { page, api, shells: [], calls: [], bodies: {}, headers: {}, hold: false, signedIn };
  const info = () => [
    200,
    {
      user: 'u@test',
      signedIn: s.signedIn,
      pod: 'toolbox-u',
      version: 'test',
      ...(s.signedIn && { expires: '2030-01-01T00:00:00Z' }),
      ...more,
    },
  ];
  const defaults = {
    session: info,
    signin: () => ((s.signedIn = true), info()),
    // Direct sign-in: the answer carries the session.
    'direct/signin': () => {
      s.signedIn = true;
      const [status, body] = info();
      return [status, { ...body, session: 'direct-session-1' }];
    },
    signout: () => ((s.signedIn = false), info()),
    ticket: () => [200, { ticket: 'one' }],
  };
  await page.route('**/*', async (route) => {
    const request = route.request();
    const url = new URL(request.url());
    if (url.origin !== ORIGIN) {
      return route.abort();
    }
    const path = url.pathname.slice(1);
    if (path === 'api/ui/htmlClientSdk.js') {
      return route.fulfill({ contentType: types.js, body: sdkScript(sdk, theme) });
    }
    if (path.startsWith('api/')) {
      const name = path.slice(4);
      // Only JSON bodies are kept: an upload's bytes are not.
      let body;
      try {
        body = request.postDataJSON();
      } catch {
        body = undefined;
      }
      s.calls.push(name);
      (s.bodies[name] ??= []).push(body);
      (s.headers[name] ??= []).push(request.headers());
      const answer = s.api[name] ?? defaults[name];
      const out = await (typeof answer === 'function' ? answer(body) : answer);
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
      frames: 0,
      url: ws.url(),
      ticket: new URL(ws.url()).searchParams.get('ticket'),
      say: (m) => ws.send(JSON.stringify(m)),
      print: (text) => ws.send(Buffer.from(text)),
      open: () => shell.say({ type: 'open' }),
      drop: () => ws.close(),
    };
    ws.onMessage((m) => {
      shell.frames++;
      shell.typed += m.toString();
    });
    s.shells.push(shell);
    if (!s.hold) {
      shell.open();
    }
  });
  await page.goto(`${ORIGIN}/`, { timeout: 30_000 });
  /**
   * Waits until the page has taken in MESSAGES messages and CLOSED closes of terminal connections
   * in all: the timers they start are set, and a clock can move on.
   */
  s.seen = ({ messages = 0, closed = 0 }) =>
    until(async () => {
      const seen = await page.evaluate(() => window.vksTest);
      return seen.messages >= messages && seen.closed >= closed;
    }, `${messages} messages and ${closed} closes`);
  return s;
}

export const status = (page) => page.locator('#status');
export const message = (page) => page.locator('#message');
export const shown = (page) => page.locator('.xterm-rows').innerText();
export const NOT_SENT = 'what you type is not sent';

/** Waits until ok() holds, for up to 5 seconds. */
export async function until(ok, what) {
  for (let i = 0; i < 100; i++) {
    if (await ok()) {
      return;
    }
    await sleep(50);
  }
  assert.fail(`timed out: ${what}`);
}

/** Waits until the status line includes TEXT. */
export const statusSays = (page, text) => until(async () => (await status(page).innerText()).includes(text), `status: ${text}`);

/** Waits until the page sends what is typed: a key typed now reaches the newest shell. */
export async function taking(s) {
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

/** A page whose terminal is open, has the focus, and takes input. */
export async function connected(t, options) {
  const s = await open(t, options);
  await until(() => s.shells.length === 1, 'the terminal');
  await s.page.locator('.xterm-helper-textarea').focus();
  await taking(s);
  return s;
}
