// © Broadcom. All Rights Reserved.
// The term "Broadcom" refers to Broadcom Inc. and/or its subsidiaries.
// SPDX-License-Identifier: Apache-2.0

// Browser tests of the terminal's connection: what the server says while it sets the toolbox up,
// how a connection ends, when the page gives up reconnecting, and the timers. The timers run on
// Playwright's clock, which the tests move on instead of waiting.
import assert from 'node:assert/strict';
import { connected, notices, open, shown, status, statusSays, taking, test, until } from './harness.mjs';

test('progress notes show in the terminal and the status line; warnings stay there after them', async (t) => {
  const s = await open(t);
  s.hold = true;
  await until(() => s.shells.length === 1, 'the terminal');
  const shell = s.shells[0];
  shell.say({ type: 'progress', text: 'Creating your toolbox pod.' });
  await statusSays(s.page, 'Creating your toolbox pod.');
  shell.say({ type: 'notice', id: 'outdated', text: 'Your toolbox image is older than this page.' });
  shell.say({ type: 'progress', text: 'Set up 2 contexts.' });
  await statusSays(s.page, 'Set up 2 contexts.');
  assert.equal(await notices(s.page).innerText(), 'Your toolbox image is older than this page.');
  await until(async () => (await shown(s.page)).includes('Creating your toolbox pod.'), 'the note in the terminal');
  await until(async () => (await shown(s.page)).includes('Your toolbox image is older'), 'the warning in the terminal');
  // Open keeps them on show.
  shell.open();
  await s.page.locator('.xterm-helper-textarea').focus();
  await taking(s);
  assert.equal(await notices(s.page).innerText(), 'Your toolbox image is older than this page.');
  assert.equal(await status(s.page).innerText(), 'Set up 2 contexts.');
  // It has nothing more to say.
  assert.ok(await s.page.locator('#more').isHidden());
});

test('a warning opens to its details, stays through a reconnection, and goes when the server says so', async (t) => {
  const s = await connected(t, { size: { width: 1000, height: 600 } });
  const missed = {
    type: 'notice',
    id: 'missed',
    text: '2 clusters could not be added.',
    details: ['ns1/b: HTTP 500 <b>could not login with signer</b>', 'vcf context create --endpoint supervisor.example.com'],
  };
  s.shells[0].say(missed);
  await notices(s.page).filter({ hasText: missed.text }).waitFor();
  const details = s.page.locator('#details');
  assert.ok(await details.isHidden());
  await s.page.locator('#more').click();
  for (const line of [missed.text, ...missed.details]) {
    assert.ok((await details.innerText()).includes(line), line);
  }
  // Over the terminal, which keeps its size and so its connection.
  await s.page.waitForTimeout(700);
  assert.equal(s.shells.length, 1);
  await s.page.keyboard.press('Escape');
  await details.waitFor({ state: 'hidden' });
  await s.page.keyboard.type('a');
  await until(() => s.shells[0].typed === 'a', 'the terminal has the focus again');

  await s.page.locator('#reconnect').click();
  await until(() => s.shells.length === 2, 'the reconnection');
  assert.equal(await notices(s.page).innerText(), missed.text);
  // Another warning does not replace it; one with its id does, and one without text takes it away.
  s.shells[1].say({ type: 'notice', id: 'outdated', text: 'An earlier image.' });
  s.shells[1].say({ ...missed, text: '1 cluster could not be added.' });
  await notices(s.page).filter({ hasText: '1 cluster could not be added. An earlier image.' }).waitFor();
  await s.page.locator('#more').click();
  s.shells[1].say({ type: 'notice', id: 'missed' });
  await details.waitFor({ state: 'hidden' });
  assert.equal(await notices(s.page).innerText(), 'An earlier image.');
});

test('signing out takes the warnings with it', async (t) => {
  const s = await connected(t);
  s.shells[0].say({ type: 'notice', id: 'missed', text: '1 cluster could not be added.', details: ['ns1/b: HTTP 500'] });
  await notices(s.page).filter({ hasText: 'could not be added' }).waitFor();
  s.shells[0].say({ type: 'exit', text: 'You signed out.', code: 'signin' });
  await s.page.locator('#signin').waitFor();
  assert.equal(await notices(s.page).innerText(), '');
  assert.ok(await s.page.locator('#more').isHidden());
});

test('a connection that ends says why, takes no input, and Reconnect opens a new one', async (t) => {
  const s = await connected(t);
  s.shells[0].say({ type: 'exit', text: 'Your toolbox pod was deleted.' });
  await statusSays(s.page, 'Your toolbox pod was deleted.');
  await until(async () => (await shown(s.page)).includes('Your toolbox pod was deleted.'), 'the reason in the terminal');
  assert.ok(await s.page.locator('#signin').isHidden());
  await s.page.keyboard.type('x');
  await s.page.waitForTimeout(200);
  assert.equal(s.shells[0].typed, '');
  await s.page.locator('#reconnect').click();
  await until(() => s.shells.length === 2, 'the new connection');
  await s.page.locator('.xterm-helper-textarea').focus();
  await taking(s);
});

test('a ticket the server refuses is said, and no connection is opened', async (t) => {
  const s = await open(t, { api: { ticket: [502, { error: 'Could not check your session with vCenter: boom' }] } });
  await statusSays(s.page, 'Could not check your session with vCenter: boom');
  assert.equal(s.shells.length, 0);
  assert.ok(await s.page.locator('#signin').isHidden());
});

test('a ticket refused for want of a sign-in asks for the password', async (t) => {
  const s = await open(t, { api: { ticket: [401, { error: 'Sign in to open a terminal.', code: 'signin' }] } });
  await s.page.locator('#signin').waitFor();
  await statusSays(s.page, 'Sign in to open a terminal.');
  assert.equal(s.shells.length, 0);
});

test('a ticket that comes back after a newer attempt started is not used', async (t) => {
  const tickets = [];
  const s = await open(t, {
    api: {
      ticket: () =>
        new Promise((resolve) => tickets.push((name) => resolve([200, { ticket: name }]))),
    },
  });
  await until(() => tickets.length === 1, 'the first ticket asked for');
  await s.page.locator('#reconnect').click();
  await until(() => tickets.length === 2, 'the second ticket asked for');
  tickets[1]('second');
  await until(() => s.shells.length === 1, 'the connection');
  tickets[0]('first');
  await s.page.waitForTimeout(300);
  assert.deepEqual(
    s.shells.map((x) => x.ticket),
    ['second'],
  );
});

/** Stops PAGE's clock: from now on its timers fire only when the test moves time on. */
async function pause(page) {
  await page.clock.pauseAt(await page.evaluate(() => Date.now() + 500));
}

test('three quick drops in a row reconnect, each a second later than the last; a fourth gives up', async (t) => {
  const s = await connected(t, { clock: true });
  await pause(s.page);
  for (let n = 1; n <= 3; n++) {
    s.shells.at(-1).drop();
    // The page must have seen the drop, and set its timer, before time moves on.
    await s.seen({ closed: n });
    await s.page.clock.fastForward(1000 * n - 10);
    await s.page.waitForTimeout(100);
    assert.equal(s.shells.length, n, `not before ${n} s`);
    await s.page.clock.fastForward(10);
    await until(() => s.shells.length === n + 1, `reconnection ${n}`);
    // Each connection's one message is its open: a drop before it would not count as one.
    await s.seen({ messages: n + 1 });
  }
  s.shells.at(-1).drop();
  await s.seen({ closed: 4 });
  await s.page.clock.fastForward(10_000);
  await s.page.clock.resume();
  await statusSays(s.page, 'The connection closed.');
  assert.match(await shown(s.page), /The connection dropped: reconnecting\./);
  assert.equal(s.shells.length, 4);
  await s.page.locator('#reconnect').click();
  await until(() => s.shells.length === 5, 'Reconnect');
});

test('a connection that lasted over a minute reconnects again after it drops, a second later', async (t) => {
  const s = await connected(t, { clock: true });
  await pause(s.page);
  for (let n = 1; n <= 3; n++) {
    s.shells.at(-1).drop();
    await s.seen({ closed: n });
    await s.page.clock.fastForward(1000 * n);
    await until(() => s.shells.length === n + 1, `reconnection ${n}`);
    await s.seen({ messages: n + 1 });
  }
  await s.page.clock.fastForward(61_000);
  s.shells.at(-1).drop();
  await s.seen({ closed: 4 });
  await s.page.clock.fastForward(1000);
  await until(() => s.shells.length === 5, 'the reconnection after a long connection');
});

test('an open connection sends an empty frame every 30 seconds, so that no proxy idles it out', async (t) => {
  const s = await connected(t, { clock: true });
  const shell = s.shells[0];
  const frames = shell.frames;
  await s.page.clock.fastForward(30_000);
  await until(() => shell.frames === frames + 1, 'a keepalive');
  await s.page.clock.fastForward(30_000);
  await until(() => shell.frames === frames + 2, 'another keepalive');
  assert.equal(shell.typed, '');
});

test('Sign out and delete toolbox goes back to asking after 5 seconds without a second click', async (t) => {
  const s = await connected(t, { clock: true });
  const button = s.page.locator('#signout');
  await button.click();
  assert.equal((await button.innerText()).trim(), 'Click again: delete pod, files and shell');
  await s.page.clock.fastForward(5000);
  await until(async () => (await button.innerText()).trim() === 'Sign out and delete toolbox', 'the label back');
  // So the next click only asks again.
  await button.click();
  await s.page.waitForTimeout(200);
  assert.ok(!s.calls.includes('signout'), String(s.calls));
  assert.equal(s.shells.length, 1);
});
