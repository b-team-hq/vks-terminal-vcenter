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
  /** Of a notice: it takes the place of the one before it with this id; without text, it only takes that away. */
  id?: string;
  details?: string[];
}

/** A warning from the server, and what it opens to. With signin, its text says to sign in again. */
interface Notice {
  text: string;
  details: string[];
  signin: boolean;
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

/** The words of a notice that become a link to the sign-in form. */
const AGAIN = 'Sign in again';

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

/** A size in bytes for people: 12 bytes, 3.4 KB, 5.6 MB, 1.2 GB. */
function sizeText(n: number): string {
  const units = ['bytes', 'KB', 'MB', 'GB', 'TB'];
  let i = 0;
  let v = n;
  while (v >= 1000 && i < units.length - 1) {
    v /= 1000;
    i++;
  }
  return i === 0 ? `${n} bytes` : `${v.toFixed(1)} ${units[i]}`;
}

/** What vks-terminal-files put in the toolbox pod answered, as the server passes it on. */
interface UploadAnswer {
  done?: boolean;
  error?: string;
  code?: string;
  saved?: string[];
}

/**
 * Files chosen together. An upload checks and sends one batch from start to end, so that what was
 * checked is what is sent, whatever else happens on the page meanwhile.
 */
interface Batch {
  readonly files: readonly File[];
  /** The folder in the home folder they go to, as it was when the user clicked Upload. */
  dir: string;
  /** The names that exist in the toolbox: Replace sends the batch all the same. */
  readonly replace: Set<string>;
  cancelled: boolean;
}

/**
 * Upload files, and files dropped on the terminal: each file goes to the server's api/upload, which
 * passes it to vks-terminal-files put in the user's toolbox pod. The server is asked first whether
 * the files would be taken (check=true: their names, files they would replace, the room), because
 * a refusal halfway through a large request may reach the browser only as a broken connection;
 * then each file is sent as the request's body, streamed from disk by the browser, with progress.
 * A file that would replace one is sent only after the user clicks Replace. While a batch is
 * checked or sent, no other can be chosen.
 */
class Uploads {
  private batch?: Batch;
  private xhr?: XMLHttpRequest;
  private busy = false;

  constructor(private readonly ok: () => boolean) {
    const input = $<HTMLInputElement>('upload-input');
    $('upload').addEventListener('click', () => input.click());
    input.addEventListener('change', () => {
      // The button is off while busy, but the browser's file dialog may have been open already.
      if (!this.busy) {
        this.stage(Array.from(input.files ?? []), '');
      }
      input.value = ''; // the same file can be chosen again
    });
    $('upload-go').addEventListener('click', () => void this.check());
    $<HTMLInputElement>('upload-dir').addEventListener('keydown', (ev) => ev.key === 'Enter' && void this.check());
    $('upload-replace').addEventListener('click', () => void (this.batch && !this.busy && this.send(this.batch)));
    $('upload-cancel').addEventListener('click', () => this.cancel());
    const term = $('terminal');
    const over = (ev: DragEvent) => {
      if (!ev.dataTransfer?.types.includes('Files')) {
        return;
      }
      ev.preventDefault();
      const take = this.ok() && !this.busy;
      ev.dataTransfer.dropEffect = take ? 'copy' : 'none';
      term.classList.toggle('drop', take);
    };
    term.addEventListener('dragenter', over);
    term.addEventListener('dragover', over);
    term.addEventListener('dragleave', () => term.classList.remove('drop'));
    term.addEventListener('drop', (ev) => {
      ev.preventDefault();
      term.classList.remove('drop');
      if (!this.ok() || this.busy || !ev.dataTransfer) {
        return;
      }
      const files: File[] = [];
      const folders: string[] = [];
      for (const item of Array.from(ev.dataTransfer.items)) {
        const entry = item.kind === 'file' ? item.webkitGetAsEntry?.() : null;
        const file = item.kind === 'file' ? item.getAsFile() : null;
        if (entry?.isDirectory) {
          folders.push(entry.name);
        } else if (file) {
          files.push(file);
        }
      }
      this.stage(files, folders.length ? `Folders cannot be uploaded yet, so ${folders.join(', ')} was left out.` : '');
    });
  }

  private bar(text: string, { where = false, go = false, replace = false, progress = false, close = 'Cancel' } = {}): void {
    $('upload-bar').hidden = false;
    $('upload-bar').classList.toggle('failed', false);
    $('upload-text').textContent = text;
    $('upload-where').hidden = !where;
    $('upload-go').hidden = !go;
    $('upload-replace').hidden = !replace;
    $('upload-progress').hidden = !progress;
    $('upload-cancel').textContent = close;
  }

  /** Notes whether a batch is being checked or sent, and turns Upload files off meanwhile. */
  private setBusy(busy: boolean): void {
    this.busy = busy;
    $<HTMLButtonElement>('upload').disabled = busy;
  }

  private result(ok: boolean, text: string): void {
    this.setBusy(false);
    this.bar(text, { close: 'Dismiss' });
    $('upload-bar').classList.toggle('failed', !ok);
  }

  private filesText({ files }: Batch): string {
    const total = files.reduce((n, f) => n + f.size, 0);
    return files.length === 1 ? `${files[0].name} (${sizeText(total)})` : `${files.length} files (${sizeText(total)})`;
  }

  private stage(files: File[], skipped: string): void {
    if (!files.length) {
      if (skipped) {
        this.result(false, skipped);
      }
      return;
    }
    this.batch = { files, dir: '', replace: new Set(), cancelled: false };
    this.bar(`Upload ${this.filesText(this.batch)}${skipped ? ` (${skipped})` : ''}`, { where: true, go: true });
    $('upload-dir').focus();
  }

  private dir(): string {
    return $<HTMLInputElement>('upload-dir')
      .value.trim()
      .replace(/^~\/?/, '')
      .replace(/\/+$/, '');
  }

  /** Asks whether every file would be taken; offers Replace for files that exist. */
  private async check(): Promise<void> {
    const batch = this.batch;
    if (!batch || this.busy) {
      return;
    }
    this.setBusy(true);
    batch.dir = this.dir();
    this.bar(`Checking ${this.filesText(batch)}…`);
    const exists: string[] = [];
    try {
      for (const f of batch.files) {
        const q = new URLSearchParams({ name: f.name, dir: batch.dir, check: 'true', size: String(f.size) });
        const a = await this.post(q, null);
        if (batch.cancelled) {
          return;
        }
        if (a.code === 'exists') {
          exists.push(f.name);
        } else if (!a.done) {
          this.result(false, `Nothing uploaded: ${a.error || 'the toolbox refused it'}.`);
          return;
        }
      }
    } catch (e) {
      this.result(false, `Nothing uploaded: ${errorText(e)}.`);
      return;
    }
    if (exists.length) {
      this.setBusy(false);
      exists.forEach((n) => batch.replace.add(n));
      const where = batch.dir ? `~/${batch.dir}/` : '~/';
      this.bar(`${exists.map((n) => where + n).join(', ')} already ${exists.length === 1 ? 'exists' : 'exist'} in your toolbox. Replace?`, {
        replace: true,
      });
      return;
    }
    await this.send(batch);
  }

  /** Sends the batch's files, one request each, and says what was saved. */
  private async send(batch: Batch): Promise<void> {
    this.setBusy(true);
    const { files, dir } = batch;
    const total = files.reduce((n, f) => n + f.size, 0);
    const saved: string[] = [];
    let done = 0;
    const progress = $<HTMLProgressElement>('upload-progress');
    progress.max = total || 1;
    for (const f of files) {
      const show = (sent: number) => {
        const now = done + sent;
        progress.value = now;
        this.bar(`Uploading ${this.filesText(batch)} to ~/${dir}: ${total ? Math.floor((100 * now) / total) : 100}% (${sizeText(now)} of ${sizeText(total)})`, {
          progress: true,
        });
      };
      show(0);
      let a: UploadAnswer;
      try {
        const q = new URLSearchParams({ name: f.name, dir, replace: String(batch.replace.has(f.name)) });
        a = await this.post(q, f, show);
      } catch (e) {
        a = { error: errorText(e) };
      }
      if (batch.cancelled) {
        return;
      }
      if (!a.done) {
        const before = saved.length ? ` ${saved.map((s) => '~/' + s).join(', ')} ${saved.length === 1 ? 'was' : 'were'} uploaded before it.` : '';
        this.result(false, `Upload of ${f.name} failed: ${a.error || 'unknown error'}.${before}`);
        return;
      }
      saved.push(...(a.saved ?? []));
      done += f.size;
    }
    this.result(true, `Uploaded to your toolbox: ${saved.map((s) => '~/' + s).join(', ')}.`);
  }

  /** POSTs api/upload with query Q and BODY, with the user's session; resolves to the answer. */
  private async post(q: URLSearchParams, body: File | null, progress?: (sent: number) => void): Promise<UploadAnswer> {
    const token = await sessionToken();
    return new Promise((resolve, reject) => {
      const xhr = new XMLHttpRequest();
      this.xhr = xhr;
      xhr.open('POST', new URL(`api/upload?${q}`, location.href));
      xhr.setRequestHeader('X-VC-Session', token);
      xhr.setRequestHeader('Content-Type', 'application/octet-stream');
      xhr.responseType = 'json';
      if (progress) {
        xhr.upload.onprogress = (ev) => progress(ev.loaded);
      }
      xhr.onload = () => {
        const out = (xhr.response ?? {}) as UploadAnswer;
        if (xhr.status === 401) {
          reject(new Error(out.error || 'your session has ended: sign in again'));
          return;
        }
        resolve(xhr.status >= 200 && xhr.status < 300 ? out : { ...out, error: out.error || `the server answered ${xhr.status}` });
      };
      xhr.onerror = () => reject(new Error('the connection to the server broke off'));
      xhr.onabort = () => reject(new Error('cancelled'));
      xhr.send(body);
    });
  }

  cancel(): void {
    if (this.busy) {
      if (this.batch) {
        this.batch.cancelled = true;
      }
      this.xhr?.abort();
      this.result(false, 'Upload cancelled. A file not finished was not saved; files finished before it were.');
      return;
    }
    $('upload-bar').hidden = true;
    this.batch = undefined;
  }
}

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
   * Warnings by id (an earlier toolbox image, clusters the sign-in could not get), on show until the
   * server takes them away or the user is signed out.
   */
  private readonly notices = new Map<string, Notice>();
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
    private readonly events: { state(text: string): void; notices(all: Notice[]): void; signin(): void },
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
          this.events.state(this.note);
          break;
        case 'notice':
          this.notice(m.id ?? '', { text: m.text ?? '', details: m.details ?? [], signin: m.code === 'signin' });
          break;
        case 'open':
          this.connected = true;
          this.openedAt = Date.now();
          this.readyAt = this.openedAt + SETTLE_MS;
          if (!this.told) {
            this.events.state(this.note);
          }
          this.readyTimer = setTimeout(() => {
            if (this.told) {
              this.told = false;
              this.events.state(this.note);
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

  /**
   * Takes in a warning. The server sends those that still hold on every connection, so they stay on
   * show through a reconnection, and the terminal says only a new one, before the shell opens.
   */
  private notice(id: string, n: Notice): void {
    // Not into the shell's own screen once it is open.
    if (n.text && n.text !== this.notices.get(id)?.text && !this.connected) {
      this.term.write(`\x1b[33m${n.text}\x1b[0m\r\n`);
    }
    if (n.text) {
      this.notices.set(id, n);
    } else {
      this.notices.delete(id);
    }
    this.events.notices([...this.notices.values()]);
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
   * cannot scroll back through a session that has ended. After what is still being written. Its
   * warnings go too.
   */
  clear(): void {
    this.notices.clear();
    this.events.notices([]);
    this.term.write('', () => this.term.reset());
  }
}

class Page {
  private info?: Info;
  private readonly console: Console;
  private readonly uploads: Uploads;
  /** Set for five seconds after a first click on Sign out and delete toolbox. */
  private signOutArmed?: ReturnType<typeof setTimeout>;
  /** The last sign-out could not delete the toolbox pod: until the next sign-in, the button tries again, unasked. */
  private deletePending = false;

  constructor() {
    this.console = new Console($('terminal'), {
      state: (text) => this.status(text),
      notices: (all) => this.notices(all),
      signin: () => this.askPassword(),
    });
    $<HTMLFormElement>('signin').addEventListener('submit', (ev) => {
      ev.preventDefault();
      void this.signIn();
    });
    $('reconnect').addEventListener('click', () => void this.console.connect());
    this.uploads = new Uploads(() => !!this.info?.signedIn && !$('terminal').hidden);
    $('signout').addEventListener('click', () => void this.signOut());
    $('again').addEventListener('click', () => this.form('over'));
    $('signin-cancel').addEventListener('click', () => this.form('hidden'));
    $('signin').addEventListener('keydown', (ev) => ev.key === 'Escape' && $('signin').classList.contains('over') && this.form('hidden'));
    $('more').addEventListener('click', () => this.details($('details').hidden));
    $('details-close').addEventListener('click', () => this.details(false));
    $('details').addEventListener('keydown', (ev) => ev.key === 'Escape' && this.details(false));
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
    $<HTMLButtonElement>('again').hidden = !info.signedIn;
    $<HTMLButtonElement>('reconnect').hidden = !info.signedIn;
    $<HTMLButtonElement>('upload').hidden = !info.signedIn;
    // Shown signed out too: it deletes a toolbox pod that is still there.
    $<HTMLButtonElement>('signout').hidden = false;
  }

  private status(text: string): void {
    $('status').textContent = text;
  }

  /** Shows the server's warnings, and offers what they open to. */
  private notices(all: Notice[]): void {
    $('notices').replaceChildren(
      ...all.flatMap((n) => {
        const [before, ...after] = n.signin ? n.text.split(AGAIN) : [n.text];
        if (after.length === 0) {
          return [`${before} `];
        }
        const link = document.createElement('button');
        link.type = 'button';
        link.className = 'link';
        link.textContent = AGAIN;
        link.addEventListener('click', () => this.form('over'));
        return [before, link, `${after.join(AGAIN)} `];
      }),
    );
    const more = all.filter((n) => n.details.length > 0);
    $('details-text').replaceChildren(
      ...more.flatMap((n) => [n.text, ...n.details].map((text, i) => {
        const p = document.createElement('p');
        p.appendChild(document.createElement(i === 0 ? 'strong' : 'span')).textContent = text;
        return p;
      })),
    );
    $('more').hidden = more.length === 0;
    if (more.length === 0 && !$('details').hidden) {
      this.details(false);
    }
  }

  /** Opens or closes the details of the warnings. */
  private details(open: boolean): void {
    $('details').hidden = !open;
    $('more').setAttribute('aria-expanded', String(open));
    if (open) {
      $('details-close').focus();
    } else {
      this.console.term.focus();
    }
  }

  /**
   * Shows the sign-in form: alone, for a user who is signed out, or over the terminal, for one who
   * signs in again. The server then keeps the toolbox pod and gives it the new tokens, and the shell
   * goes on; what is typed goes to the form meanwhile.
   */
  private form(show: 'alone' | 'over' | 'hidden'): void {
    const form = $('signin');
    form.hidden = show === 'hidden';
    form.classList.toggle('over', show === 'over');
    $('terminal').inert = show === 'over';
    $('signin-error').textContent = '';
    $<HTMLInputElement>('password').value = '';
    if (show === 'hidden') {
      this.console.term.focus();
      return;
    }
    if (!$('details').hidden) {
      this.details(false);
    }
    $('password').focus();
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
    this.uploads.cancel();
    $('upload-bar').hidden = true;
    this.console.hide();
    this.console.clear();
    if (this.info) {
      this.show({ ...this.info, signedIn: false, expires: undefined });
      $('signin-user').textContent = this.info.user;
    }
    this.form('alone');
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
    button.textContent = 'Signing in…';
    $('signin-error').textContent = '';
    try {
      this.show(await api<Info>('api/signin', { password: base64(password) }));
      // Whatever the button was about to do was about the toolbox before this sign-in.
      this.resetSignOut();
      this.form('hidden');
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
      button.textContent = 'Sign in';
    }
  }

  /**
   * Signs out and deletes the toolbox pod: the server forgets the user's sign-in, so that nobody at
   * this browser can get a toolbox with the user's access without the password, and the pod, which
   * holds the tokens kubectl uses, goes with its files, shell and programs. A second click within
   * five seconds confirms; trying again after a deletion that failed needs no second click, and
   * deletes nothing if the user has signed in again since, in another tab say.
   */
  private async signOut(): Promise<void> {
    const button = $<HTMLButtonElement>('signout');
    const retry = this.deletePending;
    if (!retry && !this.signOutArmed) {
      button.textContent = 'Click again: delete pod, files and shell';
      this.signOutArmed = setTimeout(() => {
        this.signOutArmed = undefined;
        button.textContent = SIGN_OUT;
      }, 5000);
      return;
    }
    this.resetSignOut();
    button.disabled = true;
    try {
      this.console.hide();
      this.show(await api<Info>('api/signout', { retry }));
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

  /** The button signs out again, and asks first. */
  private resetSignOut(): void {
    clearTimeout(this.signOutArmed);
    this.signOutArmed = undefined;
    this.deletePending = false;
    $('signout').textContent = SIGN_OUT;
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
