// Copyright 2026 QuickMedia contributors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"fmt"
	"io"
	"path"
	"strings"
)

// extractBinaryFromTarGz finds the executable named binName inside a tar.gz
// archive and returns its bytes. Upstream Prometheus/Grafana/node_exporter
// releases unpack a directory; the binary is the basename that matches binName.
// The first matching entry wins, which is safe because these releases contain
// one executable per name.
func extractBinaryFromTarGz(data []byte, binName string) ([]byte, error) {
	zr, err := gzip.NewReader(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("gzip: %w", err)
	}
	defer zr.Close()

	tr := tar.NewReader(zr)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("tar: %w", err)
		}
		if hdr.Typeflag != tar.TypeReg {
			continue
		}
		base := path.Base(hdr.Name)
		if base == binName || strings.HasPrefix(base, binName+"-") {
			buf := new(bytes.Buffer)
			if _, err := io.Copy(buf, tr); err != nil {
				return nil, fmt.Errorf("tar read %s: %w", hdr.Name, err)
			}
			return buf.Bytes(), nil
		}
	}
	return nil, fmt.Errorf("binary %q not found in archive", binName)
}
