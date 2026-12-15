# Plugin

The page of VKS Terminal for vCenter: a vSphere Client remote plugin view that shows a terminal,
built with [xterm.js](https://xtermjs.org). The vSphere Client loads it in an iframe, through
vCenter's plugin proxy, from the server, which embeds it.

| File | What it is |
| --- | --- |
| `src/index.html` | The page; it loads the vSphere Client SDK from vCenter, not from this build |
| `src/main.ts` | The sign-in, the toolbox controls and the terminal connection |
| `src/style.css` | The page's look |
| `public/icon.png` | The plugin's icon in the vSphere Client |
| `test/` | Tests of the built page in Chrome: a made-up vSphere Client SDK, server and shell |
| `build.mjs` | Bundles the page with esbuild into `dist/`, and writes `THIRD-PARTY.txt` |

The page bundles four MIT-licensed packages, `@xterm/xterm` and its `fit`, `unicode11` and `webgl`
addons, exactly as `package-lock.json` pins them. Their licences are in `dist/THIRD-PARTY.txt`,
which the server serves next to the page and its image carries in `/licenses/page/`. esbuild,
TypeScript and playwright-core are build and test tools only.

## Build it

With npm and Node.js 22.14 or later:

```bash
make check   # the TypeScript type check
make test    # builds the page and tests it in Google Chrome ($CHROME for another Chromium)
TRACE_DIR=/tmp/traces make test   # also keeps a Playwright trace and screenshots of each test that fails
make         # dist/: index.html, app.js, app.css, icon.png, THIRD-PARTY.txt
```
