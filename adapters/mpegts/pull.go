// Copyright 2026 QuickMedia contributors
// SPDX-License-Identifier: Apache-2.0

package mpegts

import (
	"context"
	"fmt"
	"net"
	"net/url"

	"github.com/yejinlei/quickmedia/kernel/path"
	"github.com/yejinlei/quickmedia/kernel/pull"
)

func init() {
	pull.Register(puller{})
}

// puller implements pull.Puller for UDP MPEG-TS ingest. It binds a UDP socket
// and demuxes the TS arriving on it into the kernel path manager. This is the
// passive, push-style half of the transport: unlike the SRT puller, which dials
// an upstream, a UDP source is always someone else pushing at us, so "pull"
// here means "listen".
type puller struct{}

func (puller) Scheme() string { return "udp" }

// Pull binds the UDP address from source and blocks until ctx is canceled.
func (puller) Pull(ctx context.Context, mgr *path.Manager, source, localPath string, onRunning func()) error {
	u, err := url.Parse(source)
	if err != nil {
		return fmt.Errorf("udp: parse source: %w", err)
	}
	addr := u.Host
	if addr == "" {
		return fmt.Errorf("udp: source missing host:port: %q", source)
	}
	if _, _, err := net.SplitHostPort(addr); err != nil {
		return fmt.Errorf("udp: source requires host:port: %w", err)
	}

	rec, err := StartUDPReceiver(ctx, mgr, addr, localPath)
	if err != nil {
		return err
	}
	if onRunning != nil {
		onRunning()
	}
	<-ctx.Done()
	_ = rec.Close()
	return ctx.Err()
}
