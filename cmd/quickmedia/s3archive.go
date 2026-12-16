// Copyright 2026 QuickMedia contributors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// S3Config configures pure-Go AWS SigV4 archival for completed MP4 recordings
// (compatible with AWS S3, Aliyun OSS, MinIO, Cloudflare R2, Tencent COS).
type S3Config struct {
	Endpoint    string
	Bucket      string
	Region      string
	AccessKey   string
	SecretKey   string
	Prefix      string
	DeleteLocal bool
}

// S3Archiver watches recDir for completed .mp4 files and uploads them asynchronously.
type S3Archiver struct {
	cfg      S3Config
	recDir   string
	hc       *http.Client
	uploaded map[string]bool
	onDone   func(fileName, remoteURL string, size int64)
}

func NewS3Archiver(recDir string, cfg S3Config, onDone func(fileName, remoteURL string, size int64)) *S3Archiver {
	if cfg.Region == "" {
		cfg.Region = "us-east-1"
	}
	if cfg.Prefix == "" {
		cfg.Prefix = "quickmedia/"
	}
	if !strings.HasSuffix(cfg.Prefix, "/") {
		cfg.Prefix += "/"
	}
	return &S3Archiver{
		cfg:      cfg,
		recDir:   recDir,
		hc:       &http.Client{Timeout: 60 * time.Second},
		uploaded: make(map[string]bool),
		onDone:   onDone,
	}
}

func (a *S3Archiver) Start(ctx context.Context) {
	if a == nil || a.cfg.Endpoint == "" || a.cfg.Bucket == "" {
		return
	}
	go func() {
		ticker := time.NewTicker(10 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				a.scanOnce(ctx)
			}
		}
	}()
}

func (a *S3Archiver) scanOnce(ctx context.Context) {
	entries, err := os.ReadDir(a.recDir)
	if err != nil {
		return
	}
	now := time.Now()
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(strings.ToLower(e.Name()), ".mp4") {
			continue
		}
		if a.uploaded[e.Name()] {
			continue
		}
		info, err := e.Info()
		if err != nil || now.Sub(info.ModTime()) < 5*time.Second {
			continue // skip actively written MP4
		}
		fullPath := filepath.Join(a.recDir, e.Name())
		remoteURL, err := a.UploadFile(ctx, fullPath, a.cfg.Prefix+e.Name())
		if err != nil {
			slog.Warn("s3archive: upload failed", "file", e.Name(), "err", err)
			continue
		}
		a.uploaded[e.Name()] = true
		slog.Info("s3archive: uploaded mp4", "file", e.Name(), "url", remoteURL)
		if a.onDone != nil {
			a.onDone(e.Name(), remoteURL, info.Size())
		}
		if a.cfg.DeleteLocal {
			_ = os.Remove(fullPath)
		}
	}
}

// UploadFile uploads localPath to S3/OSS/MinIO using AWS Signature Version 4 (path-style).
func (a *S3Archiver) UploadFile(ctx context.Context, localPath, objectKey string) (string, error) {
	data, err := os.ReadFile(localPath)
	if err != nil {
		return "", err
	}
	base := strings.TrimRight(a.cfg.Endpoint, "/")
	key := strings.TrimLeft(objectKey, "/")
	targetURL := fmt.Sprintf("%s/%s/%s", base, a.cfg.Bucket, key)
	u, err := url.Parse(targetURL)
	if err != nil {
		return "", err
	}

	now := time.Now().UTC()
	amzDate := now.Format("20060102T150405Z")
	dateStamp := now.Format("20060102")
	payloadHash := sha256Hex(data)

	req, err := http.NewRequestWithContext(ctx, http.MethodPut, targetURL, bytes.NewReader(data))
	if err != nil {
		return "", err
	}
	req.Header.Set("Host", u.Host)
	req.Header.Set("Content-Type", "video/mp4")
	req.Header.Set("x-amz-date", amzDate)
	req.Header.Set("x-amz-content-sha256", payloadHash)

	canonicalHeaders := fmt.Sprintf("host:%s\nx-amz-content-sha256:%s\nx-amz-date:%s\n", u.Host, payloadHash, amzDate)
	signedHeaders := "host;x-amz-content-sha256;x-amz-date"
	canonicalReq := fmt.Sprintf("PUT\n%s\n\n%s\n%s\n%s", u.EscapedPath(), canonicalHeaders, signedHeaders, payloadHash)

	scope := fmt.Sprintf("%s/%s/s3/aws4_request", dateStamp, a.cfg.Region)
	stringToSign := fmt.Sprintf("AWS4-HMAC-SHA256\n%s\n%s\n%s", amzDate, scope, sha256Hex([]byte(canonicalReq)))

	kDate := hmacSHA256([]byte("AWS4"+a.cfg.SecretKey), dateStamp)
	kRegion := hmacSHA256(kDate, a.cfg.Region)
	kService := hmacSHA256(kRegion, "s3")
	kSigning := hmacSHA256(kService, "aws4_request")
	sig := hex.EncodeToString(hmacSHA256(kSigning, stringToSign))

	auth := fmt.Sprintf("AWS4-HMAC-SHA256 Credential=%s/%s, SignedHeaders=%s, Signature=%s",
		a.cfg.AccessKey, scope, signedHeaders, sig)
	req.Header.Set("Authorization", auth)

	resp, err := a.hc.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		b, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return "", fmt.Errorf("s3 PUT %d: %s", resp.StatusCode, strings.TrimSpace(string(b)))
	}
	return targetURL, nil
}

func sha256Hex(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

func hmacSHA256(key []byte, data string) []byte {
	m := hmac.New(sha256.New, key)
	m.Write([]byte(data))
	return m.Sum(nil)
}
