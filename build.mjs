import * as crypto from 'crypto';
import * as esbuild from 'esbuild';
import * as fs from 'fs';
import * as path from 'path';
import * as sass from 'sass';
import { fileURLToPath } from 'url';

// Builds frontend/dist from scratch: the old one is removed first, so nothing
// a previous build wrote (an older hashed bundle, a renamed asset) outlives
// it. The script and the stylesheet are named by a hash of their contents
// (main-<hash>.js, styles-<hash>.css), and index.html is written pointing at
// them — so a new build is new URLs, which the server lets browsers cache
// for good (hashedAsset in internal/server/server.go).

const __dirname = path.dirname(fileURLToPath(import.meta.url));
const outdir = path.join(__dirname, 'frontend', 'dist');

fs.rmSync(outdir, { recursive: true, force: true });
fs.mkdirSync(outdir, { recursive: true });

// Stylesheet, named by its content's hash. It stays at the top of dist, so
// the icon font's relative url("./fonts/…") still resolves.
const css = sass.compile(path.join(__dirname, 'frontend', 'styles.sass'), {
  loadPaths: [path.join(__dirname, 'node_modules')],
  silenceDeprecations: ['import', 'global-builtin', 'color-functions', 'if-function'],
}).css;
const cssName = `styles-${crypto.createHash('sha256').update(css).digest('hex').slice(0, 8)}.css`;
fs.writeFileSync(path.join(outdir, cssName), css);

// Script, named by esbuild's content hash.
const result = await esbuild.build({
  entryPoints: [path.join(__dirname, 'frontend', 'main.tsx')],
  bundle: true,
  outdir,
  entryNames: '[name]-[hash]',
  jsx: 'automatic',
  jsxImportSource: 'preact',
  format: 'iife',
  sourcemap: true,
  minify: true,
  metafile: true,
});
const jsName = Object.keys(result.metafile.outputs)
  .map((p) => path.basename(p))
  .find((n) => n.endsWith('.js'));
if (!jsName) throw new Error('esbuild wrote no .js output');

// index.html, pointing at this build's names. The source names the plain
// ones; a reference missing from it is a failed build, not a page that loads
// nothing.
let html = fs.readFileSync(path.join(__dirname, 'frontend', 'index.html'), 'utf8');
for (const [plain, hashed] of [['/static/styles.css', cssName], ['/static/main.js', jsName]]) {
  if (!html.includes(plain)) throw new Error(`frontend/index.html does not reference ${plain}`);
  html = html.replace(plain, `/static/${hashed}`);
}
fs.writeFileSync(path.join(outdir, 'index.html'), html);

// Assets served under their own names.
for (const [src, dst] of [
  [['frontend', 'assets', 'brand'], 'brand'],
  [['frontend', 'assets', 'landing'], 'landing'],
  [['frontend', 'assets', 'manifest.json'], 'manifest.json'],
  [['node_modules', 'bootstrap-icons', 'font', 'fonts'], 'fonts'],
]) {
  fs.cpSync(path.join(__dirname, ...src), path.join(outdir, dst), { recursive: true });
}

console.log(`built ${jsName}, ${cssName}`);
