package agentbrowser

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
)

// ErrChecksum: the file is not the pinned release.
var ErrChecksum = errors.New("agentbrowser: checksum mismatch (not the pinned release)")

// MaxBinary bounds a download.
const MaxBinary = 64 << 20

// Verify checks that path is the pinned binary for asset.
func Verify(path, asset string) error {
	want, ok := Checksums[asset]
	if !ok {
		return fmt.Errorf("agentbrowser: unknown asset %s", asset)
	}
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, io.LimitReader(f, MaxBinary+1)); err != nil {
		return err
	}
	if hex.EncodeToString(h.Sum(nil)) != want {
		return ErrChecksum
	}
	return nil
}

// Locate returns the binary to run: the configured path when it verifies, else
// <dir>/agent-browser-<Version> when present and verified. It never downloads; the
// worker installs only on the owner's command (Install, `mado browser install`).
func Locate(configured, dir string) (string, error) {
	asset, err := HostAsset()
	if err != nil {
		return "", err
	}
	for _, p := range []string{configured, filepath.Join(dir, "agent-browser-"+Version)} {
		if p == "" {
			continue
		}
		if _, err := os.Stat(p); err != nil {
			continue
		}
		if err := Verify(p, asset); err != nil {
			return "", fmt.Errorf("%s: %w", p, err)
		}
		return p, nil
	}
	return "", errors.New("agentbrowser: not installed")
}

// Install downloads the pinned asset for this platform into dir (0700), checks its
// SHA-256 and returns the binary's path. A file that does not verify is removed.
func Install(ctx context.Context, client *http.Client, dir string) (string, error) {
	asset, err := HostAsset()
	if err != nil {
		return "", err
	}
	return install(ctx, client, ReleaseURL+asset, Checksums[asset], dir)
}

func install(ctx context.Context, client *http.Client, url, sum, dir string) (string, error) {
	if client == nil {
		client = http.DefaultClient
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, "GET", url, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "mado-worker")
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("agentbrowser: download: %s", resp.Status)
	}
	tmp, err := os.CreateTemp(dir, ".agent-browser-*")
	if err != nil {
		return "", err
	}
	defer os.Remove(tmp.Name())
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(tmp, h), io.LimitReader(resp.Body, MaxBinary+1))
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return "", err
	}
	if n > MaxBinary {
		return "", errors.New("agentbrowser: download too large")
	}
	if hex.EncodeToString(h.Sum(nil)) != sum {
		return "", ErrChecksum
	}
	if err := os.Chmod(tmp.Name(), 0o755); err != nil {
		return "", err
	}
	dst := filepath.Join(dir, "agent-browser-"+Version)
	if err := os.Rename(tmp.Name(), dst); err != nil {
		return "", err
	}
	return dst, nil
}
