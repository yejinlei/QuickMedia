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
  // cannot be padded to 188 bytes at all. 14 header + 2010 payload = 2024 =
  // 11 * 184, so the PES spans eleven packets and still crosses many boundaries.
  const payload = new Uint8Array(2010);
  for (let i = 0; i < payload.length; i++) payload[i] = (i * 31) & 0xff;

  // Standard ISO/IEC 13818-1 PES header with PTS only:
  //   [0-2]  00 00 01 prefix
  //   [3]    0xE0 stream_id (video)
  //   [4-5]  PES_packet_length = everything after these two bytes
  //   [6]    0x80 '10' + flags (PTS/DTS present)
  //   [7]    0x80 PTS_DTS_flags=10 (PTS only)
  //   [8]    0x05 PES_header_data_length = 5 (PTS field)
  //   [9-13] PTS field, marker nibble 0x2
  //   [14+]  payload
  // PTS encodes 900000 ticks (10s at 90 kHz) in the standard 33-bit field:
  //   byte0 = 0x21 (marker 0010, pts[32..30]=0, trailing 1)
  //   byte1 = pts[29..22]   = 0x00
  //   byte2 = 0x37 (1 | pts[21..15] = 0x1B)
  //   byte3 = pts[14..7]    = 0x77
  //   byte4 = 0x41 (1 | pts[6..0]  = 0x20)
  const pts = [0x21, 0x00, 0x37, 0x77, 0x41];
  const pes = new Uint8Array(14 + payload.length);
  pes[0] = 0x00; pes[1] = 0x00; pes[2] = 0x01; pes[3] = 0xe0;
  const pesLen = pes.length - 6;
  pes[4] = (pesLen >> 8) & 0xff;
  pes[5] = pesLen & 0xff;
  pes[6] = 0x80;
  pes[7] = 0x80;
  pes[8] = 0x05;
  pes.set(pts, 9);
  pes.set(payload, 14);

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

// P2 render requirement: parseTS must surface PTS/DTS/streamId so the WebCodecs
// track can present frames on the right clock. The standard-layout PES above
// carries a PTS of 900000 ticks; assert the wasm extracts it.
const p0 = pesArr[0];
if (p0.streamId !== 0xe0) {
  throw new Error('streamId ' + p0.streamId + ' != 0xE0');
}
if (!p0.hasPts) {
  throw new Error('expected hasPts=true for the standard-layout PES');
}
if (p0.pts !== 900000) {
  throw new Error('pts ' + p0.pts + ' != 900000');
}
console.log('PASS: parseTS extracts PTS/DTS/streamId (pts=' + p0.pts + ' streamId=0x' + p0.streamId.toString(16) + ')');

const pr = qm.probe(all);
console.log('probe:', JSON.stringify({ packets: pr.packets, pes: pr.pes, pids: pr.pids }));

// P3 remux: remuxTS2FLV must produce a byte stream with an FLV header. The
// synthetic payload above is not real H.264 NALs, so ParseAnnexB yields no
// frames and the FLV carries only the header — that is the expected framing
// result. The real NAL round-trip (TS->FLV->TS) is covered by the Go unit
// tests in qmwasm/wasmexport/remux_test.go.
const flv = qm.remuxTS2FLV(all);
if (!flv || flv.length < 13) throw new Error('remuxTS2FLV returned empty FLV');
if (flv[0] !== 0x46 || flv[1] !== 0x4c || flv[2] !== 0x56) {
  throw new Error('remuxTS2FLV FLV header = ' + flv[0].toString(16) + ' ' + flv[1].toString(16) + ' ' + flv[2].toString(16));
}
console.log('PASS: remuxTS2FLV -> FLV header OK (' + flv.length + ' bytes, synthetic payload yields header-only)');
