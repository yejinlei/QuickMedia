// Copyright 2026 QuickMedia contributors
// SPDX-License-Identifier: Apache-2.0

package cluster

import "context"

// Directory abstracts cluster-wide stream discovery so QuickMedia can run with
// its zero-dependency built-in Peer Mesh for small/medium clusters (2-20 nodes)
// or plug in external backends (NATS / etcd) for 100+ node deployments.
type Directory interface {
	// Register publishes this node's active stream list into the directory.
	Register(ctx context.Context, self NodeInfo) error
	// Lookup finds a live origin node currently publishing pathName.
	Lookup(ctx context.Context, pathName string) (NodeInfo, bool)
	// ListPeers returns all currently live nodes in the cluster.
	ListPeers(ctx context.Context) []NodeInfo
}

// PeerMeshDirectory adapts the built-in Node Peer Mesh to the Directory interface.
type PeerMeshDirectory struct {
	node *Node
}

// NewPeerMeshDirectory wraps n as a Directory implementation.
func NewPeerMeshDirectory(n *Node) *PeerMeshDirectory {
	return &PeerMeshDirectory{node: n}
}

func (d *PeerMeshDirectory) Register(context.Context, NodeInfo) error {
	d.node.SyncOnce()
	return nil
}

func (d *PeerMeshDirectory) Lookup(_ context.Context, pathName string) (NodeInfo, bool) {
	return d.node.FindOrigin(pathName)
}

func (d *PeerMeshDirectory) ListPeers(context.Context) []NodeInfo {
	return d.node.Peers()
}
