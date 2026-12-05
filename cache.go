package main

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// missTTL is how long a "no artwork here" answer is remembered.
const missTTL = 7 * 24 * time.Hour

// diskCache stores downloaded artwork and service back-off state so that
// re-running the tool doesn't download the same images again. A nil or
// zero-value cache does nothing.
type diskCache struct {
	dir string
}

func defaultCacheDir() string {
	d, err := os.UserCacheDir()
	if err != nil {
		return ""
	}
	return filepath.Join(d, "flac2alac")
}

func (c *diskCache) path(kind, key string) string {
	h := sha256.Sum256([]byte(key))
	return filepath.Join(c.dir, kind, hex.EncodeToString(h[:16]))
}

func (c *diskCache) write(path string, data []byte) {
	if os.MkdirAll(filepath.Dir(path), 0o755) != nil {
		return
	}
	tmp := path + ".tmp"
	if os.WriteFile(tmp, data, 0o644) == nil {
		os.Rename(tmp, path)
	}
}

// get returns a cached download for key. miss reports a remembered 404.
func (c *diskCache) get(key string) (data []byte, miss, ok bool) {
	if c == nil || c.dir == "" {
		return nil, false, false
	}
	if data, err := os.ReadFile(c.path("art", key)); err == nil && len(data) > 0 {
		return data, false, true
	}
	if st, err := os.Stat(c.path("miss", key)); err == nil && time.Since(st.ModTime()) < missTTL {
		return nil, true, true
	}
	return nil, false, false
}

func (c *diskCache) put(key string, data []byte) {
	if c != nil && c.dir != "" {
		c.write(c.path("art", key), data)
	}
}

func (c *diskCache) putMiss(key string) {
	if c != nil && c.dir != "" {
		c.write(c.path("miss", key), nil)
	}
}

// blockedUntil returns when a service may be contacted again.
func (c *diskCache) blockedUntil(service string) time.Time {
	if c == nil || c.dir == "" {
		return time.Time{}
	}
	data, err := os.ReadFile(filepath.Join(c.dir, service+".blocked-until"))
	if err != nil {
		return time.Time{}
	}
	t, _ := time.Parse(time.RFC3339, strings.TrimSpace(string(data)))
	return t
}

func (c *diskCache) block(service string, until time.Time) {
	if c != nil && c.dir != "" {
		c.write(filepath.Join(c.dir, service+".blocked-until"), []byte(until.UTC().Format(time.RFC3339)))
	}
}
