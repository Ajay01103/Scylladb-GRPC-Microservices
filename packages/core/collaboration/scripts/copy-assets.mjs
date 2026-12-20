// Copies non-TS assets (CSS) into dist after tsc emits JS + d.ts.
import { cpSync, existsSync, mkdirSync } from 'node:fs';
import { dirname, resolve } from 'node:path';
import { fileURLToPath } from 'node:url';

const here = dirname(fileURLToPath(import.meta.url));
const root = resolve(here, '..');
const assets = ['src/awareness/remote-cursors.css'];

for (const rel of assets) {
  const from = resolve(root, rel);
  if (!existsSync(from)) continue;
  const to = resolve(root, rel.replace(/^src\//, 'dist/'));
  mkdirSync(dirname(to), { recursive: true });
  cpSync(from, to);
}
