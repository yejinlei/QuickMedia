// Copyright 2026 QuickMedia contributors
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
)

// Source describes where a component's binary comes from. Two kinds are
// supported: GitHub releases (the default for most components) and direct
// download URLs (used by Grafana, whose release channel is not GitHub).
type Source struct {
	// Kind is "github" or "url".
	Kind string
	// Repo is owner/repo for GitHub sources.
	Repo string
	// Version is the release tag to fetch; empty means the latest release.
	Version string
	// Asset is the release asset name, or a prefix ending in "*" for a glob
	// match against the platform assets.
	Asset string
	// URL is the direct download URL for kind "url".
	URL string
	// Token is an optional GitHub token, used for private releases or when the
	// unauthenticated rate limit is exhausted.
	Token string
}

// releaseAsset is one entry of a GitHub release's asset list. Only the fields
// the downloader needs are decoded.
type releaseAsset struct {
	Name string `json:"name"`
	URL  string `json:"browser_download_url"`
}

// releaseInfo is the subset of the GitHub release payload used here.
type releaseInfo struct {
	TagName string         `json:"tag_name"`
	Assets  []releaseAsset `json:"assets"`
}

// Assets expands the Asset pattern into platform-specific candidate names,
// ordered so the exact name is tried before the glob. A literal "*" is replaced
// by the goos/goarch pair; a trailing "*" is kept as a prefix candidate because
// real asset names often carry a suffix the spec cannot know (the ".exe" that
// Windows releases add). This lets a spec say "quickmedia-*" and match both
// "quickmedia-linux-amd64" and "quickmedia-windows-amd64.exe". The platform
// comes from the caller so a deployment tool running on Windows can still pick
// the Linux artifact it is about to push over SSH.
func (s Source) Assets(goos, goarch string) []string {
	if s.Asset == "" {
		return nil
	}
	if strings.Contains(s.Asset, "*") {
		out := []string{strings.ReplaceAll(s.Asset, "*", fmt.Sprintf("%s-%s", goos, goarch))}
		if strings.HasSuffix(s.Asset, "*") {
			out = append(out, s.Asset)
		}
		return out
	}
	return []string{s.Asset}
}

// fetchSource downloads the source's artifact and returns its path. A caller
// that does not care where the file lands passes "" and gets a temp file; the
// caller is responsible for removing it. The download is streamed to a temp
// file and renamed, so an interrupted fetch never leaves a truncated binary
// behind at the destination. goos/goarch is the target platform the asset is
// matched against; it is the remote host for a deploy, not necessarily the
// machine qm runs on.
func fetchSource(src Source, goos, goarch, outFile string) (string, error) {
	if outFile == "" {
		f, err := os.CreateTemp("", "qm-*.dl")
		if err != nil {
			return "", err
		}
		name := f.Name()
		_ = f.Close()
		_ = os.Remove(name)
		outFile = name
	}

	if src.Kind == "url" {
		fmt.Printf("downloading %s\n", src.URL)
		if err := writeStream(src.URL, "", outFile); err != nil {
			return "", err
		}
		fmt.Printf("saved %s\n", outFile)
		return outFile, nil
	}

	assets, tag, err := resolveRelease(src.Repo, src.Version, src.Token)
	if err != nil {
		return "", err
	}
	asset, err := pickAsset(assets, src.Assets(goos, goarch), src.Version, goos, goarch)
	if err != nil {
		return "", err
	}

	fmt.Printf("downloading %s (%s)\n", asset.Name, tag)
	if err := downloadToFile(asset.URL, outFile, src.Token); err != nil {
		return "", err
	}
	fmt.Printf("saved %s\n", outFile)
	return outFile, nil
}

// resolveSourceURL works out the download URL for the platform-specific asset
// without downloading it. It is the piece a remote download needs: the URL is
// handed to the remote host, which fetches the artifact with its own egress.
// The machine running qm often cannot reach objects.githubusercontent.com while
// the bare-metal host it is deploying to can reach it fine, so the artifact is
// fetched where it will actually run.
func resolveSourceURL(src Source, goos, goarch string) (string, error) {
	if src.Kind == "url" {
		return src.URL, nil
	}
	assets, _, err := resolveRelease(src.Repo, src.Version, src.Token)
	if err != nil {
		return "", err
	}
	asset, err := pickAsset(assets, src.Assets(goos, goarch), src.Version, goos, goarch)
	if err != nil {
		return "", err
	}
	return asset.URL, nil
}

// resolveRelease fetches the release payload for version (or /releases/latest).
func resolveRelease(repo, version, token string) ([]releaseAsset, string, error) {
	if repo == "" {
		repo = "yejinlei/quickmedia"
	}

	// Without a version the latest release is wanted. That endpoint returns a
	// single object; /releases returns an array of them, which cannot be
	// decoded into releaseInfo and reads the first entry instead of the
	// newest.
	url := fmt.Sprintf("https://api.github.com/repos/%s/releases/latest", repo)
	if version != "" {
		url = fmt.Sprintf("https://api.github.com/repos/%s/releases/tags/%s", repo, version)
	}

	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		return nil, "", err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, "", fmt.Errorf("github release: %w", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return nil, "", fmt.Errorf("github release: HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}

	var info releaseInfo
	if err := json.NewDecoder(resp.Body).Decode(&info); err != nil {
		return nil, "", fmt.Errorf("github release: decode: %w", err)
	}
	return info.Assets, info.TagName, nil
}

// pickAsset selects the asset for the current platform. want is an ordered
// list of candidate names, first match wins. A trailing "*" in a candidate
// switches that candidate to prefix matching. Prefix matching must be
// platform-aware: a spec like "prometheus-*" matches
// "prometheus-3.17.0.linux-amd64.tar.gz" and NOT
// "prometheus-3.17.0.aix-ppc64.tar.gz", so the goos/goarch pair is part of
// the match. Without this, the first asset in the release list (often a
// foreign architecture) wins and the installed binary never runs.
func pickAsset(assets []releaseAsset, want []string, version string, goos, goarch string) (releaseAsset, error) {
	for _, name := range want {
		if name == "" {
			continue
		}
		if strings.HasSuffix(name, "*") {
			prefix := strings.TrimSuffix(name, "*")
			platform := []string{
				goos + "-" + goarch,
				goos + "." + goarch,
				goos + "_" + goarch,
			}
			// Prefer an asset that names the target platform explicitly. Many
			// upstream releases list several architectures; the first match is
			// usually a foreign one, so scan for the platform marker first.
			matched := ""
			for _, a := range assets {
				if !strings.HasPrefix(a.Name, prefix) {
					continue
				}
				if matched == "" {
					matched = a.Name
				}
				for _, p := range platform {
					if strings.Contains(a.Name, p) {
						return a, nil
					}
				}
			}
			if matched != "" {
				return assetByName(assets, matched), nil
			}
			continue
		}
		for _, a := range assets {
			if a.Name == name {
				return a, nil
			}
		}
	}

	names := make([]string, 0, len(assets))
	for _, a := range assets {
		names = append(names, a.Name)
	}
	return releaseAsset{}, fmt.Errorf("no matching asset for %s in release; available: %s", strings.Join(want, " / "), strings.Join(names, ", "))
}

// assetByName finds the asset whose name equals name, or a zero value.
func assetByName(assets []releaseAsset, name string) releaseAsset {
	for _, a := range assets {
		if a.Name == name {
			return a
		}
	}
	return releaseAsset{}
}

// downloadToFile streams url into outPath via a temp file, then renames it.
func downloadToFile(url, outPath, token string) error {
	tmp := outPath + ".qm.tmp"
	if err := writeStream(url, token, tmp); err != nil {
		return err
	}
	return os.Rename(tmp, outPath)
}

// writeStream fetches url and writes the body to dest.
func writeStream(url, token, dest string) error {
	req, err := http.NewRequest(http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return fmt.Errorf("download: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return fmt.Errorf("download: HTTP %d: %s", resp.StatusCode, strings.TrimSpace(string(body)))
	}

	f, err := os.Create(dest)
	if err != nil {
		return err
	}
	defer f.Close()

	n, err := io.Copy(f, resp.Body)
	if err != nil {
		return fmt.Errorf("download: write: %w", err)
	}
	if n == 0 {
		return fmt.Errorf("download: empty response")
	}
	return nil
}
