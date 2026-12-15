// © Broadcom. All Rights Reserved.
// The term "Broadcom" refers to Broadcom Inc. and/or its subsidiaries.
// SPDX-License-Identifier: Apache-2.0

// The page of VKS Terminal for vCenter, shown in the vSphere Client. vCenter says who the user is
// (the session token from the vSphere Client SDK goes with every call); the user types their
// password once, which the server passes to the Supervisor and drops; then a terminal opens in the
// user's toolbox pod.
import { Terminal } from '@xterm/xterm';
import { FitAddon } from '@xterm/addon-fit';
import { Unicode11Addon } from '@xterm/addon-unicode11';
import { WebglAddon } from '@xterm/addon-webgl';
import '@xterm/xterm/css/xterm.css';
import './style.css';

interface Sdk {
  initialize(ready: () => void): void;
  app: {
    getSessionInfo(callback: (info: { sessionToken?: string }) => void): void;
    getTheme?(): { name?: string } | undefined;
  };
}

declare global {
  interface Window {
    htmlClientSdk?: Sdk;
  }
}

interface Info {
  user: string;
  fullName?: string;
  signedIn: boolean;
  expires?: string;
  pod: string;
  version: string;
}

/** What the server says over the terminal connection, in text frames. */
interface Message {
  type: 'progress' | 'notice' | 'open' | 'exit' | 'ping';
  text?: string;
  code?: string;
}

class ApiError extends Error {
  constructor(
    message: string,
    readonly status: number,
    readonly code: string,
  ) {
    super(message);
  }
}

/** The sign-out button's label. */
const SIGN_OUT = 'Sign out and delete toolbox';

const $ = <T extends HTMLElement>(id: string) => document.getElementById(id) as T;
const encoder = new TextEncoder();

/**
 * How long after the shell is back the page still drops what is typed. The pod's terminal holds
 * keys until the shell has attached, so without this the end of a word typed through a
 * reconnection would reach the shell on its own. It matches the redraw on reconnecting (see
 * ShellCommand in the server).
 */
const SETTLE_MS = 500;

function sessionToken(): Promise<string> {
  return new Promise((resolve, reject) => {
    const sdk = window.htmlClientSdk;
    if (!sdk) {
      reject(new Error('Open VKS Terminal from the vSphere Client.'));
      return;
    }
    sdk.app.getSessionInfo((info) =>
      info?.sessionToken ? resolve(info.sessionToken) : reject(new Error('The vSphere Client gave no session: reload the page.')),
    );
  });
}

/** Calls the server's API with the user's vSphere Client session. */
async function api<T>(path: string, body?: unknown): Promise<T> {
  const token = await sessionToken();
  const resp = await fetch(new URL(path, location.href), {
    method: 'POST',
    headers: { 'X-VC-Session': token, 'Content-Type': 'application/json' },
    body: body === undefined ? undefined : JSON.stringify(body),
  });
  const out = await resp.json().catch(() => ({}));
  if (!resp.ok) {
    throw new ApiError(out.error || `The server answered ${resp.status}.`, resp.status, out.code || '');
  }
  return out as T;
}

/** The password as base64 of its UTF-8 bytes: the server decodes it into bytes it can clear. */
function base64(text: string): string {
  let s = '';
  for (const b of encoder.encode(text)) {
    s += String.fromCharCode(b);
  }
  return btoa(s);
}

const errorText = (e: unknown) => (e instanceof Error ? e.message : String(e));

/** The terminal, and its connection to the user's toolbox pod. */
class Console {
  readonly term = new Terminal({
    allowProposedApi: true,
    cursorBlink: true,
    fontFamily: '"Cascadia Mono", Menlo, Consolas, "DejaVu Sans Mono", monospace',
    fontSize: 13,
    scrollback: 5000,
    theme: { background: '#17242b', foreground: '#e9ecef', cursor: '#e9ecef' },
  });
  private readonly fit = new FitAddon();
  private ws?: WebSocket;
  private size = '';
  private connected = false;
  private retries = 0;
  private openedAt = 0;
  /** The last progress note, such as the contexts set up: the shell's redraw wipes it from the screen. */
  private note = '';
  /**
   * Warnings for this connection (an earlier toolbox image, contexts that could not be set up), kept
   * on show while it is open.
   */
  private notices: string[] = [];
  private keepalive?: ReturnType<typeof setInterval>;
  private resizeTimer?: ReturnType<typeof setTimeout>;
  /** The reconnection after a dropped connection, while it waits. */
  private retryTimer?: ReturnType<typeof setTimeout>;
  /** Counts connection attempts: each connect, and each close, starts a new one. */
  private attempt = 0;
  /** Typed input goes to the shell from this time on, while connected. */
  private readyAt = 0;
  private readyTimer?: ReturnType<typeof setTimeout>;
  /** The user has been told that what they type is not sent, until input is taken again. */
  private told = false;

  constructor(
    private readonly el: HTMLElement,
    private readonly events: { state(text: string): void; signin(): void },
  ) {
    this.term.loadAddon(this.fit);
    this.term.loadAddon(new Unicode11Addon());
    this.term.unicode.activeVersion = '11';
    this.term.open(el);
    try {
      this.term.loadAddon(new WebglAddon());
    } catch {
      // The DOM renderer stays.
    }
    this.term.onData((d) => this.send(encoder.encode(d)));
    this.term.onBinary((d) => this.send(Uint8Array.from(d, (c) => c.charCodeAt(0) & 0xff)));
    new ResizeObserver(() => this.resized()).observe(el);
  }

  /**
   * Sends what was typed or pasted, if the shell takes it now. Otherwise it is dropped, never kept
   * for later, and the status line says so.
   */
  private send(b: Uint8Array): void {
    if (this.connected && this.ws?.readyState === WebSocket.OPEN && Date.now() >= this.readyAt) {
      this.ws.send(b);
      return;
    }
    if (!this.told) {
      this.told = true;
      this.events.state('Not connected: what you type is not sent until the terminal is back.');
    }
  }

  /** Opens a connection to the user's shell, at the terminal's size. */
  async connect(): Promise<void> {
    this.close();
    // This attempt, until another (or close) starts: a ticket that comes back later is dropped.
    const attempt = this.attempt;
    this.el.hidden = false;
    this.fit.fit();
    this.notices = [];
    this.told = false;
    this.events.state('Connecting…');
    let ticket: string;
    try {
      ticket = (await api<{ ticket: string }>('api/ticket')).ticket;
    } catch (e) {
      if (attempt === this.attempt) {
        this.ended(errorText(e), e instanceof ApiError ? e.code : '');
      }
      return;
    }
    if (attempt !== this.attempt) {
      return; // superseded while the ticket was on its way
    }
    const { rows, cols } = this.term;
    this.size = `${rows}x${cols}`;
    const url = new URL(`api/terminal?ticket=${encodeURIComponent(ticket)}&rows=${rows}&cols=${cols}`, location.href);
    url.protocol = url.protocol === 'http:' ? 'ws:' : 'wss:';
    const ws = new WebSocket(url);
    ws.binaryType = 'arraybuffer';
    this.ws = ws;
    ws.onmessage = (ev: MessageEvent<ArrayBuffer | string>) => {
      if (ws !== this.ws) {
        return;
      }
      if (typeof ev.data !== 'string') {
        this.term.write(new Uint8Array(ev.data));
        return;
      }
      const m = JSON.parse(ev.data) as Message;
      switch (m.type) {
        case 'progress':
          this.term.write(`\x1b[2m${m.text}\x1b[0m\r\n`);
          this.note = m.text ?? '';
          this.events.state(this.shown());
          break;
        case 'notice':
          this.term.write(`\x1b[33m${m.text}\x1b[0m\r\n`);
          this.notices.push(m.text ?? '');
          this.events.state(this.shown());
          break;
        case 'open':
          this.connected = true;
          this.openedAt = Date.now();
          this.readyAt = this.openedAt + SETTLE_MS;
          if (!this.told) {
            this.events.state(this.shown());
          }
          this.readyTimer = setTimeout(() => {
            if (this.told) {
              this.told = false;
              this.events.state(this.shown());
            }
          }, SETTLE_MS);
          this.term.focus();
          this.resized();
          break;
        case 'exit':
          this.ended(m.text || 'The connection ended.', m.code || '');
          break;
      }
    };
    ws.onclose = () => {
      if (ws !== this.ws) {
        return;
      }
      const was = this.connected;
      this.stop();
      if (was && (Date.now() - this.openedAt > 60_000 || this.retries < 3)) {
        // A dropped connection (a sleeping laptop, a proxy) goes back to the same shell.
        this.retries = Date.now() - this.openedAt > 60_000 ? 1 : this.retries + 1;
        this.term.write('\r\n\x1b[2mThe connection dropped: reconnecting.\x1b[0m\r\n');
        this.retryTimer = setTimeout(() => void this.connect(), 1000 * this.retries);
      } else if (was || this.ws) {
        this.ended('The connection closed.', '');
      }
    };
    // Something that types nothing, every 30 seconds, so that no proxy idles the connection out.
    this.keepalive = setInterval(() => ws.readyState === WebSocket.OPEN && ws.send(new Uint8Array(0)), 30_000);
  }

  /** The status line: the warnings, then the last progress note. */
  private shown(): string {
    return [...this.notices, this.note].filter(Boolean).join(' ');
  }

  private ended(text: string, code: string): void {
    this.stop();
    this.ws = undefined;
    this.term.write(`\r\n\x1b[31m${text}\x1b[0m\r\n`);
    this.events.state(text);
    // The reason stays in the status line: it says already that nothing is sent.
    this.told = true;
    if (code === 'signin') {
      this.events.signin();
    }
  }

  private stop(): void {
    this.connected = false;
    clearInterval(this.keepalive);
    clearTimeout(this.readyTimer);
  }

  /**
   * Closes the connection, and drops an attempt or a retry still under way; the shell goes on in
   * the pod.
   */
  close(): void {
    this.attempt++;
    clearTimeout(this.retryTimer);
    const ws = this.ws;
    this.ws = undefined;
    this.stop();
    ws?.close();
  }

  /**
   * A vSphere Pod cannot resize a connected shell, so once the size settles the page connects
   * again at the new size, back to the same shell, which redraws.
   */
  private resized(): void {
    if (this.el.hidden) {
      return;
    }
    this.fit.fit();
    clearTimeout(this.resizeTimer);
    this.resizeTimer = setTimeout(() => {
      if (this.connected && this.size !== `${this.term.rows}x${this.term.cols}`) {
        void this.connect();
      }
    }, 400);
  }

  hide(): void {
    this.close();
    this.el.hidden = true;
  }

  /**
   * Clears what the terminal shows, and its scrollback, so that the next person at this browser
   * cannot scroll back through a session that has ended. After what is still being written.
   */
  clear(): void {
    this.term.write('', () => this.term.reset());
  }
}

class Page {
  private info?: Info;
  private readonly console: Console;
  /** Set for five seconds after a first click on Sign out and delete toolbox. */
  private signOutArmed?: ReturnType<typeof setTimeout>;
  /** The last sign-out could not delete the toolbox pod: the button tries again, unasked. */
  private deletePending = false;

  constructor() {
    this.console = new Console($('terminal'), {
      state: (text) => this.status(text),
      signin: () => this.askPassword(),
    });
    $<HTMLFormElement>('signin').addEventListener('submit', (ev) => {
      ev.preventDefault();
      void this.signIn();
    });
    $('reconnect').addEventListener('click', () => void this.console.connect());
    $('signout').addEventListener('click', () => void this.signOut());
  }

  async start(): Promise<void> {
    const theme = window.htmlClientSdk?.app.getTheme?.()?.name;
    document.body.classList.toggle('dark', theme === 'dark');
    try {
      this.show(await api<Info>('api/session'));
    } catch (e) {
      this.fail(errorText(e));
      return;
    }
    if (this.info?.signedIn) {
      void this.console.connect();
    } else {
      this.askPassword();
    }
  }

  private show(info: Info): void {
    this.info = info;
    $('user').textContent = info.user;
    $('user').title = `${info.fullName || info.user} · toolbox pod ${info.pod} · VKS Terminal for vCenter ${info.version}`;
    const until = info.expires ? new Date(info.expires) : undefined;
    $('expires').textContent = until ? `signed in until ${until.toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' })}` : '';
    $<HTMLButtonElement>('reconnect').hidden = !info.signedIn;
    // Shown signed out too: it deletes a toolbox pod that is still there.
    $<HTMLButtonElement>('signout').hidden = false;
  }

  private status(text: string): void {
    $('status').textContent = text;
  }

  private fail(text: string): void {
    $('message').textContent = text;
    $('message').hidden = false;
    $('signin').hidden = true;
    this.console.hide();
  }

  /**
   * Asks for the password: the user is signed out (by hand, after idle time or at expiry, which all
   * delete the toolbox pod) or never signed in. The earlier session's output is cleared.
   */
  private askPassword(): void {
    this.console.hide();
    this.console.clear();
    if (this.info) {
      this.show({ ...this.info, signedIn: false, expires: undefined });
      $('signin-user').textContent = this.info.user;
    }
    $('signin').hidden = false;
    $('password').focus();
  }

  private async signIn(): Promise<void> {
    const input = $<HTMLInputElement>('password');
    const button = $<HTMLButtonElement>('signin-button');
    const password = input.value;
    input.value = '';
    if (!password) {
      return;
    }
    button.disabled = true;
    $('signin-error').textContent = '';
    try {
      this.show(await api<Info>('api/signin', { password: base64(password) }));
      $('signin').hidden = true;
      void this.console.connect();
    } catch (e) {
      if (e instanceof ApiError && (e.code === 'session' || e.code === 'privilege')) {
        this.fail(e.message);
      } else {
        $('signin-error').textContent = errorText(e);
        input.focus();
      }
    } finally {
      button.disabled = false;
    }
  }

  /**
   * Signs out and deletes the toolbox pod: the server forgets the user's sign-in, so that nobody at
   * this browser can get a toolbox with the user's access without the password, and the pod, which
   * holds the tokens kubectl uses, goes with its files, shell and programs. A second click within
   * five seconds confirms; trying again after a deletion that failed needs no second click.
   */
  private async signOut(): Promise<void> {
    const button = $<HTMLButtonElement>('signout');
    if (!this.deletePending && !this.signOutArmed) {
      button.textContent = 'Click again: delete pod, files and shell';
      this.signOutArmed = setTimeout(() => {
        this.signOutArmed = undefined;
        button.textContent = SIGN_OUT;
      }, 5000);
      return;
    }
    clearTimeout(this.signOutArmed);
    this.signOutArmed = undefined;
    button.textContent = SIGN_OUT;
    button.disabled = true;
    try {
      this.console.hide();
      this.show(await api<Info>('api/signout'));
      this.deletePending = false;
      this.status('Signed out, and your toolbox pod was deleted with its files and shell. Sign in to start a new one.');
      this.askPassword();
    } catch (e) {
      if (e instanceof ApiError && e.code === 'pending') {
        // Signed out all the same.
        this.deletePending = true;
        this.status(e.message);
        this.askPassword();
        button.textContent = 'Try deleting again';
      } else {
        this.status(errorText(e));
      }
    } finally {
      button.disabled = false;
    }
  }
}

const page = new Page();
const sdk = window.htmlClientSdk;
if (sdk) {
  sdk.initialize(() => void page.start());
} else {
  $('message').textContent = 'Open VKS Terminal from the vSphere Client: this page needs its session.';
  $('message').hidden = false;
}
