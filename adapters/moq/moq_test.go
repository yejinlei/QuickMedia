// Copyright 2026 QuickMedia contributors
// SPDX-License-Identifier: Apache-2.0

package moq

import (
	"bytes"
	"context"
	"io"
	"testing"
	"time"

	"github.com/yejinlei/quickmedia/adapters"
	"github.com/yejinlei/quickmedia/kernel/path"
	"github.com/yejinlei/quickmedia/kernel/registry"
	"github.com/yejinlei/quickmedia/kernel/stream"
)

type testPub struct {
	tracks []*stream.Track
	w      stream.StreamWriter
	sess   *adapters.Session
}

func (p *testPub) ModuleInfo() registry.ModuleInfo { return (&Adapter{}).ModuleInfo() }
func (p *testPub) Schemes() []string               { return (&Adapter{}).Schemes() }
func (p *testPub) SupportsScheme(s string) bool    { return (&Adapter{}).SupportsScheme(s) }
func (p *testPub) CanPublish() bool                { return true }
func (p *testPub) CanPlay() bool                   { return false }
func (p *testPub) Play(context.Context, registry.PlaySession) (registry.Sink, error) {
	return nil, nil
}
func (p *testPub) Publish(ctx context.Context, s registry.PublishSession) (registry.Source, error) {
	w, err := s.Begin(p.tracks)
	if err != nil {
		return nil, err
	}
	p.w = w
	p.sess = adapters.NewSession("moq-pub", nil)
	return p.sess, nil
}

func TestMoQObjectGroupFanout(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	cfg := path.DefaultConfig()
	mgr := path.NewManager(cfg)
	mgr.Open()
	defer mgr.Close()

	pub := &testPub{
		tracks: []*stream.Track{{ID: 1, Codec: "h264", Kind: stream.KindVideo, Timescale: 90000}},
	}
	if _, err := mgr.Publish(ctx, pub, registry.SinkRequest{Path: "live/moq"}); err != nil {
		t.Fatalf("publish: %v", err)
	}
	defer pub.sess.End(nil)

	pr, pw := io.Pipe()
	go func() {
		_ = StreamSubscriber(ctx, mgr, "live/moq", pw)
		_ = pw.Close()
	}()

	// Wait briefly for subscriber to attach, then push 1 keyframe + 1 delta frame + 1 keyframe.
	time.Sleep(30 * time.Millisecond)
	tid := pub.tracks[0].ID
	frames := []struct {
		key  bool
		data []byte
	}{
		{true, []byte{1, 2, 3}},
		{false, []byte{4, 5}},
		{true, []byte{6, 7, 8, 9}},
	}
	go func() {
		for i, f := range frames {
			_ = pub.w.WriteUnit(stream.NewUnit(&stream.Unit{
				TrackID: tid,
				Codec:   "h264",
				Kind:    stream.KindVideo,
				Payload: f.data,
				PTS:     time.Unix(0, int64(i)*33_333_333).UTC(),
				DTS:     time.Unix(0, int64(i)*33_333_333).UTC(),
				Key:     f.key,
			}))
		}
	}()

	obj1, err := ReadObject(pr)
	if err != nil {
		t.Fatalf("read obj1: %v", err)
	}
	obj2, err := ReadObject(pr)
	if err != nil {
		t.Fatalf("read obj2: %v", err)
	}
	obj3, err := ReadObject(pr)
	if err != nil {
		t.Fatalf("read obj3: %v", err)
	}

	if obj1.GroupID != 1 || obj1.ObjectID != 0 || !obj1.Key || !bytes.Equal(obj1.Payload, []byte{1, 2, 3}) {
		t.Fatalf("obj1 = %+v", obj1)
	}
	if obj2.GroupID != 1 || obj2.ObjectID != 1 || obj2.Key || !bytes.Equal(obj2.Payload, []byte{4, 5}) {
		t.Fatalf("obj2 = %+v", obj2)
	}
	if obj3.GroupID != 2 || obj3.ObjectID != 0 || !obj3.Key || !bytes.Equal(obj3.Payload, []byte{6, 7, 8, 9}) {
		t.Fatalf("obj3 = %+v", obj3)
	}
}
