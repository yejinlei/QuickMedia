package main

import (
	"bytes"
	"image"
	"image/color"
	"image/jpeg"
	"testing"
)

func encodeSolidJPEG(c color.RGBA) []byte {
	img := image.NewRGBA(image.Rect(0, 0, 128, 72))
	for y := 0; y < 72; y++ {
		for x := 0; x < 128; x++ {
			img.Set(x, y, c)
		}
	}
	var buf bytes.Buffer
	_ = jpeg.Encode(&buf, img, &jpeg.Options{Quality: 85})
	return buf.Bytes()
}

func TestAnalyzeJPEGBlackAndNormal(t *testing.T) {
	black := encodeSolidJPEG(color.RGBA{0, 0, 0, 255})
	q, err := AnalyzeJPEG(black)
	if err != nil {
		t.Fatalf("analyze black: %v", err)
	}
	if !q.BlackScreen || !q.OccludedFlat {
		t.Fatalf("expected black screen & occluded flat, got %+v", q)
	}

	// Checkerboard pattern (normal high-contrast scene)
	img := image.NewRGBA(image.Rect(0, 0, 128, 72))
	for y := 0; y < 72; y++ {
		for x := 0; x < 128; x++ {
			if ((x/16)+(y/16))%2 == 0 {
				img.Set(x, y, color.RGBA{220, 220, 220, 255})
			} else {
				img.Set(x, y, color.RGBA{30, 30, 30, 255})
			}
		}
	}
	var buf bytes.Buffer
	_ = jpeg.Encode(&buf, img, &jpeg.Options{Quality: 85})
	q2, err := AnalyzeJPEG(buf.Bytes())
	if err != nil {
		t.Fatalf("analyze normal: %v", err)
	}
	if q2.BlackScreen || q2.OccludedFlat {
		t.Fatalf("expected normal frame, got %+v", q2)
	}
}
