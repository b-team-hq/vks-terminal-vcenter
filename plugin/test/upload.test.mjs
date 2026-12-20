// © Broadcom. All Rights Reserved.
// The term "Broadcom" refers to Broadcom Inc. and/or its subsidiaries.
// SPDX-License-Identifier: Apache-2.0

// Tests of Upload files, on the built page (dist/) in a real browser, with a made-up server whose
// api/upload keeps the files it is sent, as vks-terminal-files put would in the pod. Nothing leaves
// the browser.
import assert from 'node:assert/strict';
import { readFileSync } from 'node:fs';
import { after, before, test } from 'node:test';
import { launch } from './harness.mjs';

const ORIGIN = 'http://vks.test';
const dist = new URL('../dist/', import.meta.url);
const types = { html: 'text/html', js: 'text/javascript', css: 'text/css', png: 'image/png' };
let browser;

before(async () => {
  browser = await launch();
});
after(() => browser?.close());

/** The page, signed in, with a server that keeps uploads in s.files (path -> Buffer). */
async function open(t) {
  const context = await browser.newContext({ viewport: { width: 1000, height: 600 } });
  t.after(() => context.close());
  const page = await context.newPage();
  page.setDefaultTimeout(5000);
  const errors = [];
  page.on('pageerror', (e) => errors.push(e));
  t.after(() => assert.deepEqual(errors, []));
  // check, if a test sets it, is waited for before a check is answered.
  const s = { page, files: {}, uploads: [], free: 1 << 30, check: undefined };
  const info = [200, { user: 'u@test', signedIn: true, pod: 'toolbox-u', version: 'test', expires: '2030-01-01T00:00:00Z' }];
  await page.route('**/*', async (route) => {
    const req = route.request();
    const url = new URL(req.url());
    const path = url.pathname.slice(1);
    if (path === 'api/ui/htmlClientSdk.js') {
      const body = `window.htmlClientSdk = { initialize: (f) => f(), app: { getSessionInfo: (f) => f({ sessionToken: 'made-up' }) } };`;
      return route.fulfill({ contentType: types.js, body });
    }
    if (path === 'api/session') {
      return route.fulfill({ status: info[0], json: info[1] });
    }
    if (path === 'api/ticket') {
      return route.fulfill({ json: { ticket: 'one' } });
    }
    if (path === 'api/upload') {
      const q = Object.fromEntries(url.searchParams);
      const body = req.postDataBuffer() ?? Buffer.alloc(0);
      s.uploads.push({ ...q, session: req.headers()['x-vc-session'], bytes: body.length });
      if (q.check === 'true') {
        await s.check;
      }
      const p = (q.dir ? `${q.dir}/` : '') + q.name;
      const size = q.check === 'true' ? Number(q.size) : body.length;
      if (p in s.files && q.replace !== 'true') {
        return route.fulfill({ status: 409, json: { error: `${p} already exists`, code: 'exists', exists: [p] } });
      }
      if (size > s.free) {
        return route.fulfill({ status: 507, json: { error: 'the upload needs more room than your home folder has', code: 'space' } });
      }
      if (q.check === 'true') {
        return route.fulfill({ json: { done: true } });
      }
      s.files[p] = body;
      return route.fulfill({ json: { done: true, saved: [p] } });
    }
    if (path.startsWith('api/')) {
      return route.fulfill({ status: 404, json: {} });
    }
    const file = path || 'index.html';
    return route.fulfill({ contentType: types[file.split('.').pop()], body: readFileSync(new URL(file, dist)) });
  });
  await page.routeWebSocket(/api\/terminal/, (ws) => ws.send(JSON.stringify({ type: 'open' })));
  await page.goto(`${ORIGIN}/`, { timeout: 30_000 });
  await page.getByRole('button', { name: 'Upload files' }).waitFor();
  return s;
}

const bar = (page, text) => page.locator('#upload-bar').filter({ hasText: text }).waitFor();

async function choose(page, files, dir = '') {
  await page.locator('#upload-input').setInputFiles(files.map((f) => ({ name: f.name, mimeType: 'application/octet-stream', buffer: f.buffer })));
  if (dir) {
    await page.getByLabel('Folder in your home folder').fill(dir);
  }
  await page.getByRole('button', { name: 'Upload', exact: true }).click();
}

test('Upload files checks, then sends each file with the session, into the folder given', async (t) => {
  const s = await open(t);
  const big = Buffer.alloc(2 * 1024 * 1024, 'y');
  await choose(s.page, [{ name: 'a.txt', buffer: Buffer.from('hello') }, { name: 'big.bin', buffer: big }], '~/notes/');
  await bar(s.page, 'Uploaded to your toolbox: ~/notes/a.txt, ~/notes/big.bin.');
  assert.equal(s.files['notes/a.txt'].toString(), 'hello');
  assert.ok(s.files['notes/big.bin'].equals(big));
  // Two checks without a body, then two uploads, all with the vSphere Client session.
  assert.deepEqual(
    s.uploads.map((u) => [u.name, u.dir, u.check ?? '', u.size ?? '', u.replace ?? '', u.bytes, u.session]),
    [
      ['a.txt', 'notes', 'true', '5', '', 0, 'made-up'],
      ['big.bin', 'notes', 'true', String(big.length), '', 0, 'made-up'],
      ['a.txt', 'notes', '', '', 'false', 5, 'made-up'],
      ['big.bin', 'notes', '', '', 'false', big.length, 'made-up'],
    ],
  );
});

test('a file that exists is replaced only after Replace', async (t) => {
  const s = await open(t);
  s.files['a.txt'] = Buffer.from('old');
  await choose(s.page, [{ name: 'a.txt', buffer: Buffer.from('new') }]);
  await bar(s.page, '~/a.txt already exists in your toolbox. Replace?');
  assert.equal(s.files['a.txt'].toString(), 'old');
  assert.equal(s.uploads.filter((u) => !u.check).length, 0);
  await s.page.getByRole('button', { name: 'Replace' }).click();
  await bar(s.page, 'Uploaded to your toolbox: ~/a.txt.');
  assert.equal(s.files['a.txt'].toString(), 'new');
  assert.equal(s.uploads.at(-1).replace, 'true');
});

test('files chosen while an upload is checked do not take its place', async (t) => {
  const s = await open(t);
  let answer;
  s.check = new Promise((resolve) => (answer = resolve));
  await choose(s.page, [{ name: 'a.txt', buffer: Buffer.from('checked') }], 'notes');
  await bar(s.page, 'Checking a.txt (7 bytes)');
  assert.ok(await s.page.getByRole('button', { name: 'Upload files' }).isDisabled(), 'Upload files is off meanwhile');
  // As from a file dialog that was open already.
  await s.page.locator('#upload-input').setInputFiles([{ name: 'b.txt', mimeType: 'text/plain', buffer: Buffer.from('not checked') }]);
  answer();
  await bar(s.page, 'Uploaded to your toolbox: ~/notes/a.txt.');
  assert.deepEqual(Object.keys(s.files), ['notes/a.txt']);
  assert.equal(s.files['notes/a.txt'].toString(), 'checked');
  // Once it has ended, the next files can be chosen, and are checked themselves.
  await choose(s.page, [{ name: 'b.txt', buffer: Buffer.from('later') }]);
  await bar(s.page, 'Uploaded to your toolbox: ~/notes/b.txt.');
  assert.deepEqual(s.uploads.map((u) => [u.name, u.check ?? '']), [['a.txt', 'true'], ['a.txt', ''], ['b.txt', 'true'], ['b.txt', '']]);
});

test('an upload that does not fit sends nothing and says why', async (t) => {
  const s = await open(t);
  s.free = 3;
  await choose(s.page, [{ name: 'a.txt', buffer: Buffer.from('hello') }]);
  await bar(s.page, 'Nothing uploaded: the upload needs more room than your home folder has.');
  assert.deepEqual(s.files, {});
  assert.equal(s.uploads.filter((u) => !u.check).length, 0);
});

test('files dropped on the terminal are staged for upload', async (t) => {
  const s = await open(t);
  const dt = await s.page.evaluateHandle(() => {
    const d = new DataTransfer();
    d.items.add(new File(['dropped'], 'd.txt'));
    return d;
  });
  const term = s.page.locator('#terminal');
  await term.dispatchEvent('dragover', { dataTransfer: dt });
  await term.dispatchEvent('drop', { dataTransfer: dt });
  await bar(s.page, 'Upload d.txt (7 bytes)');
  await s.page.getByRole('button', { name: 'Upload', exact: true }).click();
  await bar(s.page, 'Uploaded to your toolbox: ~/d.txt.');
  assert.equal(s.files['d.txt'].toString(), 'dropped');
});
