// © Broadcom. All Rights Reserved.
// The term "Broadcom" refers to Broadcom Inc. and/or its subsidiaries.
// SPDX-License-Identifier: Apache-2.0

// Browser tests of how the page starts and signs in: outside the vSphere Client, with a session the
// server refuses, signed in already or not, and with a password the Supervisor refuses.
import assert from 'node:assert/strict';
import { message, open, test, until } from './harness.mjs';

const PRIVILEGE = 'You need the privilege VKS Terminal.Use on vCenter to open a terminal.';

test('opened outside the vSphere Client, where the server offers no direct sign-in, it says so', async (t) => {
  const s = await open(t, { sdk: 'none', api: { session: [401, { error: 'vCenter did not accept the vSphere Client session; reload the page', code: 'session' }] } });
  await message(s.page).filter({ hasText: 'Open VKS Terminal from the vSphere Client' }).waitFor();
  assert.ok(await s.page.locator('#signin').isHidden());
  assert.ok(await s.page.locator('#terminal').isHidden());
  // It asked the server once, with neither a vSphere Client session nor one of the server's.
  assert.deepEqual(s.calls, ['session']);
  assert.equal(s.headers.session[0]['x-vc-session'], undefined);
  assert.equal(s.headers.session[0]['x-vks-terminal-session'], undefined);
});

test('a vSphere Client without a session says to reload, and calls nothing', async (t) => {
  const s = await open(t, { sdk: 'no session' });
  await message(s.page).filter({ hasText: 'The vSphere Client gave no session: reload the page.' }).waitFor();
  assert.deepEqual(s.calls, []);
});

test('a session the server refuses is said, with no password form and no terminal', async (t) => {
  const s = await open(t, { api: { session: [403, { error: PRIVILEGE, code: 'privilege' }] } });
  await message(s.page).filter({ hasText: PRIVILEGE }).waitFor();
  assert.ok(await s.page.locator('#signin').isHidden());
  assert.ok(await s.page.locator('#terminal').isHidden());
  assert.deepEqual(s.calls, ['session']);
});

test('an error with no JSON says what the server answered', async (t) => {
  const s = await open(t, { api: { session: () => [502, 'Bad Gateway'] } });
  await message(s.page).filter({ hasText: 'The server answered 502.' }).waitFor();
});

test('signed in already, the terminal opens without asking, and the header says who and until when', async (t) => {
  const s = await open(t, { info: { fullName: 'Ursula Test' } });
  await until(() => s.shells.length === 1, 'the terminal');
  assert.ok(await s.page.locator('#signin').isHidden());
  assert.equal(s.shells[0].ticket, 'one');
  assert.deepEqual(s.calls, ['session', 'ticket']);
  const user = s.page.locator('#user');
  assert.equal(await user.innerText(), 'u@test');
  assert.equal(await user.getAttribute('title'), 'Ursula Test · toolbox pod toolbox-u · VKS Terminal for vCenter test');
  assert.match(await s.page.locator('#expires').innerText(), /^signed in until \d/);
  assert.ok(await s.page.locator('#reconnect').isVisible());
  assert.ok(await s.page.locator('#signout').isVisible());
});

test('signed out, it asks for the password, names the user, and opens no terminal', async (t) => {
  const s = await open(t, { signedIn: false });
  await s.page.locator('#signin').waitFor();
  assert.equal(await s.page.locator('#signin-user').innerText(), 'u@test');
  await until(() => s.page.evaluate(() => document.activeElement?.id === 'password'), 'the password field focused');
  assert.equal(await s.page.locator('#expires').innerText(), '');
  assert.ok(await s.page.locator('#reconnect').isHidden());
  // It deletes a toolbox pod that is still there, so it shows signed out too.
  assert.ok(await s.page.locator('#signout').isVisible());
  assert.deepEqual(s.calls, ['session']);
  assert.equal(s.shells.length, 0);
});

test('the dark theme of the vSphere Client makes the page dark', async (t) => {
  const dark = await open(t, { theme: 'dark' });
  await until(() => dark.page.evaluate(() => document.body.classList.contains('dark')), 'dark');
  const light = await open(t, { theme: 'light' });
  await until(() => light.calls.includes('session'), 'started');
  assert.equal(await light.page.evaluate(() => document.body.classList.contains('dark')), false);
});

test('a refused password is said, the field is emptied and focused, and the next one signs in', async (t) => {
  let refuse = true;
  const s = await open(t, {
    signedIn: false,
    api: {
      signin: () =>
        refuse
          ? [401, { error: 'The Supervisor refused the password for u@test.', code: 'signin' }]
          : ((s.signedIn = true), [200, { user: 'u@test', signedIn: true, pod: 'toolbox-u', version: 'test' }]),
    },
  });
  const error = s.page.locator('#signin-error');
  await s.page.locator('#password').fill('wrong');
  await s.page.locator('#signin-button').click();
  await error.filter({ hasText: 'refused the password' }).waitFor();
  assert.equal(await s.page.locator('#password').inputValue(), '');
  assert.ok(await s.page.locator('#signin').isVisible());
  await until(() => s.page.evaluate(() => document.activeElement?.id === 'password'), 'the password field focused');
  assert.equal(s.shells.length, 0);

  refuse = false;
  await s.page.locator('#password').fill('right');
  await s.page.locator('#password').press('Enter');
  await until(() => s.shells.length === 1, 'the terminal');
  assert.ok(await s.page.locator('#signin').isHidden());
  assert.equal(await error.innerText(), '');
});

test('a session or privilege error at sign-in replaces the form with what it says', async (t) => {
  for (const code of ['session', 'privilege']) {
    const text = `Refused (${code}).`;
    const s = await open(t, { signedIn: false, api: { signin: [code === 'session' ? 401 : 403, { error: text, code }] } });
    await s.page.locator('#password').fill('pw');
    await s.page.locator('#signin-button').click();
    await message(s.page).filter({ hasText: text }).waitFor();
    assert.ok(await s.page.locator('#signin').isHidden(), code);
  }
});

test('the password goes once, as base64 of its UTF-8 bytes, and is not kept in the page', async (t) => {
  const s = await open(t, { signedIn: false });
  const password = 'pä$$ wörd ✓ "\\';
  await s.page.locator('#password').fill(password);
  await s.page.locator('#signin-button').click();
  await until(() => s.shells.length === 1, 'the terminal');
  assert.equal(s.bodies.signin.length, 1);
  assert.deepEqual(Object.keys(s.bodies.signin[0]), ['password']);
  assert.equal(Buffer.from(s.bodies.signin[0].password, 'base64').toString('utf8'), password);
  assert.equal(await s.page.locator('#password').inputValue(), '');
});

test('while a sign-in is on its way, the button is off: a second Enter sends nothing more', async (t) => {
  const answers = [];
  const s = await open(t, {
    signedIn: false,
    api: { signin: () => new Promise((resolve) => answers.push(resolve)) },
  });
  await s.page.locator('#password').fill('pw');
  await s.page.locator('#signin-button').click();
  await until(() => answers.length === 1, 'the sign-in sent');
  assert.ok(await s.page.locator('#signin-button').isDisabled());
  await s.page.locator('#password').fill('again');
  await s.page.locator('#password').press('Enter');
  s.signedIn = true;
  await s.page.waitForTimeout(200);
  for (const answer of answers) {
    answer([200, { user: 'u@test', signedIn: true, pod: 'toolbox-u', version: 'test' }]);
  }
  await until(() => s.shells.length === 1, 'the terminal');
  assert.equal(s.calls.filter((c) => c === 'signin').length, 1);
});

test('an empty password is not sent', async (t) => {
  const s = await open(t, { signedIn: false });
  await s.page.locator('#signin-button').click();
  await s.page.locator('#password').press('Enter');
  await s.page.waitForTimeout(200);
  assert.deepEqual(s.calls, ['session']);
});
