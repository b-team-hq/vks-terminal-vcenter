// © Broadcom. All Rights Reserved.
// The term "Broadcom" refers to Broadcom Inc. and/or its subsidiaries.
// SPDX-License-Identifier: Apache-2.0

// Tests of the built page (dist/) in a real browser, with a made-up vSphere Client SDK, server API
// and shell (harness.mjs): what is typed while the terminal reconnects, and its size.
import assert from 'node:assert/strict';
import { setTimeout as sleep } from 'node:timers/promises';
import { NOT_SENT, connected, status, taking, test, until } from './harness.mjs';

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
