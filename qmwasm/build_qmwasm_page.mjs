// Assemble docs/qmwasm.html — a standalone page for the qmwasm (Go js/wasm)
// demuxer and the P2 render lab, so docs/index.html stays a light landing page
// that only links to it.
//
// It reuses the real P2 code from docs/index.html by slicing the known line
// ranges rather than retyping it, so the two pages cannot drift apart in a
// copy/paste accident. Run after editing the P2 block in index.html:
//
//   node qmwasm/build_qmwasm_page.mjs
import { readFileSync, writeFileSync } from 'node:fs';

const INDEX = 'f:/src/QuickMedia/docs/index.html';
const OUT = 'f:/src/QuickMedia/docs/qmwasm.html';
const src = readFileSync(INDEX, 'utf8');
const lines = src.split('\n');
const slice = (a, b) => lines.slice(a - 1, b).join('\n'); // 1-based, inclusive

// --- 1. Shared CSS ---------------------------------------------------------
// Root variables and the layout primitives the page needs.
const cssVars = slice(42, 103);    // :root {...} * {...} body {...} header/nav/logo/menu
// Buttons + the protocol/player field widgets the P2 toolbar is built from.
const cssButtons = slice(104, 114); // .btn / .btn-primary / .btn-secondary
const cssFeat = slice(136, 143);    // .feat / .feat h3 / .feat p (P2 block container)
const cssFields = slice(216, 256);  // .qm-field ... .qm-nb code (excludes the demo-only grid)
// .qm-toolbar is sticky in the demo page; on a single-purpose page it is plain.
const qmToolbarStatic = slice(210, 215)
  .replace(/position: sticky; top: 64px; z-index: 20;/, 'position: static;');
const css = cssVars + '\n' + cssButtons + '\n' + cssFeat + '\n' + cssFields + '\n' + qmToolbarStatic;

// --- 2. JS helpers the P2 block calls -------------------------------------
const helpers = slice(857, 890); // escapeHTML / demoBase / demoQuery / demoWithQuery
const friendlyError = slice(971, 987); // demoFriendlyError
// demoBase() reads qmSameOrigin, which demoProbeOrigin() sets. On this page the
// only use is deciding whether to point fetch at the current origin, so a
// trimmed probe is enough — it must not call updatePushCmds/demoRefreshStreams
// (those live on the demo page only).
const probeOrigin = `let qmSameOrigin = null;
let qmProbePromise = null;
async function demoProbeOrigin() {
  if (qmProbePromise) return qmProbePromise;
  qmProbePromise = (async () => {
    const loc = location;
    if (loc.protocol === 'file:') { qmSameOrigin = false; return false; }
    try {
      const ctrl = new AbortController();
      const t = setTimeout(() => ctrl.abort(), 2500);
      const r = await fetch(loc.origin + '/api/v1/health', { signal: ctrl.signal, cache: 'no-store' });
      clearTimeout(t);
      const body = await r.json().catch(() => null);
      qmSameOrigin = r.ok && body && body.status === 'ok';
    } catch (_) {
      qmSameOrigin = false;
    }
    return qmSameOrigin;
  })();
  return qmProbePromise;
}`;

// --- 3. The P2 render lab itself (moved verbatim from index.html) ----------
const p2Html = slice(587, 627);
const p2Js = slice(1249, 1894);

// ---------------------------------------------------------------------------
const html = `<!DOCTYPE html>
<html lang="zh-CN">
<head>
  <meta charset="UTF-8" />
  <meta name="viewport" content="width=device-width, initial-scale=1.0" />
  <title>qmwasm — 浏览器内解复用与渲染 · QuickMedia</title>
  <script src="https://cdn.jsdelivr.net/npm/mpegts.js@1.8.0/dist/mpegts.js"
          onerror="(function(s){var f=document.createElement('script');f.src='https://unpkg.com/mpegts.js@1.8.0/dist/mpegts.js';s.parentNode.replaceChild(f,s);})(this)"></script>
  <script src="./qmwasm_bundle.js"></script>
  <style>
${css}
    .qm-card {
      background: var(--card); border: 1px solid var(--border); border-radius: 14px;
      padding: 20px; margin-bottom: 16px;
    }
    .qm-card h3 { font-size: 15.5px; color: var(--accent); margin-bottom: 10px; }
    .qm-card p { font-size: 13.5px; line-height: 1.75; color: var(--text); margin: 8px 0; }
    .qm-card code {
      background: #1e293b; padding: 2px 6px; border-radius: 4px; font-size: 12.5px;
      color: var(--accent); font-family: ui-monospace, Consolas, monospace;
    }
    .qm-card pre {
      background: #070b14; border: 1px solid var(--border); border-radius: 10px;
      padding: 14px 16px; overflow-x: auto; margin: 12px 0;
      font-size: 12.5px; line-height: 1.7; color: #cbd5e1;
    }
    .back-link { font-size: 13px; color: var(--muted); text-decoration: none; }
    .back-link:hover { color: var(--accent); }
    .qm-export { display: grid; grid-template-columns: repeat(auto-fit, minmax(240px, 1fr)); gap: 10px; margin: 10px 0 4px; }
    .qm-exp { border: 1px dashed var(--border); border-radius: 9px; padding: 10px 12px; font-size: 12px; color: var(--muted); line-height: 1.6; }
    .qm-exp b { color: var(--accent); font-family: ui-monospace, Consolas, monospace; font-weight: 600; }
  </style>
</head>
<body>
  <header>
    <div class="nav-wrap">
      <a class="logo" href="./index.html">
        <span class="logo-badge">QM</span>
        QuickMedia
      </a>
      <nav class="menu">
        <a href="./index.html">主页</a>
        <a href="./index.html#demo">🎬 播放 Demo &amp; 推流</a>
        <a href="./index.html#user">用户手册</a>
        <a href="./index.html#arch">架构手册</a>
        <button class="active">🧩 qmwasm</button>
        <a class="gh" href="https://github.com/yejinlei/QuickMedia" target="_blank">GitHub ↗</a>
      </nav>
    </div>
  </header>

  <div class="container">
    <section style="padding:26px 0 72px">
      <div style="padding-top:22px" class="hero">
        <div class="pill">Go js/wasm · 零构建 · 浏览器内直接解复用</div>
        <h1 style="font-size:clamp(30px,4.4vw,46px)">qmwasm<br />容器解复用与渲染实验</h1>
        <p>
          <strong>qmwasm</strong> 是 QuickMedia 容器解析层编译成的 Go js/wasm 模块，让浏览器<b>不依赖任何第三方解复用库</b>就能读懂 QuickMedia 产出的 MPEG-TS / FLV：逐包校验、PES 重组、PTS/DTS 与流类型提取、PMT/PAT 解析，并可反向封装回 TS/FLV。页面把它打成 base64 内嵌（<code>qmwasm_bundle.js</code>），因此从 <code>file://</code> 打开也能跑，不需要 CORS。
        </p>
        <div class="cta-row" style="justify-content:flex-start">
          <a class="btn btn-secondary" href="./index.html">← 返回主页</a>
          <a class="btn btn-secondary" href="https://github.com/yejinlei/QuickMedia/tree/main/qmwasm" target="_blank">源码（qmwasm/）↗</a>
        </div>
      </div>

      <div class="qm-card">
        <h3>导出的接口</h3>
        <p>模块加载后暴露一个 <code>qmWasm</code> 对象，Go 侧实现全部复用 <code>container</code> 包的同一套解析器，因此浏览器里看到的结构和服务端完全一致。</p>
        <div class="qm-export">
          <div class="qm-exp"><b>parseTS(bytes)</b><br />MPEG-TS → 包数、PID 表、重组后的 PES 列表（含 streamId / PTS / DTS）</div>
          <div class="qm-exp"><b>parseFLV(bytes)</b><br />FLV → tag 列表（类型 / 时间戳 / 数据 / 关键帧）</div>
          <div class="qm-exp"><b>packTS(units)</b> / <b>packFLV(units)</b><br />反向封装：把 Unit 序列写成 TS 包或 FLV tag（带 PAT/PMT/PCR）</div>
          <div class="qm-exp"><b>probe(bytes)</b> / <b>version()</b><br />概览统计与模块版本</div>
        </div>
      </div>

      <div class="qm-card">
        <h3>构建与打包</h3>
        <pre><code># 1. 编译 Go 模块（导入 QuickMedia 的 container 包）
cd qmwasm
$env:GOOS='js'; $env:GOARCH='wasm'
go build -o qmwasm.wasm .

# 2. 打成 base64 内嵌 bundle（含 wasm_exec.js），供 file:// 与静态托管加载
node build_bundle.mjs   # -> docs/qmwasm_bundle.js</code></pre>
        <p>只有 <code>qmwasm.wasm</code> 变更后才需要重跑打包；本页面的渲染逻辑是内联脚本，不受影响。</p>
      </div>

      <h2 style="font-size:19px;color:#fff;margin:30px 0 6px">🧪 渲染实验室</h2>
      <p style="font-size:13.5px;color:var(--muted);margin:0 0 14px">
        同一份容器字节喂给两条独立渲染路径：<b>轨道 A</b> 交给 mpegts.js（MSE，作为参考基准），<b>轨道 B</b> 由 qmwasm 解复用后用浏览器 WebCodecs 解码。双流源：服务流（fetch 拉流）与本地文件。
      </p>

      ${p2Html}

      <!-- demoBase() reads these connection fields in server-source mode. They
           are hidden here: the qmwasm page is a single-purpose lab, but the P2
           fetch path still needs the same element ids. -->
      <div style="display:none">
        <input id="demoHost" value="" />
        <input id="demoPort" value="" />
        <input id="demoPath" value="live/cam1" />
        <input id="demoToken" value="" />
      </div>

      <div style="height:10px"></div>
    </section>
  </div>

  <script>
${helpers}
${friendlyError}
${probeOrigin}

${p2Js}

    // The demo helpers read QuickMedia connection fields; the page provides the
    // same element ids so server-source mode works identically.
    demoProbeOrigin().catch(() => {});
    p2OnSourceChange();
  </script>
</body>
</html>
`;

writeFileSync(OUT, html);
console.log('wrote', OUT, '(', html.length, 'bytes )');
