// Syntax-checks the inline <script> blocks of the docs pages with new Function()
// so a typo cannot ship. Two pages carry inline scripts: index.html (landing +
// demo page, no p2 code) and qmwasm.html (the render lab the p2 code moved to).
//
// Run: node qmwasm/p2_js_check.mjs
import { readFileSync } from 'node:fs';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

const here = path.dirname(fileURLToPath(import.meta.url));
let fail = 0;

// Each page must define its own function surface. index.html keeps the demo
// helpers (demoBase, updatePushCmds) but no p2* code; qmwasm.html owns the P2
// render lab.
const PAGES = [
  {
    file: 'index.html',
    fns: ['updatePushCmds', 'demoBase', 'showView', 'demoProbeOrigin'],
    missingFns: ['p2Start', 'p2RenderWebCodecs'],
  },
  {
    file: 'qmwasm.html',
    fns: ['p2Start', 'p2Stop', 'p2OnSourceChange', 'p2OnFile', 'p2FetchSource',
      'p2PlayMSE', 'p2RenderWebCodecs', 'demoBase', 'rxRun', 'rxDownload',
      'tcRun', 'tcDownload'],
    missingFns: [],
  },
];

for (const page of PAGES) {
  const full = path.join(here, '..', 'docs', page.file);
  let html;
  try {
    html = readFileSync(full, 'utf8');
  } catch {
    fail++;
    console.error(page.file + ': CANNOT READ ' + full);
    continue;
  }
  const blocks = [...html.matchAll(/<script(?![^>]*\bsrc=)[^>]*>([\s\S]*?)<\/script>/g)];
  console.log(page.file + ': inline script blocks: ' + blocks.length);
  const last = blocks.length ? blocks[blocks.length - 1][1] : '';
  blocks.forEach((b, i) => {
    const src = b[1];
    if (!src.trim()) return;
    try {
      new Function(src);
      console.log('  block ' + i + ': OK (' + src.length + ' chars)');
    } catch (e) {
      fail++;
      console.error('  block ' + i + ': SYNTAX ERROR -> ' + e.message);
      const line = src.split('\n');
      const m = /<anonymous>:(\d+):(\d+)/.exec(e.stack || '');
      if (m) console.error('    near:', line[Number(m[1]) - 1]);
    }
  });

  for (const fn of page.fns) {
    if (new RegExp('function ' + fn + '\\b').test(last)) console.log('  defines ' + fn + ': OK');
    else { console.error('  MISSING function: ' + fn); fail++; }
  }
  for (const fn of page.missingFns) {
    if (html.includes(fn)) {
      console.error('  should not reference ' + fn + ' anymore');
      fail++;
    } else {
      console.log('  absent ' + fn + ': OK');
    }
  }
  // Guard against duplicate function definitions in the last block.
  const defs = [...last.matchAll(/function (\w+)\s*\(/g)].map(m => m[1]);
  const dupes = defs.filter((d, i) => defs.indexOf(d) !== i);
  if (dupes.length) {
    console.error('  duplicate function defs:', [...new Set(dupes)]);
    fail++;
  }
}

process.exit(fail ? 1 : 0);
