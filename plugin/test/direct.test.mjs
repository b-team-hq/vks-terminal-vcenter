// © Broadcom. All Rights Reserved.
// The term "Broadcom" refers to Broadcom Inc. and/or its subsidiaries.
// SPDX-License-Identifier: Apache-2.0

// Browser tests of the page opened at the server's own address, outside the vSphere Client, where
// the server offers direct sign-in: the user of a vSphere Namespace types a user name and a
// password, and the session the server answers with goes with every later call.
import assert from 'node:assert/strict';
import { open as openPage, shown, test, until } from './harness.mjs';

const DIRECT = [401, { error: 'Sign in to open a terminal.', code: 'direct' }];

/**
 * Opens the page with no vSphere Client SDK and a server that offers direct sign-in: it refuses
 * every call that does not carry the session its sign-in answered with.
 */
async function open(t, api = {}) {
  // The first call comes while the page loads, before there is an `s`: nobody is signed in then.
  let s;
  const signedIn = (name) => !!s?.signedIn && s.headers[name].at(-1)['x-vks-terminal-session'] === 'direct-session-1';
  const info = () => [200, { user: 'view@vsphere.local', signedIn: true, pod: 'toolbox-view', version: 'test', expires: '2030-01-01T00:00:00Z' }];
  s = await openPage(t, {
    sdk: 'none',
    signedIn: false,
    api: {
      session: () => (signedIn('session') ? info() : DIRECT),
      ticket: () => (signedIn('ticket') ? [200, { ticket: 'one' }] : DIRECT),
      'direct/signin': () => ((s.signedIn = true), [200, { ...info()[1], session: 'direct-session-1' }]),
      signout: () => (signedIn('signout') ? ((s.signedIn = false), [200, { ...info()[1], signedIn: false, expires: undefined }]) : DIRECT),
      ...api,
    },
  });
  await s.page.locator('#signin').waitFor();
  return s;
}

async function signIn(s, user = 'view@vsphere.local', password = 'secret') {
  await s.page.locator('#username').fill(user);
  await s.page.locator('#password').fill(password);
  await s.page.locator('#signin-button').click();
}

test('it asks for a user name and a password, and says whose they are', async (t) => {
  const s = await open(t);
  assert.ok(await s.page.locator('#username').isVisible());
  assert.ok(await s.page.locator('#username-label').isVisible());
  assert.ok(await s.page.locator('#signin-direct').isVisible());
  assert.ok(await s.page.locator('#signin-vcenter').isHidden());
  assert.match(await s.page.locator('#signin-direct').innerText(), /Local Consumption Interface/);
  await until(() => s.page.evaluate(() => document.activeElement?.id === 'username'), 'the user name field focused');
  // Nobody is signed in: there is nothing to sign out of, to upload to or to reconnect.
  assert.ok(await s.page.locator('#signout').isHidden());
  assert.ok(await s.page.locator('#upload').isHidden());
  assert.ok(await s.page.locator('#reconnect').isHidden());
  assert.deepEqual(s.calls, ['session']);
  assert.equal(s.shells.length, 0);
});

test('signing in sends the user name and the password once, and the session with every call after', async (t) => {
  const s = await open(t);
  await signIn(s, '  view@vsphere.local ', 'sécret');
  await until(() => s.shells.length === 1, 'the terminal');
  assert.deepEqual(s.calls, ['session', 'direct/signin', 'ticket']);
  assert.deepEqual(s.bodies['direct/signin'][0], { user: 'view@vsphere.local', password: Buffer.from('sécret').toString('base64') });
  assert.equal(s.headers['direct/signin'][0]['x-vks-terminal-session'], undefined);
  assert.equal(s.headers.ticket[0]['x-vks-terminal-session'], 'direct-session-1');
  assert.equal(s.headers.ticket[0]['x-vc-session'], undefined);
  assert.equal(await s.page.locator('#user').innerText(), 'view@vsphere.local');
  assert.ok(await s.page.locator('#signin').isHidden());
  assert.equal(await s.page.locator('#password').inputValue(), '');
  // The session is in the page's memory only: nothing of it in the browser's storage, and no cookie.
  const kept = await s.page.evaluate(() => JSON.stringify([{ ...localStorage }, { ...sessionStorage }, document.cookie]));
  assert.equal(kept, '[{},{},""]');
});

test('a refusal is said, with the user name kept and the password emptied', async (t) => {
  let refuse = true;
  const s = await open(t, {
    'direct/signin': () =>
      refuse
        ? [401, { error: 'The Supervisor refused that user name and password.', code: 'direct' }]
        : ((s.signedIn = true), [200, { user: 'view@vsphere.local', signedIn: true, pod: 'toolbox-view', version: 'test', session: 'direct-session-1' }]),
  });
  await signIn(s, 'view@vsphere.local', 'wrong');
  await s.page.locator('#signin-error').filter({ hasText: 'refused that user name and password' }).waitFor();
  assert.equal(await s.page.locator('#username').inputValue(), 'view@vsphere.local');
  assert.equal(await s.page.locator('#password').inputValue(), '');
  assert.equal(s.shells.length, 0);
  refuse = false;
  await s.page.locator('#password').fill('right');
  await s.page.locator('#password').press('Enter');
  await until(() => s.shells.length === 1, 'the terminal');
});

test('a user with no vSphere Namespace is told so, and gets no terminal', async (t) => {
  const s = await open(t, {
    'direct/signin': [403, { error: 'nobody@vsphere.local has no vSphere Namespace on this Supervisor, which VKS Terminal requires.', code: 'access' }],
  });
  await signIn(s, 'nobody@vsphere.local');
  await s.page.locator('#signin-error').filter({ hasText: 'has no vSphere Namespace' }).waitFor();
  assert.ok(await s.page.locator('#signin').isVisible());
  assert.equal(s.shells.length, 0);
});

test('a terminal the server ends, because access ended, clears and asks to sign in again', async (t) => {
  const s = await open(t);
  await signIn(s);
  await until(() => s.shells.length === 1, 'the terminal');
  s.shells[0].print('MARKER-1234\r\n');
  await until(async () => (await shown(s.page)).includes('MARKER-1234'), 'the marker');
  s.signedIn = false;
  s.shells[0].say({ type: 'exit', text: 'Your access to vSphere Namespace team-a has ended, so you are signed out.', code: 'signin' });
  await s.page.locator('#signin').waitFor();
  assert.match(await s.page.locator('#status').innerText(), /Your access to vSphere Namespace team-a has ended/);
  assert.equal(await s.page.locator('#username').inputValue(), 'view@vsphere.local');
  await until(async () => !(await shown(s.page)).includes('MARKER-1234'), 'the terminal cleared');
  // The session of before is not sent again.
  await signIn(s);
  await until(() => s.shells.length === 2, 'a new terminal');
  assert.equal(s.headers['direct/signin'].at(-1)['x-vks-terminal-session'], undefined);
});

test('signing out ends the session, and the page asks to sign in again', async (t) => {
  const s = await open(t);
  await signIn(s);
  await until(() => s.shells.length === 1, 'the terminal');
  await s.page.locator('#signout').click();
  await s.page.locator('#signout').click();
  await s.page.locator('#signin').waitFor();
  assert.equal(s.headers.signout[0]['x-vks-terminal-session'], 'direct-session-1');
  assert.match(await s.page.locator('#status').innerText(), /toolbox pod was deleted/);
  assert.equal(s.shells.length, 1);
});

test('a reload asks for the password again: the session is not kept', async (t) => {
  const s = await open(t);
  await signIn(s);
  await until(() => s.shells.length === 1, 'the terminal');
  await s.page.reload();
  await s.page.locator('#signin').waitFor();
  assert.equal(s.headers.session.at(-1)['x-vks-terminal-session'], undefined);
  assert.equal(s.shells.length, 1);
});
