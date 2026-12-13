// Copyright 2026 QuickMedia contributors
// SPDX-License-Identifier: Apache-2.0

package gb28181

import (
	"context"
	"errors"
	"fmt"
	"net/url"

	"github.com/yejinlei/quickmedia/kernel/path"
	"github.com/yejinlei/quickmedia/kernel/pull"
	"github.com/yejinlei/quickmedia/kernel/stream"
)

func init() {
	pull.Register(puller{})
}

// puller implements pull.Puller for GB/T 28181. QuickMedia acts as a platform
// user agent client: it registers with the device's SIP server, invites the
// device's video channel into a local RTP port, and republishes the PS-over-RTP
// stream into the kernel path manager.
//
// A GB/T 28181 device is a SIP UA that answers INVITE by sending its MPEG-2
// Program Stream inside RTP. There is no separate "pull" verb: the device only
// starts sending after it accepts our INVITE, so this puller is fundamentally a
// SIP dialog plus an RTP receiver, unlike the HTTP/RTSP pullers that have a
// native play request.
type puller struct{}

func (puller) Scheme() string { return "gb28181" }

// Pull dials the device's SIP server, negotiates the video channel, and blocks
// until the stream ends or ctx is canceled.
//
// The source URL carries the device identity:
//
//	gb28181://host:5060?deviceid=34020000001110000001&domain=34020000002000000000&channel=34020000001320000001&password=secret
//
// deviceid is QuickMedia's own platform id (the From), domain is the SIP domain
// (the device's server id), channel is the video channel to invite, and
// password is the device's password for the GB/T 28181 digest.
func (puller) Pull(ctx context.Context, mgr *path.Manager, source, localPath string, onRunning func()) error {
	u, err := url.Parse(source)
	if err != nil {
		return fmt.Errorf("gb28181: parse source: %w", err)
	}
	if u.Host == "" {
		return fmt.Errorf("gb28181: source missing host:port: %q", source)
	}

	q := u.Query()
	cfg := gbSipConfig{
		DeviceID:  firstNonEmpty(q.Get("deviceid"), q.Get("id")),
		Domain:    firstNonEmpty(q.Get("domain"), q.Get("sipdomain")),
		Password:  firstNonEmpty(q.Get("password"), q.Get("passwd")),
		Realm:     q.Get("realm"),
		Username:  q.Get("username"),
		Channel:   q.Get("channel"),
		CatalogID: q.Get("catalog"),
	}
	if cfg.DeviceID == "" {
		return errors.New("gb28181: missing deviceid query parameter")
	}
	if cfg.Domain == "" {
		return errors.New("gb28181: missing domain query parameter")
	}

	client := newGBSipClient(cfg, u.Host)
	return client.Run(ctx, mgr, localPath, source, onRunning)
}

// Run drives the whole pull: start the sockets, register, invite, then receive
// RTP and feed the PS demuxer, publishing tracks into mgr as they are found.
func (c *gbSipClient) Run(ctx context.Context, mgr *path.Manager, localPath, source string, onRunning func()) error {
	rtpPort, err := c.Start(ctx)
	if err != nil {
		return err
	}
	defer c.close()

	if err := c.register(ctx); err != nil {
		return err
	}
	if err := c.invite(ctx, rtpPort); err != nil {
		return err
	}

	var (
		pub    *pull.Publisher
		writer stream.StreamWriter
	)
	demux := newPSDemuxer(
		func(tracks []*stream.Track) error {
			if pub != nil {
				return nil
			}
			p, perr := pull.NewPublisher(ctx, mgr, localPath, source, tracks)
			if perr != nil {
				return perr
			}
			pub = p
			writer = pub.Writer()
			return nil
		},
		func(u *stream.Unit) error {
			if writer == nil {
				u.Release()
				return nil
			}
			return writer.WriteUnit(u)
		},
	)
	defer func() {
		_ = demux.Flush()
		if pub != nil {
			pub.Close()
		}
	}()

	if onRunning != nil {
		onRunning()
	}

	return c.recvRTP(ctx, func(payload []byte) error {
		return demux.Feed(payload)
	})
}

// firstNonEmpty returns the first non-empty string.
func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}
