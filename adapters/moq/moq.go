// Copyright 2026 QuickMedia contributors
// SPDX-License-Identifier: Apache-2.0

// Package moq implements a Media-over-QUIC (MoQ) style object-stream protocol
// adapter for ultra-low-latency browser and relay distribution.
//
// Each keyframe starts a new MoQ Group (GroupID++) and resets ObjectID to 0,
// matching the MoQ Transport object model so independent GOP groups can be
// delivered without head-of-line blocking.
package moq

import (
	"context"
	"encoding/binary"
	"errors"
	"io"
	"time"

	"github.com/yejinlei/quickmedia/adapters"
	"github.com/yejinlei/quickmedia/kernel/path"
	"github.com/yejinlei/quickmedia/kernel/registry"
)

// Version is this module's version.
const Version = "0.1.0"

func init() {
	registry.Register(&Adapter{})
}

// Adapter implements registry.Adapter for MoQ.
type Adapter struct{}

func (a *Adapter) ModuleInfo() registry.ModuleInfo {
	return registry.ModuleInfo{
		Name: "moq", Version: Version, Type: registry.TAdapter,
		MinKernel: "0.1.0", Priority: 100, Dir: "adapters/moq",
	}
}

func (a *Adapter) Schemes() []string             { return []string{"moq"} }
func (a *Adapter) SupportsScheme(s string) bool  { return s == "moq" }
func (a *Adapter) CanPublish() bool              { return true }
func (a *Adapter) CanPlay() bool                 { return true }
func (a *Adapter) Publish(context.Context, registry.PublishSession) (registry.Source, error) {
	return nil, errors.New("moq: use StreamPublisher")
}
func (a *Adapter) Play(context.Context, registry.PlaySession) (registry.Sink, error) {
	return nil, errors.New("moq: use StreamSubscriber")
}

// Object is one MoQ media object mapped from/to a kernel Unit.
type Object struct {
	TrackID  uint32
	GroupID  uint64
	ObjectID uint64
	PTSUnix  int64
	Key      bool
	Payload  []byte
}

// WriteObject serializes a MoQ object onto w using compact binary framing.
func WriteObject(w io.Writer, obj Object) error {
	var hdr [29]byte
	binary.BigEndian.PutUint32(hdr[0:4], obj.TrackID)
	binary.BigEndian.PutUint64(hdr[4:12], obj.GroupID)
	binary.BigEndian.PutUint64(hdr[12:20], obj.ObjectID)
	binary.BigEndian.PutUint64(hdr[20:28], uint64(obj.PTSUnix))
	if obj.Key {
		hdr[28] = 1
	}
	if _, err := w.Write(hdr[:]); err != nil {
		return err
	}
	var lenBuf [4]byte
	binary.BigEndian.PutUint32(lenBuf[:], uint32(len(obj.Payload)))
	if _, err := w.Write(lenBuf[:]); err != nil {
		return err
	}
	if len(obj.Payload) > 0 {
		_, err := w.Write(obj.Payload)
		return err
	}
	return nil
}

// ReadObject decodes one MoQ object from r.
func ReadObject(r io.Reader) (Object, error) {
	var hdr [29]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return Object{}, err
	}
	var lenBuf [4]byte
	if _, err := io.ReadFull(r, lenBuf[:]); err != nil {
		return Object{}, err
	}
	n := binary.BigEndian.Uint32(lenBuf[:])
	payload := make([]byte, n)
	if n > 0 {
		if _, err := io.ReadFull(r, payload); err != nil {
			return Object{}, err
		}
	}
	return Object{
		TrackID:  binary.BigEndian.Uint32(hdr[0:4]),
		GroupID:  binary.BigEndian.Uint64(hdr[4:12]),
		ObjectID: binary.BigEndian.Uint64(hdr[12:20]),
		PTSUnix:  int64(binary.BigEndian.Uint64(hdr[20:28])),
		Key:      hdr[28] != 0,
		Payload:  payload,
	}, nil
}

// StreamSubscriber subscribes to pathName on mgr and writes MoQ Objects to w
// until ctx is cancelled or the stream ends.
func StreamSubscriber(ctx context.Context, mgr *path.Manager, pathName string, w io.Writer) error {
	ad := &playAdapter{w: w, remote: "moq-sub"}
	_, err := mgr.Play(ctx, ad, registry.SrcRequest{
		Path:             pathName,
		Remote:           "moq-sub",
		SubscribeTimeout: 5 * time.Second,
	})
	return err
}

type playAdapter struct {
	w      io.Writer
	remote string
}

func (a *playAdapter) ModuleInfo() registry.ModuleInfo { return (&Adapter{}).ModuleInfo() }
func (a *playAdapter) Schemes() []string               { return (&Adapter{}).Schemes() }
func (a *playAdapter) SupportsScheme(s string) bool    { return (&Adapter{}).SupportsScheme(s) }
func (a *playAdapter) CanPublish() bool                { return false }
func (a *playAdapter) CanPlay() bool                   { return true }
func (a *playAdapter) Publish(context.Context, registry.PublishSession) (registry.Source, error) {
	return nil, errors.New("moq: play-only")
}
func (a *playAdapter) Play(ctx context.Context, s registry.PlaySession) (registry.Sink, error) {
	sub, err := s.Subscribe(ctx)
	if err != nil {
		return nil, err
	}
	sink := adapters.NewSession(a.remote, nil)
	sink.SetSub(sub)
	defer sink.End(nil)

	var (
		groupID  uint64
		objectID uint64
	)
	for {
		u, err := sub.ReadUnit(ctx)
		if err != nil {
			sink.End(err)
			return sink, err
		}
		if u.Key {
			groupID++
			objectID = 0
		}
		obj := Object{
			TrackID:  uint32(u.TrackID),
			GroupID:  groupID,
			ObjectID: objectID,
			PTSUnix:  u.PTS.UnixNano(),
			Key:      u.Key,
			Payload:  u.Payload,
		}
		objectID++
		u.Release()
		if err := WriteObject(a.w, obj); err != nil {
			sink.End(err)
			return sink, err
		}
	}
}
