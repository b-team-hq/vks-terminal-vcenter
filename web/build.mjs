// Builds the page into the server's webui/dist, which the server embeds: index.html, app.js,
// app.css, icon.png, and THIRD-PARTY.txt with the licences of the bundled packages.
import { build } from 'esbuild';
import { copyFileSync, mkdirSync, readFileSync, writeFileSync } from 'node:fs';

const out = '../server/internal/webui/dist';
mkdirSync(out, { recursive: true });

await build({
  entryPoints: { app: 'src/main.ts' },
  bundle: true,
  minify: true,
  format: 'iife',
  target: 'es2020',
  outdir: out,
  legalComments: 'none',
  logLevel: 'warning',
});
copyFileSync('src/index.html', `${out}/index.html`);
copyFileSync('public/icon.png', `${out}/icon.png`);

const bundled = ['@xterm/xterm', '@xterm/addon-fit', '@xterm/addon-unicode11', '@xterm/addon-webgl'];
const notices = bundled.map((name) => {
  const { version, license } = JSON.parse(readFileSync(`node_modules/${name}/package.json`, 'utf8'));
  return `${name} ${version} (${license})\n\n${readFileSync(`node_modules/${name}/LICENSE`, 'utf8').trim()}\n`;
});
writeFileSync(
  `${out}/THIRD-PARTY.txt`,
  'VKS Terminal for vCenter bundles these packages in app.js and app.css.\n\n' + notices.join('\n' + '-'.repeat(72) + '\n\n'),
);
console.log(`built ${out}`);
