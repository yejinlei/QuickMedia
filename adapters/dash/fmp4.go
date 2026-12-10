// Copyright 2026 QuickMedia contributors
// SPDX-License-Identifier: Apache-2.0

package dash

import (
	"context"
	"encoding/binary"
	"net/http"
	"strings"
	"time"

	"github.com/yejinlei/quickmedia/adapters"
	"github.com/yejinlei/quickmedia/kernel/path"
	"github.com/yejinlei/quickmedia/kernel/registry"
)

// buildFMP4InitSegment builds a minimal ISO BMFF ftyp box for HTTP-fMP4 streaming.
func buildFMP4InitSegment() []byte {
	// ftyp box: size(4) + "ftyp" + major("iso5") + minor(0) + compat("iso5","iso6","mp41")
	ftyp := []byte{
		0x00, 0x00, 0x00, 0x1C,
		'f', 't', 'y', 'p',
		'i', 's', 'o', '5',
		0x00, 0x00, 0x02, 0x00,
		'i', 's', 'o', '5',
		'i', 's', 'o', '6',
		'm', 'p', '4', '1',
	}
	return ftyp
}

// buildFMP4MediaBox wraps one unit payload in an ISO BMFF mdat box preceded by
// a minimal moof box carrying sequence number.
func buildFMP4MediaBox(seq uint32, payload []byte) []byte {
	// moof (size=24): moof(8) + mfhd(16)
	moof := make([]byte, 24)
	binary.BigEndian.PutUint32(moof[0:4], 24)
	copy(moof[4:8], "moof")
	binary.BigEndian.PutUint32(moof[8:12], 16)
	copy(moof[12:16], "mfhd")
	binary.BigEndian.PutUint32(moof[20:24], seq)

	mdatLen := uint32(8 + len(payload))
	out := make([]byte, len(moof)+int(mdatLen))
	copy(out, moof)
	binary.BigEndian.PutUint32(out[24:28], mdatLen)
	copy(out[28:32], "mdat")
	copy(out[32:], payload)
	return out
}

// NewHTTPFMP4Handler serves live fragmented MP4 (HTTP-fMP4, video/mp4) at /fmp4/<path>.mp4.
func NewHTTPFMP4Handler(mgr *path.Manager) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := strings.TrimPrefix(r.URL.Path, "/fmp4/")
		name = strings.TrimSuffix(strings.TrimPrefix(name, "/"), ".mp4")
		if name == "" {
			http.Error(w, "fmp4: bad path", http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "video/mp4")
		w.Header().Set("Cache-Control", "no-store")
		flusher, _ := w.(http.Flusher)
		ad := &fmp4PlayAdapter{rw: w, flusher: flusher, remote: r.RemoteAddr}
		_, _ = mgr.Play(r.Context(), ad, registry.SrcRequest{
			Path:             name,
			Remote:           r.RemoteAddr,
			SubscribeTimeout: 5 * time.Second,
		})
	})
}

type fmp4PlayAdapter struct {
	rw      http.ResponseWriter
	flusher http.Flusher
	remote  string
}

func (a *fmp4PlayAdapter) ModuleInfo() registry.ModuleInfo { return (&Adapter{}).ModuleInfo() }
func (a *fmp4PlayAdapter) Schemes() []string               { return []string{"fmp4", "dash"} }
func (a *fmp4PlayAdapter) SupportsScheme(s string) bool    { return s == "fmp4" || s == "dash" }
func (a *fmp4PlayAdapter) CanPublish() bool                { return false }
func (a *fmp4PlayAdapter) CanPlay() bool                   { return true }
func (a *fmp4PlayAdapter) Publish(context.Context, registry.PublishSession) (registry.Source, error) {
	return nil, nil
}
func (a *fmp4PlayAdapter) Play(ctx context.Context, s registry.PlaySession) (registry.Sink, error) {
	sub, err := s.Subscribe(ctx)
	if err != nil {
		return nil, err
	}
	sink := adapters.NewSession(a.remote, nil)
	sink.SetSub(sub)
	defer sink.End(nil)

	if _, err := a.rw.Write(buildFMP4InitSegment()); err != nil {
		sink.End(err)
		return sink, err
	}
	if a.flusher != nil {
		a.flusher.Flush()
	}
	var seq uint32 = 1
	for {
		u, err := sub.ReadUnit(ctx)
		if err != nil {
			sink.End(err)
			return sink, err
		}
		box := buildFMP4MediaBox(seq, u.Payload)
		seq++
		u.Release()
		if _, err := a.rw.Write(box); err != nil {
			sink.End(err)
			return sink, err
		}
		if a.flusher != nil {
			a.flusher.Flush()
		}
	}
}
