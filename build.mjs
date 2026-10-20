import * as esbuild from 'esbuild';
import * as sass from 'sass';
import * as fs from 'fs';
import * as path from 'path';
import { fileURLToPath } from 'url';

const __dirname = path.dirname(fileURLToPath(import.meta.url));
const isDev = process.argv.includes('--watch');
const outdir = path.join(__dirname, 'frontend', 'dist');

fs.mkdirSync(outdir, { recursive: true });

// Compile Sass
const sassResult = sass.compile(path.join(__dirname, 'frontend', 'styles.sass'), {
  loadPaths: [path.join(__dirname, 'node_modules')],
  silenceDeprecations: ['import', 'global-builtin', 'color-functions', 'if-function'],
});
fs.writeFileSync(path.join(outdir, 'styles.css'), sassResult.css);

// Copy HTML and static assets.
const copyTargets = [
  { src: path.join(__dirname, 'frontend', 'index.html'), dst: path.join(outdir, 'index.html') },
  { src: path.join(__dirname, 'frontend', 'assets', 'brand'), dst: path.join(outdir, 'brand') },
  { src: path.join(__dirname, 'frontend', 'assets', 'landing'), dst: path.join(outdir, 'landing') },
  { src: path.join(__dirname, 'frontend', 'assets', 'manifest.json'), dst: path.join(outdir, 'manifest.json') },
];
for (const target of copyTargets) {
  if (!fs.existsSync(target.src)) {
    continue;
  }
  fs.cpSync(target.src, target.dst, { recursive: true });
}

// Copy Bootstrap Icons fonts
const fontsDir = path.join(__dirname, 'node_modules', 'bootstrap-icons', 'font', 'fonts');
const fontsOut = path.join(outdir, 'fonts');
if (fs.existsSync(fontsDir)) {
  fs.mkdirSync(fontsOut, { recursive: true });
  for (const file of fs.readdirSync(fontsDir)) {
    fs.copyFileSync(path.join(fontsDir, file), path.join(fontsOut, file));
  }
}

// Build JS
const buildOptions = {
  entryPoints: [path.join(__dirname, 'frontend', 'main.tsx')],
  bundle: true,
  outfile: path.join(outdir, 'main.js'),
  jsx: 'automatic',
  jsxImportSource: 'preact',
  format: 'iife',
  sourcemap: true,
  minify: !isDev,
};

if (isDev) {
  const ctx = await esbuild.context(buildOptions);
  await ctx.watch();
} else {
  await esbuild.build(buildOptions);
}
