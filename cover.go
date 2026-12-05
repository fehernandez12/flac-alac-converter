package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// folderImageNames are cover file names commonly shipped with rips, best first.
var folderImageNames = []string{"cover", "folder", "front", "albumart", "album", "albumartlarge", "artwork"}

// findFolderImage returns the cover image stored next to the audio files in
// dir (e.g. cover.jpg or folder.png), or nil if there is none.
func findFolderImage(dir string) *Artwork {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	rank := func(name string) int {
		stem := strings.ToLower(strings.TrimSuffix(name, filepath.Ext(name)))
		stem = strings.NewReplacer(" ", "", "_", "", "-", "").Replace(stem)
		for i, n := range folderImageNames {
			if stem == n {
				return i
			}
		}
		return -1
	}
	var names []string
	for _, e := range entries {
		ext := strings.ToLower(filepath.Ext(e.Name()))
		if !e.IsDir() && (ext == ".jpg" || ext == ".jpeg" || ext == ".png") && rank(e.Name()) >= 0 {
			names = append(names, e.Name())
		}
	}
	sort.SliceStable(names, func(i, j int) bool { return rank(names[i]) < rank(names[j]) })
	for _, n := range names {
		data, err := os.ReadFile(filepath.Join(dir, n))
		if err != nil || int64(len(data)) > maxArtworkBytes {
			continue
		}
		if art, err := newArtwork(data, n); err == nil {
			return art
		}
	}
	return nil
}

// ExtractArt returns the embedded cover of a file as a JPEG or PNG image.
func (c *Converter) ExtractArt(ctx context.Context, path string, info *AudioInfo) (*Artwork, error) {
	if !info.HasArt {
		return nil, errors.New("no embedded artwork")
	}
	codec := "copy"
	format := "image2pipe"
	if info.ArtCodec != "mjpeg" && info.ArtCodec != "png" {
		codec = "png"
	}
	cmd := exec.CommandContext(ctx, c.FFmpeg, "-hide_banner", "-nostdin", "-v", "error", "-i", path,
		"-map", "0:"+strconv.Itoa(info.ArtStream), "-frames:v", "1", "-c:v", codec, "-f", format, "-")
	data, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("extracting artwork: %w", err)
	}
	return newArtwork(data, "embedded in "+filepath.Base(path))
}

// coverCandidate is a possible cover for a track or album.
type coverCandidate struct {
	art      *Artwork // nil for "the track's own embedded cover"
	from     *task    // track whose embedded cover this is (art == nil)
	pixels   int
	priority int // tie-breaker, lower wins
}

func best(cands []coverCandidate) *coverCandidate {
	var b *coverCandidate
	for i := range cands {
		c := &cands[i]
		if c.pixels <= 0 {
			continue
		}
		if b == nil || c.pixels > b.pixels || (c.pixels == b.pixels && c.priority < b.priority) {
			b = c
		}
	}
	return b
}

// chooseCovers decides the cover for every track. All tracks of an album get
// the same cover: the largest of the downloaded artwork, a cover image in
// the folder, and the covers embedded in any of the album's tracks. Loose
// tracks without an album title keep their own cover, falling back to the
// downloaded one and then the folder image.
func (a *app) chooseCovers(ctx context.Context, tasks []*task, albums [][]int) {
	folderArt := map[string]*Artwork{}
	folder := func(dir string) *Artwork {
		art, ok := folderArt[dir]
		if !ok {
			art = findFolderImage(dir)
			folderArt[dir] = art
		}
		return art
	}
	pixels := func(art *Artwork) int {
		if art == nil {
			return 0
		}
		return art.Pixels()
	}

	for _, album := range albums {
		if ctx.Err() != nil {
			return
		}
		ts := make([]*task, len(album))
		for k, i := range album {
			ts[k] = tasks[i]
		}
		var downloaded *Artwork
		for _, t := range ts {
			if t.lookup != nil && t.lookup.Art != nil && downloaded == nil {
				downloaded = t.lookup.Art
			}
		}

		if ts[0].meta.Album == "" {
			// Loose tracks: each keeps its own cover where it has one.
			for _, t := range ts {
				var dl *Artwork
				if t.lookup != nil {
					dl = t.lookup.Art
				}
				fa := folder(filepath.Dir(t.j.in))
				c := best([]coverCandidate{
					{from: t, pixels: t.info.ArtWidth * t.info.ArtHeight, priority: 0},
					{art: dl, pixels: pixels(dl), priority: 1},
					{art: fa, pixels: pixels(fa), priority: 2},
				})
				if c != nil {
					t.cover = c.art
				}
			}
			continue
		}

		fa := folder(filepath.Dir(ts[0].j.in))
		cands := []coverCandidate{
			{art: downloaded, pixels: pixels(downloaded), priority: 0},
			{art: fa, pixels: pixels(fa), priority: 1},
		}
		for _, t := range ts {
			if t.info.HasArt {
				cands = append(cands, coverCandidate{from: t, pixels: t.info.ArtWidth * t.info.ArtHeight, priority: 2})
			}
		}
		c := best(cands)
		if c == nil {
			continue
		}
		art := c.art
		if art == nil {
			// An embedded cover wins: copy it out once for the other tracks.
			extracted, err := a.conv.ExtractArt(ctx, c.from.j.in, c.from.info)
			if err != nil {
				c.from.warnings = append(c.from.warnings, err.Error())
			}
			art = extracted
			if art == nil {
				if alt := best(cands[:2]); alt != nil {
					art = alt.art
				}
			}
		}
		for _, t := range ts {
			switch {
			case c.art == nil && t.j.in == c.from.j.in:
				t.cover = nil // its own (identical) embedded cover
			case art != nil:
				t.cover = art
			}
		}
	}
}

// coverNote describes the cover a track will get, or "" if it has none.
func coverNote(t *task) string {
	switch {
	case t.cover != nil:
		return fmt.Sprintf("art: %dx%d from %s", t.cover.Width, t.cover.Height, t.cover.Source)
	case t.info.HasArt:
		return fmt.Sprintf("art: embedded %dx%d", t.info.ArtWidth, t.info.ArtHeight)
	}
	return ""
}
