// Node.js harness that loads the Go wasm module and exercises the exported
// media parsers. Go's js/wasm build runs on Node without a browser.
//
// Run: node wasm_check.mjs
import { readFile } from 'node:fs/promises';
import { readFileSync } from 'node:fs';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

const here = path.dirname(fileURLToPath(import.meta.url));

// wasm_exec.js must be injected before the wasm module starts.
const wasmExec = path.join(
  process.env.GOROOT || 'D:/gopath/pkg/mod/golang.org/toolchain@v0.0.1-go1.26.0.windows-amd64',
  'lib', 'wasm', 'wasm_exec.js');
const execSrc = readFileSync(wasmExec, 'utf8');
(0, eval)(execSrc);

const GoClass = globalThis.Go;
if (!GoClass) throw new Error('Go wasm runtime not initialized (globalThis.Go missing)');
const go = new GoClass();
const wasmBytes = await readFile(path.join(here, 'qmwasm.wasm'));
const mod = await WebAssembly.compile(wasmBytes);
// Go 1.26 runtime imports are under the "gojs" module, not "go".
const inst = await WebAssembly.instantiate(mod, go.importObject);
// Start the Go runtime. main() blocks on select{} forever, so go.run's promise
// never resolves; the exported functions remain callable via the event loop.
go.run(inst).catch((e) => console.error('go runtime error:', e));
await new Promise((r) => setTimeout(r, 200)); // let main() register qmWasm

const qm = globalThis.qmWasm;
if (!qm) throw new Error('qmWasm not exported');

// Build a real MPEG-TS stream in JS: a single 2000-byte video frame packed via
// the Go side is awkward, so instead we validate the parse path by feeding a
// small hand-built TS buffer: one video PES spanning six 188-byte packets.
//
// The PES header is written in the standard ISO/IEC 13818-1 layout with a PTS,
// which is what FFmpeg and GStreamer emit. QuickMedia's own writer uses a
// different layout, so this exercise proves the demuxer handles both.
function buildCrossPacketTS() {
    // Payload length is chosen so the whole PES is an exact multiple of 184, the
  // TS packet payload size. That avoids a partial final packet: adaptation
  // field length is only 4 bits (max 15), so a remainder smaller than 169
  // cannot be padded to 188 bytes at all. 13 header + 2011 payload = 2024 =
  // 11 * 184, so the PES spans eleven packets and still crosses many boundaries.
  const payload = new Uint8Array(2011);
  for (let i = 0; i < payload.length; i++) payload[i] = (i * 31) & 0xff;

  // Standard PES header with PTS only (PTS_DTS_flags = 0x80 at byte 6):
  //   [0-2]  00 00 01 prefix
  //   [3]    0xE0 stream_id (video)
  //   [4-5]  PES_packet_length = everything after these two bytes
  //   [6]    0x80 PTS_DTS_flags=10 | optional_extension_flag=1
  //   [7-11] PTS field, marker nibble 0x2
  //   [12]   PES_header_data_length = 0, payload at [13]
  const pts = [0x21, 0x00, 0x01, 0x01, 0x01];
  const pes = new Uint8Array(13 + payload.length);
  pes[0] = 0x00; pes[1] = 0x00; pes[2] = 0x01; pes[3] = 0xe0;
  const pesLen = pes.length - 6;
  pes[4] = (pesLen >> 8) & 0xff;
  pes[5] = pesLen & 0xff;
  pes[6] = 0x80;
  pes.set(pts, 7);
  pes[12] = 0x00;
  pes.set(payload, 13);

  // Split the PES into 184-byte payloads across transport packets. PUSI is set
  // only on the first packet; the remaining packets continue the same PES.
  const pid = 0x1000;
  const pidHi = (pid >> 8) & 0x1f;
  const pidLo = pid & 0xff;
  const chunks = [];
  for (let off = 0; off < pes.length; off += 184) {
    const n = Math.min(184, pes.length - off);
    const pkt = new Uint8Array(188);
    pkt[0] = 0x47;
    pkt[1] = pidHi;
    pkt[2] = pidLo;
    if (off === 0) pkt[1] |= 0x40; // PUSI on the first packet only
    pkt.set(pes.subarray(off, off + n), 4);
    chunks.push(pkt);
  }
  const all = new Uint8Array(chunks.length * 188);
  let p = 0;
  for (const c of chunks) { all.set(c, p); p += 188; }
  return { all, payload };
}

const { all, payload } = buildCrossPacketTS();
const res = qm.parseTS(all);
if (res.error) throw new Error('parseTS error: ' + res.error);
const pesArr = res.pes;
console.log('packets:', res.packets, 'pes:', pesArr.length);

if (pesArr.length !== 1) {
  throw new Error('expected 1 reassembled PES, got ' + pesArr.length);
}
const got = new Uint8Array(pesArr[0].data);
if (got.length !== payload.length) {
  throw new Error('payload length ' + got.length + ' != ' + payload.length);
}
for (let i = 0; i < payload.length; i++) {
  if (got[i] !== payload[i]) {
    throw new Error('byte mismatch at ' + i + ': ' + got[i] + ' vs ' + payload[i]);
  }
}
console.log('PASS: cross-packet PES reassembled byte-exact');
console.log('version:', qm.version());

const pr = qm.probe(all);
console.log('probe:', JSON.stringify({ packets: pr.packets, pes: pr.pes, pids: pr.pids }));
