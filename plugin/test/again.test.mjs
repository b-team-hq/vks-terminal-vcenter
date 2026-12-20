// © Broadcom. All Rights Reserved.
// The term "Broadcom" refers to Broadcom Inc. and/or its subsidiaries.
// SPDX-License-Identifier: Apache-2.0

// Browser tests of signing in again, for a user who is signed in: the form opens over the terminal,
// whose shell goes on, and the toolbox stays.
import assert from 'node:assert/strict';
import { connected, notices, taking, test, until } from './harness.mjs';

const NEW = {
  type: 'notice',
  id: 'new',
  code: 'signin',
  text: '1 new cluster. Sign in again to add it. Your toolbox and files stay.',
  details: ['ns1/made'],
};

/** A page that has been told of a new cluster. */
async function told(t, options) {
  const s = await connected(t, { size: { width: 1200, height: 600 }, ...options });
  s.shells[0].say(NEW);
  await notices(s.page).filter({ hasText: NEW.text }).waitFor();
  return s;
}

test('a new cluster is said with a link that signs in again, and the shell goes on', async (t) => {
  const s = await told(t);
  await notices(s.page).getByRole('button', { name: 'Sign in again' }).click();
  const form = s.page.locator('#signin');
  await form.waitFor();
  assert.match(await form.innerText(), /add your new clusters.*\n?.*toolbox stays/s);
  assert.doesNotMatch(await form.innerText(), /Enter your password once/);
  // Over the terminal: it keeps its connection and its size, and gets none of the password.
  await s.page.keyboard.type('secret');
  await s.page.waitForTimeout(600);
  assert.equal(s.shells.length, 1);
  assert.equal(s.shells[0].typed, '');
  await s.page.keyboard.press('Enter');
  await form.waitFor({ state: 'hidden' });
  assert.deepEqual(s.bodies.signin, [{ password: Buffer.from('secret').toString('base64') }]);
  assert.ok(!s.calls.includes('signout'));
  // It connects again, for the toolbox to get the new tokens, and the server says nothing is new now.
  await until(() => s.shells.length === 2, 'the reconnection');
  s.shells[1].say({ type: 'notice', id: 'new', code: 'signin' });
  await until(async () => (await notices(s.page).innerText()) === '', 'the warning gone');
  await taking(s);
});

test('long messages are cut short before they push the sign-in and its details off the page', async (t) => {
  const s = await told(t, { size: { width: 900, height: 600 } });
  s.shells[0].say({ ...NEW, id: 'missed', text: 'Some clusters could not be added. '.repeat(10) });
  s.shells[0].say({ type: 'progress', text: 'kubectl contexts: supervisor, 20 vSphere Namespaces, 40 VKS clusters. '.repeat(3) });
  await notices(s.page).filter({ hasText: 'could not be added' }).waitFor();
  for (const id of ['#more', '#expires', '#again']) {
    const box = await s.page.locator(id).boundingBox();
    assert.ok(box.width > 20 && box.x >= 0 && box.x + box.width <= 900, `${id} at ${JSON.stringify(box)}`);
  }
  await s.page.waitForTimeout(600);
  assert.equal(s.shells.length, 1);
});

test('Cancel and Escape go back to the terminal, and nothing is sent', async (t) => {
  const s = await told(t);
  const form = s.page.locator('#signin');
  // The link beside the sign-in's end is always there.
  const always = s.page.locator('#again');
  for (const leave of [() => s.page.locator('#signin-cancel').click(), () => s.page.keyboard.press('Escape')]) {
    await always.click();
    await s.page.keyboard.type('half');
    await leave();
    await form.waitFor({ state: 'hidden' });
    await always.click();
    assert.equal(await s.page.locator('#password').inputValue(), '');
    await s.page.keyboard.press('Escape');
  }
  await taking(s);
  assert.equal(s.shells.length, 1);
  assert.ok(!s.calls.includes('signin'));
});

test('a refused password keeps the form, the sign-in and the shell', async (t) => {
  const s = await told(t, { api: { signin: [401, { error: 'The Supervisor refused the password for u@test.', code: 'signin' }] } });
  await s.page.locator('#again').click();
  await s.page.keyboard.type('wrong');
  await s.page.keyboard.press('Enter');
  await s.page.locator('#signin-error').filter({ hasText: 'refused the password' }).waitFor();
  assert.ok(await s.page.locator('#signin-cancel').isVisible());
  await s.page.keyboard.press('Escape');
  await taking(s);
  assert.equal(s.shells.length, 1);
});

test('a sign-in that ends while the form is open asks for a new one, in place of the terminal', async (t) => {
  const s = await told(t);
  await s.page.locator('#again').click();
  s.shells[0].say({ type: 'exit', text: 'Your sign-in has expired.', code: 'signin' });
  await s.page.locator('#terminal').waitFor({ state: 'hidden' });
  assert.ok(await s.page.locator('#signin-cancel').isHidden());
  assert.match(await s.page.locator('#signin').innerText(), /Enter your password once/);
  assert.ok(await s.page.locator('#again').isHidden());
  await s.page.keyboard.type('secret');
  await s.page.keyboard.press('Enter');
  await until(() => s.shells.length === 2, 'the new terminal');
  await s.page.locator('.xterm-helper-textarea').focus();
  await taking(s);
});
