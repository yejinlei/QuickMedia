// Command qmwasm compiles QuickMedia's media-plane parsers and muxers to
// WebAssembly so a browser can demux TS/FLV and remux them into container
// bytes that ffmpeg.wasm (or an MSE player) can consume.
//
// This package deliberately imports only the pure-compute subset of
// QuickMedia: container (demux + mux), container/{aac,h264,h265,opus},
// kernel/{stream,registry} and memory. It never imports container/recorder,
// container/transcode or any adapter — those pull in os/os.Exec/net and cannot
// be compiled to js/wasm.
//
// The Go <-> JS boundary is intentionally value-only. No QuickMedia struct is
// exposed to JS; every export returns plain JS objects (arrays of plain
// objects) so the boundary stays stable even if the Go types evolve.
package main

import (
	"syscall/js"
	"time"

	"github.com/yejinlei/quickmedia/container"
	"github.com/yejinlei/quickmedia/kernel/registry"
	"github.com/yejinlei/quickmedia/kernel/stream"
	"github.com/yejinlei/quickmedia/qmwasm/wasmexport"
)

func main() {
	js.Global().Set("qmWasm", api)
	select {}
}

// api is the exported namespace. It is a plain object so JS calls
// qmWasm.parseTS(...), qmWasm.parseFLV(...), etc.
var api = js.ValueOf(map[string]any{
	// version returns the QuickMedia version this wasm was built against.
	"version": js.FuncOf(func(this js.Value, args []js.Value) any {
		return "qmwasm@0.3.0 (quickmedia@v1.1.0 H.264/H.265/RTP)"
	}),
	// depacketizeRTP unpacks an RFC 6184 (H.264) or RFC 7798 (H.265) RTP packet
	// received over WebSocket (WS-RTSP) into Annex-B NAL unit bytes.
	"depacketizeRTP": js.FuncOf(func(this js.Value, args []js.Value) any {
		if len(args) < 2 {
			return errObj("depacketizeRTP: usage (codec, Uint8Array)")
		}
		codec := args[0].String()
		data, err := jsBytes(args[1])
		if err != "" {
			return errObj(err)
		}
		res := wasmexport.DepacketizeRTP(codec, data)
		obj := js.Global().Get("Object").New()
		obj.Set("codec", res.Codec)
		obj.Set("timestamp", res.Timestamp)
		obj.Set("seq", res.Seq)
		obj.Set("marker", res.Marker)
		obj.Set("payload", bytesToJS(res.Payload))
		return obj
	}),
	// probeCodec inspects an H.264 or H.265 bitstream (Annex-B or AVCC/HVCC)
	// and returns WebCodecs decoder config metadata:
	//   { codec, webcodecs, isKey, nalCount, vps, sps, pps, description (avcC/hvcC) }
	"probeCodec": js.FuncOf(func(this js.Value, args []js.Value) any {
		if len(args) < 1 {
			return errObj("probeCodec: missing data argument")
		}
		data, err := jsBytes(args[0])
		if err != "" {
			return errObj(err)
		}
		hint := ""
		if len(args) >= 2 && args[1].Type() == js.TypeString {
			hint = args[1].String()
		}
		res := wasmexport.ProbeCodec(data, hint)
		obj := js.Global().Get("Object").New()
		obj.Set("codec", res.Codec)
		obj.Set("webcodecs", res.WebCodecs)
		obj.Set("isKey", res.IsKey)
		obj.Set("nalCount", res.NALCount)
		if len(res.VPS) > 0 {
			obj.Set("vps", bytesToJS(res.VPS))
		}
		if len(res.SPS) > 0 {
			obj.Set("sps", bytesToJS(res.SPS))
		}
		if len(res.PPS) > 0 {
			obj.Set("pps", bytesToJS(res.PPS))
		}
		if len(res.Description) > 0 {
			obj.Set("description", bytesToJS(res.Description))
		}
		return obj
	}),
	// annexBToLengthPrefixed converts Annex-B H.264/H.265 bytes to 4-byte
	// length-prefixed (AVCC/HVCC) bytes for WebCodecs EncodedVideoChunk.
	"annexBToLengthPrefixed": js.FuncOf(func(this js.Value, args []js.Value) any {
		if len(args) < 1 {
			return errObj("annexBToLengthPrefixed: missing data argument")
		}
		data, err := jsBytes(args[0])
		if err != "" {
			return errObj(err)
		}
		return bytesToJS(wasmexport.AnnexBToLengthPrefixed(data))
	}),
	// lengthPrefixedToAnnexB converts 4-byte length-prefixed (AVCC/HVCC)
	// H.264/H.265 bytes to Annex-B (0x00000001) for MPEG-TS muxing.
	"lengthPrefixedToAnnexB": js.FuncOf(func(this js.Value, args []js.Value) any {
		if len(args) < 1 {
			return errObj("lengthPrefixedToAnnexB: missing data argument")
		}
		data, err := jsBytes(args[0])
		if err != "" {
			return errObj(err)
		}
		return bytesToJS(wasmexport.LengthPrefixedToAnnexB(data))
	}),
	// parseTS splits raw MPEG-TS bytes into 188-byte packets and extracts the
	// PES payloads, returning them as an array of plain objects:
	//   { pid, pts, dts, streamId, data (Uint8Array), key }
	"parseTS": js.FuncOf(func(this js.Value, args []js.Value) any {
		if len(args) < 1 {
			return errObj("parseTS: missing data argument")
		}
		data, err := jsBytes(args[0])
		if err != "" {
			return errObj(err)
		}
		return parseTS(data)
	}),
	// parseFLV parses an FLV container into tag bodies and returns:
	//   { type, data (Uint8Array), key, config, audio }
	// type is 'video' | 'audio' | 'script'.
	"parseFLV": js.FuncOf(func(this js.Value, args []js.Value) any {
		if len(args) < 1 {
			return errObj("parseFLV: missing data argument")
		}
		data, err := jsBytes(args[0])
		if err != "" {
			return errObj(err)
		}
		return parseFLV(data)
	}),
	// packTS remuxes an array of units into MPEG-TS 188-byte packets. Each
	// input unit is { codec, kind, payload (Uint8Array), pts, dts, key }.
	"packTS": js.FuncOf(func(this js.Value, args []js.Value) any {
		if len(args) < 1 {
			return errObj("packTS: missing units argument")
		}
		return packTS(args[0])
	}),
	// packFLV remuxes an array of units into an FLV stream. Each input unit is
	// the same shape as packTS.
	"packFLV": js.FuncOf(func(this js.Value, args []js.Value) any {
		if len(args) < 1 {
			return errObj("packFLV: missing units argument")
		}
		return packFLV(args[0])
	}),
	// muxTS packs an array of units into a complete MPEG-TS byte stream. Each
	// unit is { codec, kind, payload, pts, dts, key }. Unlike packTS, which
	// returns raw 188-byte packets without a program map, muxTS emits the PAT
	// and PMT tables and the correct stream type, so the output is directly
	// playable. Video payloads are AVCC (the form a VideoEncoder chunk carries)
	// and are converted to Annex-B internally.
	"muxTS": js.FuncOf(func(this js.Value, args []js.Value) any {
		if len(args) < 1 {
			return errObj("muxTS: missing units argument")
		}
		return muxTS(args[0])
	}),
	// muxFLV packs an array of units into a complete FLV byte stream. Each unit
	// is the same shape as muxTS. Unlike packFLV, which returns raw tag bodies,
	// muxFLV emits the 13-byte FLV header and EncodeTag-framed tags.
	"muxFLV": js.FuncOf(func(this js.Value, args []js.Value) any {
		if len(args) < 1 {
			return errObj("muxFLV: missing units argument")
		}
		return muxFLV(args[0])
	}),
	// probe runs the stream analysis (PCR jitter, GOP interval, keyframe
	// cadence) on TS bytes and returns a summary object. This is the diagnostic
	// capability that ffmpeg.wasm does not provide.
	"probe": js.FuncOf(func(this js.Value, args []js.Value) any {
		if len(args) < 1 {
			return errObj("probe: missing data argument")
		}
		data, err := jsBytes(args[0])
		if err != "" {
			return errObj(err)
		}
		return probe(data)
	}),
	// remuxTS2FLV demuxes raw MPEG-TS bytes and remuxes the elementary streams
	// into an FLV container. It converts each PES payload from Annex-B (the TS
	// byte-stream form) to AVCC (the FLV length-prefixed form) before packing,
	// so the output FLV is directly playable.
	"remuxTS2FLV": js.FuncOf(func(this js.Value, args []js.Value) any {
		if len(args) < 1 {
			return errObj("remuxTS2FLV: missing data argument")
		}
		data, err := jsBytes(args[0])
		if err != "" {
			return errObj(err)
		}
		return remuxTS2FLV(data)
	}),
	// remuxFLV2TS demuxes an FLV container and remuxes the elementary streams
	// into MPEG-TS. It converts each video tag body from AVCC to Annex-B (the TS
	// byte-stream form) before packing.
	"remuxFLV2TS": js.FuncOf(func(this js.Value, args []js.Value) any {
		if len(args) < 1 {
			return errObj("remuxFLV2TS: missing data argument")
		}
		data, err := jsBytes(args[0])
		if err != "" {
			return errObj(err)
		}
		return remuxFLV2TS(data)
	}),
})

// parseTS implements the parseTS export. It accepts raw MPEG-TS bytes and
// returns the elementary stream payloads as plain JS objects. It delegates the
// cross-packet PES reassembly to wasmexport.ReassembleTS, which is unit-tested
// independently of the wasm boundary.
func parseTS(data []byte) js.Value {
	out := js.Global().Get("Array").New()
	pesList, packets := wasmexport.ReassembleTSWithCount(data)
	for _, item := range pesList {
		obj := js.Global().Get("Object").New()
		obj.Set("pid", int(item.PID))
		obj.Set("streamId", int(item.StreamID))
		obj.Set("pts", float64(item.PTS))
		obj.Set("dts", float64(item.DTS))
		obj.Set("hasPts", item.HasPTS)
		obj.Set("hasDts", item.HasDTS)
		obj.Set("data", jsBytesOut(item.Data))
		out.Call("push", obj)
	}
	res := js.Global().Get("Object").New()
	res.Set("packets", packets)
	res.Set("pes", out)
	return res
}

// parseFLV implements the parseFLV export.
func parseFLV(data []byte) js.Value {
	out := js.Global().Get("Array").New()
	bodies, types, err := container.ParseFLVTags(data)
	if err != nil {
		return errObj(err.Error())
	}
	for i, body := range bodies {
		obj := js.Global().Get("Object").New()
		typ := types[i]
		obj.Set("type", flvTypeName(typ))
		obj.Set("data", jsBytesOut(body))
		// Coded frame payloads are H.264/HEVC access units; detect key frames.
		if typ == 0x09 { // video
			if payload, ok := container.ParseTagBody(body); ok {
				obj.Set("coded", true)
				obj.Set("key", len(payload) > 0 && container.IsVideoKey(unitFromPayload(payload)))
			}
		}
		out.Call("push", obj)
	}
	res := js.Global().Get("Object").New()
	res.Set("tags", out)
	return res
}

// packTS remuxes an array of unit objects into MPEG-TS packets.
func packTS(units js.Value) js.Value {
	// TSWriter packs stream.Unit values. We rebuild a minimal Unit from the JS
	// objects, choosing the codec packer by the unit's codec field.
	writer := container.NewTSWriter(container.TSConfig{})
	var pkts [][]byte
	for i := 0; i < units.Length(); i++ {
		u := unitFromJS(units.Index(i))
		if u == nil {
			continue
		}
		for _, pkt := range writer.Pack(u) {
			pkts = append(pkts, pkt)
		}
	}
	return jsBytes2DOut(pkts)
}

// packFLV remuxes an array of unit objects into FLV tags.
func packFLV(units js.Value) js.Value {
	writer := container.NewFLVWriterAt(timeNow())
	var frames []registry.Frame
	for i := 0; i < units.Length(); i++ {
		u := unitFromJS(units.Index(i))
		if u == nil {
			continue
		}
		f, err := writer.Pack(u)
		if err != nil {
			continue
		}
		frames = append(frames, f...)
	}
	return jsFramesOut(frames)
}

// muxTS packs an array of unit objects into a complete MPEG-TS byte stream. It
// delegates to wasmexport.MuxTS, which is pure Go and unit-testable, and returns
// the full stream as a single Uint8Array.
func muxTS(units js.Value) js.Value {
	return jsBytesOut(wasmexport.MuxTS(unitsFromJS(units)))
}

// muxFLV packs an array of unit objects into a complete FLV byte stream.
func muxFLV(units js.Value) js.Value {
	return jsBytesOut(wasmexport.MuxFLV(unitsFromJS(units)))
}

// remuxTS2FLV demuxes MPEG-TS bytes and remuxes the elementary streams into a
// complete FLV byte stream. It delegates to wasmexport.TS2FLV, which is pure Go
// and unit-testable.
func remuxTS2FLV(data []byte) js.Value {
	return jsBytesOut(wasmexport.TS2FLV(data))
}

// remuxFLV2TS demuxes an FLV container and remuxes the elementary streams into
// a complete MPEG-TS byte stream. It delegates to wasmexport.FLV2TS.
func remuxFLV2TS(data []byte) js.Value {
	return jsBytesOut(wasmexport.FLV2TS(data))
}

// probe runs the stream analysis and returns a summary object. It reuses the
// same cross-packet PES reassembly as parseTS, and reports the diagnostics that
// ffmpeg.wasm does not provide: packet/PES counts and per-PID byte volume.
func probe(data []byte) js.Value {
	res := js.Global().Get("Object").New()
	pesList, packets := wasmexport.ReassembleTSWithCount(data)
	res.Set("packets", packets)

	pidBytes := map[uint16]int{}
	var pesCount int
	for _, item := range pesList {
		pesCount++
		pidBytes[item.PID] += len(item.Data)
	}
	res.Set("pes", pesCount)
	pids := js.Global().Get("Array").New()
	for pid, n := range pidBytes {
		e := js.Global().Get("Object").New()
		e.Set("pid", int(pid))
		e.Set("bytes", n)
		pids.Call("push", e)
	}
	res.Set("pids", pids)
	return res
}

// ---------------------------------------------------------------------------
// JS <-> Go byte conversion helpers.
// ---------------------------------------------------------------------------

// jsBytes copies a JS Uint8Array (or ArrayBuffer) into a Go []byte. It returns
// an error string instead of error so the wasm boundary stays value-only.
func jsBytes(v js.Value) ([]byte, string) {
	if v.Type() == js.TypeObject && v.Get("byteLength").Type() == js.TypeNumber {
		buf := v.Get("buffer")
		if buf.Type() != js.TypeObject {
			return nil, "expected Uint8Array or ArrayBuffer"
		}
		// Copy: the JS buffer is owned by the caller, and Go wasm cannot safely
		// hold a reference across the boundary for an unbounded lifetime.
		length := v.Get("byteLength").Int()
		out := make([]byte, length)
		js.CopyBytesToGo(out, v)
		return out, ""
	}
	return nil, "expected Uint8Array or ArrayBuffer"
}

// jsBytesOut copies a Go []byte into a fresh JS Uint8Array.
func jsBytesOut(b []byte) js.Value {
	if len(b) == 0 {
		return js.Global().Get("Uint8Array").New(0)
	}
	out := js.Global().Get("Uint8Array").New(len(b))
	js.CopyBytesToJS(out, b)
	return out
}

// jsBytes2DOut copies a [][]byte into a JS array of Uint8Array.
func jsBytes2DOut(rows [][]byte) js.Value {
	out := js.Global().Get("Array").New()
	for _, row := range rows {
		out.Call("push", jsBytesOut(row))
	}
	return out
}

// jsFramesOut serializes registry.Frame values into plain JS objects.
func jsFramesOut(frames []registry.Frame) js.Value {
	out := js.Global().Get("Array").New()
	for _, f := range frames {
		obj := js.Global().Get("Object").New()
		obj.Set("data", jsBytesOut(f.Data))
		obj.Set("key", f.Key)
		obj.Set("config", f.Config)
		obj.Set("disc", f.Disc)
		out.Call("push", obj)
	}
	return out
}

// unitFromJS builds a stream.Unit from a JS object. It returns nil when the
// object lacks a payload or a codec.
func unitFromJS(o js.Value) *stream.Unit {
	if o.Type() != js.TypeObject {
		return nil
	}
	payload, err := jsBytes(o.Get("payload"))
	if err != "" {
		return nil
	}
	codec := stream.CodecID(o.Get("codec").String())
	if codec == "" {
		return nil
	}
	kind := stream.KindVideo
	if o.Get("kind").String() == "audio" {
		kind = stream.KindAudio
	}
	return &stream.Unit{
		Codec:   codec,
		Kind:    kind,
		Payload: payload,
		PTS:     timeFromJS(o.Get("pts")),
		DTS:     timeFromJS(o.Get("dts")),
		Key:     o.Get("key").Bool(),
	}
}

// unitsFromJS converts a JS array of unit objects into a Go slice. It returns an
// empty slice for a nil or malformed array, matching the value-only convention
// used at this boundary.
func unitsFromJS(arr js.Value) []stream.Unit {
	if arr.Type() != js.TypeObject || arr.Get("length").Type() != js.TypeNumber {
		return nil
	}
	out := make([]stream.Unit, 0, arr.Length())
	for i := 0; i < arr.Length(); i++ {
		u := unitFromJS(arr.Index(i))
		if u == nil {
			continue
		}
		out = append(out, *u)
	}
	return out
}

// unitFromPayload builds a minimal video Unit from a coded payload, used only
// for keyframe detection in parseFLV.
func unitFromPayload(payload []byte) *stream.Unit {
	return &stream.Unit{
		Codec:   "h264",
		Kind:    stream.KindVideo,
		Payload: payload,
	}
}

// timeFromJS converts a JS number (milliseconds since epoch) to time.Time.
func timeFromJS(v js.Value) time.Time {
	if v.Type() != js.TypeNumber {
		return time.Time{}
	}
	return time.UnixMilli(int64(v.Float()))
}

// timeNow returns the current time in UTC.
func timeNow() time.Time {
	return time.Now().UTC()
}

// errObj builds a JS object with an error field set.
func errObj(msg string) js.Value {
	o := js.Global().Get("Object").New()
	o.Set("error", msg)
	return o
}

// bytesToJS copies a Go byte slice into a JS Uint8Array.
func bytesToJS(b []byte) js.Value {
	arr := js.Global().Get("Uint8Array").New(len(b))
	if len(b) > 0 {
		js.CopyBytesToJS(arr, b)
	}
	return arr
}

// flvTypeName maps an FLV tag type byte to a readable name.
func flvTypeName(typ byte) string {
	switch typ {
	case 0x08:
		return "audio"
	case 0x09:
		return "video"
	case 0x12:
		return "script"
	default:
		return "unknown"
	}
}
