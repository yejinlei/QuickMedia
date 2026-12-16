// Copyright 2026 QuickMedia contributors
// SPDX-License-Identifier: Apache-2.0

// Command qm-vision is a lightweight Computer Vision & VLM sidecar worker for QuickMedia.
// It periodically captures KeyTap JPEG frames (/api/v1/snap), runs zero-GPU video quality
// diagnostics (black-screen / occlusion detection), and optionally sends frames to any
// OpenAI-compatible Vision-Language Model (Qwen-VL / Ollama / GPT-4o) to detect events
// and trigger automatic 30s MP4 event recordings or webhook alerts.
package main

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"flag"
	"fmt"
	"image"
	_ "image/jpeg"
	"io"
	"log"
	"math"
	"net/http"
	"net/url"
	"strings"
	"time"
)

type FrameQuality struct {
	Width        int     `json:"width"`
	Height       int     `json:"height"`
	MeanLuma     float64 `json:"mean_luma"`
	StdDevLuma   float64 `json:"stddev_luma"`
	BlackScreen  bool    `json:"black_screen"`
	OccludedFlat bool    `json:"occluded_flat"`
}

// AnalyzeJPEG computes luma mean and standard deviation to detect black-screen or
// occluded/solid-color camera feeds without requiring a GPU.
func AnalyzeJPEG(jpegBytes []byte) (FrameQuality, error) {
	img, _, err := image.Decode(bytes.NewReader(jpegBytes))
	if err != nil {
		return FrameQuality{}, err
	}
	b := img.Bounds()
	w, h := b.Dx(), b.Dy()
	if w == 0 || h == 0 {
		return FrameQuality{}, fmt.Errorf("empty image")
	}
	stepX := max(1, w/64)
	stepY := max(1, h/36)
	var sum, sumSq float64
	var n float64
	for y := b.Min.Y; y < b.Max.Y; y += stepY {
		for x := b.Min.X; x < b.Max.X; x += stepX {
			r, g, bl, _ := img.At(x, y).RGBA()
			luma := (0.299*float64(r>>8) + 0.587*float64(g>>8) + 0.114*float64(bl>>8))
			sum += luma
			sumSq += luma * luma
			n++
		}
	}
	mean := sum / n
	variance := math.Max(0, (sumSq/n)-(mean*mean))
	std := math.Sqrt(variance)
	return FrameQuality{
		Width:        w,
		Height:       h,
		MeanLuma:     mean,
		StdDevLuma:   std,
		BlackScreen:  mean < 12.0 && std < 8.0,
		OccludedFlat: std < 4.0,
	}, nil
}

// CallVLM sends a JPEG frame to an OpenAI-compatible /v1/chat/completions endpoint.
func CallVLM(hc *http.Client, vlmURL, apiKey, model, prompt string, jpegBytes []byte) (string, error) {
	dataURI := "data:image/jpeg;base64," + base64.StdEncoding.EncodeToString(jpegBytes)
	body := map[string]any{
		"model": model,
		"messages": []map[string]any{
			{
				"role": "user",
				"content": []map[string]any{
					{"type": "text", "text": prompt},
					{"type": "image_url", "image_url": map[string]string{"url": dataURI}},
				},
			},
		},
		"max_tokens": 256,
	}
	raw, _ := json.Marshal(body)
	req, err := http.NewRequest(http.MethodPost, vlmURL, bytes.NewReader(raw))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	if apiKey != "" {
		req.Header.Set("Authorization", "Bearer "+apiKey)
	}
	resp, err := hc.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	respBytes, _ := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	if resp.StatusCode >= 400 {
		return "", fmt.Errorf("VLM HTTP %d: %s", resp.StatusCode, string(respBytes))
	}
	var parsed struct {
		Choices []struct {
			Message struct {
				Content string `json:"content"`
			} `json:"message"`
		} `json:"choices"`
	}
	if err := json.Unmarshal(respBytes, &parsed); err != nil || len(parsed.Choices) == 0 {
		return "", fmt.Errorf("invalid VLM response")
	}
	return strings.TrimSpace(parsed.Choices[0].Message.Content), nil
}

func main() {
	qmURL := flag.String("quickmedia", "http://127.0.0.1:8080", "QuickMedia HTTP endpoint")
	pathsFlag := flag.String("paths", "live/cam1", "Comma-separated stream paths to inspect")
	interval := flag.Duration("interval", 5*time.Second, "Inspection interval")
	vlmURL := flag.String("vlm-url", "", "Optional OpenAI-compatible VLM endpoint (e.g. http://127.0.0.1:11434/v1/chat/completions)")
	vlmModel := flag.String("vlm-model", "qwen2.5vl", "VLM model name")
	vlmKey := flag.String("vlm-key", "", "Optional VLM API key")
	prompt := flag.String("prompt", "Describe any anomaly (fire, intrusion, obstruction) in one sentence. Reply OK if normal.", "VLM analysis prompt")
	autoRec := flag.Bool("auto-record", false, "Trigger 30s MP4 recording on QuickMedia when an anomaly is detected")
	flag.Parse()

	base := strings.TrimRight(*qmURL, "/")
	hc := &http.Client{Timeout: 15 * time.Second}
	paths := strings.Split(*pathsFlag, ",")

	log.Printf("qm-vision started: quickmedia=%s paths=%v interval=%s vlm=%v", base, paths, *interval, *vlmURL != "")
	ticker := time.NewTicker(*interval)
	defer ticker.Stop()

	inspectOnce := func() {
		for _, rawP := range paths {
			p := strings.TrimSpace(rawP)
			if p == "" {
				continue
			}
			resp, err := hc.Get(base + "/api/v1/snap?path=" + url.QueryEscape(p))
			if err != nil || resp.StatusCode != 200 {
				if resp != nil {
					resp.Body.Close()
				}
				continue
			}
			jpegData, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
			resp.Body.Close()

			q, err := AnalyzeJPEG(jpegData)
			if err != nil {
				continue
			}
			anomaly := false
			if q.BlackScreen {
				log.Printf("[ALERT] %s: BLACK SCREEN detected (mean=%.1f std=%.1f)", p, q.MeanLuma, q.StdDevLuma)
				anomaly = true
			} else if q.OccludedFlat {
				log.Printf("[ALERT] %s: OCCLUDED/FLAT frame detected (mean=%.1f std=%.1f)", p, q.MeanLuma, q.StdDevLuma)
				anomaly = true
			} else {
				log.Printf("[OK] %s: %dx%d mean=%.1f std=%.1f", p, q.Width, q.Height, q.MeanLuma, q.StdDevLuma)
			}

			if *vlmURL != "" {
				ans, err := CallVLM(hc, *vlmURL, *vlmKey, *vlmModel, *prompt, jpegData)
				if err != nil {
					log.Printf("[VLM-ERR] %s: %v", p, err)
				} else {
					log.Printf("[VLM] %s: %s", p, ans)
					if !strings.EqualFold(ans, "OK") && !strings.HasPrefix(strings.ToUpper(ans), "OK") {
						anomaly = true
					}
				}
			}

			if anomaly && *autoRec {
				recReq, _ := http.NewRequest(http.MethodPost, base+"/api/v1/recordings/start?path="+url.QueryEscape(p)+"&duration=30s", nil)
				if r, err := hc.Do(recReq); err == nil {
					r.Body.Close()
					log.Printf("[REC] %s: triggered 30s anomaly event recording", p)
				}
			}
		}
	}

	inspectOnce()
	for range ticker.C {
		inspectOnce()
	}
}
