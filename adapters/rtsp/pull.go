// Copyright 2026 QuickMedia contributors
// SPDX-License-Identifier: Apache-2.0

package rtsp

import (
	"context"
	"errors"
	"fmt"
	"time"

	gortsplib "github.com/bluenviron/gortsplib/v5"
	"github.com/bluenviron/gortsplib/v5/pkg/base"
	"github.com/bluenviron/gortsplib/v5/pkg/description"
	"github.com/pion/rtp"

	"github.com/yejinlei/quickmedia/kernel/path"
	"github.com/yejinlei/quickmedia/kernel/pull"
	"github.com/yejinlei/quickmedia/kernel/registry"
	"github.com/yejinlei/quickmedia/kernel/stream"
)

func init() {
	pull.Register(puller{})
}

// puller implements pull.Puller for RTSP. It actively dials an upstream RTSP
// server, reads its SDP, and republishes every track into the kernel path
// manager under the local path the caller requested. It is the mirror of the
// server side: where OnAnnounce accepts a publisher, this dials a reader.
type puller struct{}

func (puller) Scheme() string { return "rtsp" }

// Pull dials the upstream and blocks until the stream ends or ctx is canceled.
//
// The negotiation is the standard client sequence: DESCRIBE, SETUP for every
// media, then PLAY. Every media is set up and given an RTP callback before
// PLAY, so no packet can arrive before the writer exists. The track table is
// derived from the very SDP the server side would have announced, which keeps
// the format mapping in one place rather than duplicated across the two sides.
func (puller) Pull(ctx context.Context, mgr *path.Manager, source, localPath string, onRunning func()) error {
	u, err := base.ParseURL(source)
	if err != nil {
		return fmt.Errorf("rtsp: parse source: %w", err)
	}

	c := &gortsplib.Client{
		Scheme: u.Scheme,
		Host:   u.Host,
		// Transport is left to the library: it tries UDP and falls back to TCP,
		// which is what a puller must accept rather than demanding a protocol.
	}
	if err := c.Start(); err != nil {
		return fmt.Errorf("rtsp: dial %s: %w", source, err)
	}
	defer c.Close()

	desc, _, err := c.Describe(u)
	if err != nil {
		return fmt.Errorf("rtsp: describe %s: %w", source, err)
	}
	if desc == nil {
		return errors.New("rtsp: empty description")
	}

	if err := c.SetupAll(desc.BaseURL, desc.Medias); err != nil {
		return fmt.Errorf("rtsp: setup %s: %w", source, err)
	}

	byMedia, err := pullTracks(desc)
	if err != nil {
		return err
	}

	pub, err := pull.NewPublisher(ctx, mgr, localPath, source, tracksFromByMedia(byMedia))
	if err != nil {
		return fmt.Errorf("rtsp: publish %s: %w", localPath, err)
	}
	defer pub.Close()

	for medi, pm := range byMedia {
		mc := &pullMedia{client: c, medi: medi, pm: pm, pub: pub}
		for _, forma := range medi.Formats {
			c.OnPacketRTP(medi, forma, func(pkt *rtp.Packet) {
				mc.handle(pkt)
			})
		}
	}

	if onRunning != nil {
		onRunning()
	}

	if _, err := c.Play(nil); err != nil {
		return fmt.Errorf("rtsp: play %s: %w", source, err)
	}

	return waitClient(ctx, c)
}

// pullMedia is the per-media callback state of one pulled stream.
type pullMedia struct {
	client *gortsplib.Client
	medi   *description.Media
	pm     *pubMedia
	pub    *pull.Publisher
}

// handle unpacks one RTP packet and writes the resulting units into the kernel
// writer. It is the pull-side twin of pubSession.handlePacket.
func (m *pullMedia) handle(pkt *rtp.Packet) {
	var units []*stream.Unit
	var err error
	if batch, ok := m.pm.unpacker.(registry.RTPBatchUnpacker); ok {
		units, err = batch.UnpackBatch(pkt.Payload, pkt.SequenceNumber, pkt.Timestamp, pkt.Marker)
	} else {
		var u *stream.Unit
		u, err = m.pm.unpacker.Unpack(pkt.Payload, pkt.SequenceNumber, pkt.Timestamp, pkt.Marker)
		if u != nil {
			units = []*stream.Unit{u}
		}
	}
	if err != nil {
		return
	}
	for _, u := range units {
		if u == nil {
			continue
		}
		u.PTS = m.instant(pkt)
		u.DTS = u.PTS
		u.TrackID = m.pm.track.ID
		u.Codec = m.pm.track.Codec
		u.Kind = m.pm.track.Kind
		if err := m.pub.Writer().WriteUnit(u); err != nil {
			if !errors.Is(err, stream.ErrCanceled) && !errors.Is(err, stream.ErrEOF) {
				return
			}
			return
		}
	}
}

// instant converts one RTP packet's media clock into an absolute instant, the
// same way the publish side does: gortsplib derives it from RTCP sender
// reports, which is the reference the RTP clock was synchronized to.
func (m *pullMedia) instant(pkt *rtp.Packet) time.Time {
	if ntp, ok := m.client.PacketNTP(m.medi, pkt); ok && !ntp.IsZero() {
		return ntp.UTC()
	}
	if pts, ok := m.client.PacketPTS(m.medi, pkt); ok {
		return time.Unix(0, pts*int64(time.Second)/int64(m.pm.clockRate)).UTC()
	}
	return time.Now().UTC()
}

// pullTracks maps a received SDP into the same per-media table the publish
// side builds. It reuses Adapter.kernelTracks so the format mapping — including
// the H264 sps/pps extraction and the audio unpacker configuration — is
// literally the same code on both sides.
func pullTracks(desc *description.Session) (map[*description.Media]*pubMedia, error) {
	return (&Adapter{}).kernelTracks(desc)
}

// tracksFromByMedia orders the pubMedia table into a deterministic track slice:
// video before audio, matching the order the server side publishes in.
func tracksFromByMedia(byMedia map[*description.Media]*pubMedia) []*stream.Track {
	out := make([]*stream.Track, 0, len(byMedia))
	for _, pm := range byMedia {
		out = append(out, pm.track)
	}
	for i := 1; i < len(out); i++ {
		for j := i; j > 0 && out[j].Kind < out[j-1].Kind; j-- {
			out[j], out[j-1] = out[j-1], out[j]
		}
	}
	return out
}

// waitClient blocks until the client terminates on its own (upstream closed,
// fatal error) or ctx is canceled. gortsplib's Wait returns when its run loop
// exits, which is the only reliable signal that the stream has ended.
func waitClient(ctx context.Context, c *gortsplib.Client) error {
	done := make(chan error, 1)
	go func() { done <- c.Wait() }()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
		c.Close()
		return ctx.Err()
	}
}
