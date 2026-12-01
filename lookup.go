package main

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"
)

var errNoMatch = errors.New("no matching release found online")

// LookupResult is the outcome of an online metadata lookup for one track.
type LookupResult struct {
	Meta     Metadata
	Source   string // "MusicBrainz", "iTunes" or "" if no tags were found
	Art      *Artwork
	Warnings []string
}

type lookupEndpoints struct {
	MusicBrainz string
	CoverArt    string
	ITunes      string
	// MinInterval between MusicBrainz/iTunes requests; zero means the
	// services' published limits (tests use a tiny value).
	MinInterval time.Duration
}

var defaultEndpoints = lookupEndpoints{
	MusicBrainz: "https://musicbrainz.org/ws/2",
	CoverArt:    "https://coverartarchive.org",
	ITunes:      "https://itunes.apple.com",
}

// Lookup resolves tags and artwork online. It is safe for concurrent use.
type Lookup struct {
	mb       *musicBrainz
	caa      *coverArtArchive
	itunes   *iTunes
	fetchArt bool

	mu            sync.Mutex
	albumLocks    map[string]*sync.Mutex
	albumReleases map[string]string
	artCache      map[string]*Artwork // nil value = already tried, nothing found
}

func NewLookup(ep lookupEndpoints, fetchArt bool, itunesCountry string) *Lookup {
	mbInterval, itInterval := 1100*time.Millisecond, time.Second
	if ep.MinInterval > 0 {
		mbInterval, itInterval = ep.MinInterval, ep.MinInterval
	}
	return &Lookup{
		mb:            newMusicBrainz(ep.MusicBrainz, newHTTPGetter(mbInterval)),
		caa:           &coverArtArchive{baseURL: ep.CoverArt, http: newHTTPGetter(0)},
		itunes:        &iTunes{baseURL: ep.ITunes, country: itunesCountry, http: newHTTPGetter(itInterval)},
		fetchArt:      fetchArt,
		albumLocks:    map[string]*sync.Mutex{},
		albumReleases: map[string]string{},
		artCache:      map[string]*Artwork{},
	}
}

func albumKey(m Metadata) string {
	if m.Album == "" {
		return ""
	}
	return normalize(firstNonEmpty(m.AlbumArtist, m.Artist)) + "|" + normalize(m.Album)
}

// lockAlbum serializes lookups of the same album (e.g. disc folders of one
// set) so they share a single release choice and a single artwork download.
func (l *Lookup) lockAlbum(key string) func() {
	if key == "" {
		return func() {}
	}
	l.mu.Lock()
	mu, ok := l.albumLocks[key]
	if !ok {
		mu = &sync.Mutex{}
		l.albumLocks[key] = mu
	}
	l.mu.Unlock()
	mu.Lock()
	return mu.Unlock
}

// resolveTrack looks up a single track on its own (the caller holds any
// album lock). Artwork is only fetched when withArt is set.
func (l *Lookup) resolveTrack(ctx context.Context, m Metadata, durationSec float64, withArt bool) *LookupResult {
	res := &LookupResult{}
	rel, med, tr, err := l.resolveMusicBrainz(ctx, m, albumKey(m), durationSec)
	if ctx.Err() != nil {
		return res
	}
	if err != nil {
		res.Warnings = append(res.Warnings, "MusicBrainz: "+err.Error())
	}

	var song *itunesResult
	if rel != nil {
		res.Meta = metadataFromRelease(rel, med, tr)
		if res.Meta.Genre == "" {
			res.Meta.Genre = topGenre(l.mb.releaseGroupGenres(ctx, rel.ReleaseGroup.ID))
		}
		res.Source = "MusicBrainz"
	} else {
		song, err = l.itunes.findSong(ctx, m, durationSec)
		if err != nil {
			res.Warnings = append(res.Warnings, "iTunes: "+err.Error())
		}
		if song != nil {
			res.Meta = metadataFromITunes(song)
			res.Source = "iTunes"
		}
	}

	if withArt {
		merged := m
		merged.Merge(res.Meta)
		res.Art = l.artwork(ctx, rel, song, merged, &res.Warnings)
	}
	return res
}

func (l *Lookup) resolveMusicBrainz(ctx context.Context, m Metadata, key string, durationSec float64) (*mbRelease, *mbMedium, *mbTrack, error) {
	var candidates []string
	if m.ReleaseID != "" {
		candidates = append(candidates, m.ReleaseID)
	}
	if key != "" {
		l.mu.Lock()
		if id := l.albumReleases[key]; id != "" && id != m.ReleaseID {
			candidates = append(candidates, id)
		}
		l.mu.Unlock()
	}
	for _, id := range candidates {
		rel, err := l.mb.release(ctx, id)
		if err != nil {
			if ctx.Err() != nil {
				return nil, nil, nil, ctx.Err()
			}
			continue
		}
		if med, tr := rel.findTrack(m, m.RecordingID); tr != nil {
			l.rememberRelease(key, rel.ID)
			return rel, med, tr, nil
		}
	}

	recID, relID, err := l.mb.findRecording(ctx, m, durationSec)
	if err != nil {
		return nil, nil, nil, err
	}
	if relID == "" {
		return nil, nil, nil, nil
	}
	rel, err := l.mb.release(ctx, relID)
	if err != nil {
		return nil, nil, nil, err
	}
	med, tr := rel.findTrack(m, recID)
	if tr == nil {
		return nil, nil, nil, nil
	}
	l.rememberRelease(key, rel.ID)
	return rel, med, tr, nil
}

func (l *Lookup) rememberRelease(key, id string) {
	if key == "" {
		return
	}
	l.mu.Lock()
	l.albumReleases[key] = id
	l.mu.Unlock()
}

func (l *Lookup) artwork(ctx context.Context, rel *mbRelease, song *itunesResult, m Metadata, warnings *[]string) *Artwork {
	cacheKey := "album:" + albumKey(m)
	if rel != nil {
		cacheKey = "mb:" + rel.ID
	} else if albumKey(m) == "" {
		cacheKey = ""
	}
	if cacheKey != "" {
		l.mu.Lock()
		art, ok := l.artCache[cacheKey]
		l.mu.Unlock()
		if ok {
			return art
		}
	}

	// Sources are tried in order until one is "hi-res"; the largest image wins.
	const hiResMinSide = 1400
	var art *Artwork
	try := func(fetch func() (*Artwork, error), what string) {
		if ctx.Err() != nil || (art != nil && min(art.Width, art.Height) >= hiResMinSide) {
			return
		}
		a, err := fetch()
		if err != nil && !errors.Is(err, errNotFound) && ctx.Err() == nil {
			*warnings = append(*warnings, fmt.Sprintf("%s: %v", what, err))
		}
		if a != nil && (art == nil || a.Pixels() > art.Pixels()) {
			art = a
		}
	}
	if rel != nil {
		try(func() (*Artwork, error) { return l.caa.front(ctx, "release", rel.ID) }, "Cover Art Archive")
		try(func() (*Artwork, error) { return l.caa.front(ctx, "release-group", rel.ReleaseGroup.ID) }, "Cover Art Archive")
	}
	try(func() (*Artwork, error) {
		artURL := ""
		if song != nil {
			artURL = song.ArtworkURL100
		} else {
			alb, err := l.itunes.findAlbum(ctx, firstNonEmpty(m.AlbumArtist, m.Artist), m.Album)
			if err != nil || alb == nil {
				return nil, err
			}
			artURL = alb.ArtworkURL100
		}
		if artURL == "" {
			return nil, nil
		}
		var lastErr error
		for _, u := range hiResITunesArtworkURLs(artURL) {
			data, err := l.itunes.http.get(ctx, u, "image/*", maxArtworkBytes)
			if err != nil {
				lastErr = err
				continue
			}
			return newArtwork(data, "iTunes")
		}
		return nil, lastErr
	}, "iTunes artwork")

	if cacheKey != "" && ctx.Err() == nil {
		l.mu.Lock()
		l.artCache[cacheKey] = art
		l.mu.Unlock()
	}
	return art
}
