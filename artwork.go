package main

import (
	"bytes"
	"context"
	"fmt"
	"image"
	_ "image/jpeg"
	_ "image/png"
	"net/http"
	"regexp"
)

const maxArtworkBytes = 64 << 20

// Artwork is an image suitable for embedding in an MP4 container (JPEG or PNG).
type Artwork struct {
	Data   []byte
	MIME   string
	Ext    string
	Width  int
	Height int
	Source string
}

func (a *Artwork) Pixels() int { return a.Width * a.Height }

func newArtwork(data []byte, source string) (*Artwork, error) {
	a := &Artwork{Data: data, Source: source, MIME: http.DetectContentType(data)}
	switch a.MIME {
	case "image/jpeg":
		a.Ext = ".jpg"
	case "image/png":
		a.Ext = ".png"
	default:
		return nil, fmt.Errorf("unsupported artwork type %q", a.MIME)
	}
	cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("invalid artwork image: %w", err)
	}
	a.Width, a.Height = cfg.Width, cfg.Height
	return a, nil
}

// coverArtArchive fetches original-resolution front covers from coverartarchive.org.
type coverArtArchive struct {
	baseURL string
	http    *httpGetter
}

func (c *coverArtArchive) front(ctx context.Context, kind, mbid string) (*Artwork, error) {
	if mbid == "" {
		return nil, errNotFound
	}
	// "/front" redirects to the original, full-size upload.
	data, err := c.http.get(ctx, fmt.Sprintf("%s/%s/%s/front", c.baseURL, kind, mbid), "image/*", maxArtworkBytes)
	if err != nil {
		return nil, err
	}
	return newArtwork(data, "Cover Art Archive")
}

var itunesArtSizeRe = regexp.MustCompile(`/\d+x\d+[a-z]*(-\d+)?\.(jpg|png|webp)$`)

// hiResITunesArtworkURLs rewrites an iTunes artwork thumbnail URL into
// candidates for the largest available rendition, best first. Apple serves the
// original size (capped at the requested box) and "-999" requests max JPEG quality.
func hiResITunesArtworkURLs(u string) []string {
	if !itunesArtSizeRe.MatchString(u) {
		return []string{u}
	}
	return []string{
		itunesArtSizeRe.ReplaceAllString(u, "/10000x10000-999.jpg"),
		itunesArtSizeRe.ReplaceAllString(u, "/3000x3000bb.jpg"),
		u,
	}
}
