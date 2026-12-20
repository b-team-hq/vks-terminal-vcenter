// © Broadcom. All Rights Reserved.
// The term "Broadcom" refers to Broadcom Inc. and/or its subsidiaries.
// SPDX-License-Identifier: Apache-2.0

// Tests of Sign out and delete toolbox on the built page (dist/), in a real browser, with a made-up
// vSphere Client SDK, server API and shell (harness.mjs).
import assert from 'node:assert/strict';
import { setTimeout as sleep } from 'node:timers/promises';
import { open as openPage, shown, test, until } from './harness.mjs';

/**
 * Opens the page, signed in, with a made-up server whose answers `api` may replace, by path, and
 * waits for the terminal. `calls` are the API paths called, in order; `shells` the terminal
 * connections, newest last.
 */
async function open(t, api = {}) {
  const s = await openPage(t, { api });
  await until(() => s.shells.length === 1, 'the terminal');
  return s;
}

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

const PENDING = [502, { error: 'You are signed out, but your toolbox pod could not be deleted yet: boom.', code: 'pending' }];
/** Signs out, which fails to delete the pod, and waits for the button to offer another try. */
async function failToDelete(s) {
  await button(s.page).click();
  await button(s.page).click();
  await until(async () => (await button(s.page).innerText()).trim() === 'Try deleting again', 'another try offered');
}

test('after a new sign-in, the button asks again before it deletes the new toolbox', async (t) => {
  const s = await open(t, { signout: () => ((s.signedIn = false), PENDING) });
  await failToDelete(s);
  await s.page.locator('#password').fill('pw');
  await s.page.locator('#signin-button').click();
  await until(() => s.shells.length === 2, 'the new terminal');
  assert.equal((await button(s.page).innerText()).trim(), 'Sign out and delete toolbox');
  await button(s.page).click();
  assert.equal((await button(s.page).innerText()).trim(), 'Click again: delete pod, files and shell');
  await sleep(200);
  assert.equal(s.calls.filter((c) => c === 'signout').length, 1, 'nothing deleted by one click');
});

test('another try says it is one, and leaves the toolbox of a new sign-in in another tab', async (t) => {
  const s = await open(t, {
    signout: (body) => (body.retry ? [409, { error: 'You have signed in again since, so your toolbox pod was not deleted.', code: 'signedin' }] : PENDING),
  });
  await failToDelete(s);
  await button(s.page).click();
  await until(async () => (await s.page.locator('#status').innerText()).includes('was not deleted'), 'what happened');
  assert.deepEqual(s.bodies.signout, [{ retry: false }, { retry: true }]);
  // From here on it is a sign-out like any other, which asks first.
  assert.equal((await button(s.page).innerText()).trim(), 'Sign out and delete toolbox');
  await button(s.page).click();
  await sleep(200);
  assert.equal(s.bodies.signout.length, 2);
});
