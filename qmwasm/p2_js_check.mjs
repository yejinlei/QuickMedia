// Extracts the inline <script> blocks from docs/index.html and syntax-checks
// each with new Function() so a typo cannot ship into the demo page.
//
// Run: node qmwasm/p2_js_check.mjs
import { readFileSync } from 'node:fs';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

const here = path.dirname(fileURLToPath(import.meta.url));
const html = readFileSync(path.join(here, '..', 'docs', 'index.html'), 'utf8');

const blocks = [...html.matchAll(/<script(?![^>]*\bsrc=)[^>]*>([\s\S]*?)<\/script>/g)];
console.log('inline script blocks:', blocks.length);
let fail = 0;
blocks.forEach((b, i) => {
  const src = b[1];
  if (!src.trim()) return;
  try {
    new Function(src);
    console.log(`block ${i}: OK (${src.length} chars)`);
  } catch (e) {
    fail++;
    console.error(`block ${i}: SYNTAX ERROR -> ${e.message}`);
    const line = src.split('\n');
    const m = /<anonymous>:(\d+):(\d+)/.exec(e.stack || '');
    if (m) console.error('  near:', line[Number(m[1]) - 1]);
  }
});

// Also check that the P2 entry points are actually defined in the last block.
const last = blocks.length ? blocks[blocks.length - 1][1] : '';
for (const fn of ['p2Start', 'p2Stop', 'p2OnSourceChange', 'p2OnFile', 'p2FetchSource',
  'p2PlayMSE', 'p2RenderWebCodecs', 'updatePushCmds', 'demoBase']) {
  if (new RegExp('function ' + fn + '\\b').test(last)) console.log('  defines ' + fn + ': OK');
  else { console.error('  MISSING function: ' + fn); fail++; }
}
// Guard against duplicate function definitions in the P2 block.
const defs = [...last.matchAll(/function (\w+)\s*\(/g)].map(m => m[1]);
const dupes = defs.filter((d, i) => defs.indexOf(d) !== i);
if (dupes.length) { console.error('duplicate function defs:', [...new Set(dupes)]); fail++; }

process.exit(fail ? 1 : 0);
