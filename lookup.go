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
	// MinInterval between requests to each service; zero means the
	// services' published limits (tests use a tiny value).
	MinInterval time.Duration
	// CacheDir overrides the artwork cache location (tests use a temp dir).
	CacheDir string
}

var defaultEndpoints = lookupEndpoints{
	MusicBrainz: "https://musicbrainz.org/ws/2",
	CoverArt:    "https://coverartarchive.org",
	ITunes:      "https://itunes.apple.com",
}

// Artwork sources accepted by -art-sources.
const (
	artITunes = "itunes"
	artCAA    = "caa"
)

// LookupConfig configures online lookups.
type LookupConfig struct {
	Endpoints     lookupEndpoints
	FetchArt      bool
	ITunesCountry string
	// ArtSources lists artwork sources in the order they are tried.
	ArtSources []string
	// CAAFullSize downloads original Cover Art Archive uploads (which can
	// be tens of MB) instead of the 1200px thumbnail.
	CAAFullSize bool
}

// caaBlockTime is how long the Cover Art Archive is left alone after it
// refuses a request without saying when to come back.
const caaBlockTime = 24 * time.Hour

// Lookup resolves tags and artwork online. It is safe for concurrent use.
type Lookup struct {
	mb          *musicBrainz
	caa         *coverArtArchive
	itunes      *iTunes
	itunesCDN   *httpGetter
	cache       *diskCache
	fetchArt    bool
	artSources  []string
	caaFullSize bool

	// caaMu allows a single Cover Art Archive download at a time.
	caaMu      sync.Mutex
	caaWarned  bool
	caaBlocked time.Time

	mu            sync.Mutex
	albumLocks    map[string]*sync.Mutex
	albumReleases map[string]string
	artCache      map[string]*Artwork // nil value = already tried, nothing found
}

func NewLookup(cfg LookupConfig) *Lookup {
	ep := cfg.Endpoints
	// MusicBrainz allows 1 request/s; Apple's Search API about 20/minute.
	// The Internet Archive (which serves Cover Art Archive images) blocks
	// clients that download quickly or in parallel.
	mbInterval, itInterval, caaInterval, cdnInterval := 1100*time.Millisecond, 3*time.Second, 3*time.Second, 250*time.Millisecond
	if ep.MinInterval > 0 {
		mbInterval, itInterval, caaInterval, cdnInterval = ep.MinInterval, ep.MinInterval, ep.MinInterval, ep.MinInterval
	}
	caaHTTP := newHTTPGetter(caaInterval)
	caaHTTP.attempts, caaHTTP.failFast = 2, true
	cdn := newHTTPGetter(cdnInterval)
	cdn.attempts = 3
	cacheDir := ep.CacheDir
	if cacheDir == "" {
		cacheDir = defaultCacheDir()
	}
	sources := cfg.ArtSources
	if len(sources) == 0 {
		sources = []string{artITunes, artCAA}
	}
	l := &Lookup{
		mb:            newMusicBrainz(ep.MusicBrainz, newHTTPGetter(mbInterval)),
		caa:           &coverArtArchive{baseURL: ep.CoverArt, http: caaHTTP},
		itunes:        &iTunes{baseURL: ep.ITunes, country: cfg.ITunesCountry, http: newHTTPGetter(itInterval)},
		itunesCDN:     cdn,
		cache:         &diskCache{dir: cacheDir},
		fetchArt:      cfg.FetchArt,
		artSources:    sources,
		caaFullSize:   cfg.CAAFullSize,
		albumLocks:    map[string]*sync.Mutex{},
		albumReleases: map[string]string{},
		artCache:      map[string]*Artwork{},
	}
	l.caaBlocked = l.cache.blockedUntil(artCAA)
	return l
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
		if err != nil && !errors.Is(err, errNotFound) && !errors.Is(err, errSkipped) && ctx.Err() == nil {
			*warnings = append(*warnings, fmt.Sprintf("%s: %v", what, err))
		}
		if a != nil && (art == nil || a.Pixels() > art.Pixels()) {
			art = a
		}
	}
	for _, src := range l.artSources {
		switch src {
		case artITunes:
			try(func() (*Artwork, error) { return l.itunesArtwork(ctx, song, m) }, "iTunes artwork")
		case artCAA:
			if rel == nil {
				continue
			}
			// Only ask for a release's cover if MusicBrainz says it has one;
			// the release group's cover is the fallback.
			if rel.CoverArtArchive.Front {
				try(func() (*Artwork, error) { return l.caaFront(ctx, "release", rel.ID, warnings) }, "Cover Art Archive")
			}
			try(func() (*Artwork, error) {
				return l.caaFront(ctx, "release-group", rel.ReleaseGroup.ID, warnings)
			}, "Cover Art Archive")
		}
	}

	if cacheKey != "" && ctx.Err() == nil {
		l.mu.Lock()
		l.artCache[cacheKey] = art
		l.mu.Unlock()
	}
	return art
}

var errSkipped = errors.New("skipped")

// cachedGet downloads url through the disk cache.
func (l *Lookup) cachedGet(ctx context.Context, g *httpGetter, url string) ([]byte, error) {
	if data, miss, ok := l.cache.get(url); ok {
		if miss {
			return nil, errNotFound
		}
		return data, nil
	}
	data, err := g.get(ctx, url, "image/*", maxArtworkBytes)
	switch {
	case errors.Is(err, errNotFound):
		l.cache.putMiss(url)
	case err == nil:
		l.cache.put(url, data)
	}
	return data, err
}

func (l *Lookup) itunesArtwork(ctx context.Context, song *itunesResult, m Metadata) (*Artwork, error) {
	artURL := ""
	if song != nil {
		artURL = song.ArtworkURL100
	} else if m.Album != "" {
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
		data, err := l.cachedGet(ctx, l.itunesCDN, u)
		if err != nil {
			lastErr = err
			continue
		}
		return newArtwork(data, "iTunes")
	}
	return nil, lastErr
}

// caaFront downloads a front cover from the Cover Art Archive, one at a time.
// When the archive refuses a request it isn't contacted again until the
// block expires; the block is saved so later runs respect it too.
func (l *Lookup) caaFront(ctx context.Context, kind, mbid string, warnings *[]string) (*Artwork, error) {
	if mbid == "" {
		return nil, errNotFound
	}
	url := l.caa.frontURL(kind, mbid, l.caaFullSize)
	if data, miss, ok := l.cache.get(url); ok {
		if miss {
			return nil, errNotFound
		}
		return newArtwork(data, "Cover Art Archive")
	}

	l.caaMu.Lock()
	defer l.caaMu.Unlock()
	if time.Now().Before(l.caaBlocked) {
		if !l.caaWarned {
			l.caaWarned = true
			*warnings = append(*warnings, fmt.Sprintf("Cover Art Archive: not contacted until %s because it refused earlier requests", l.caaBlocked.Local().Format("Jan 2 15:04")))
		}
		return nil, errSkipped
	}
	data, err := l.cachedGet(ctx, l.caa.http, url)
	var throttled *errThrottled
	if errors.As(err, &throttled) {
		wait := max(throttled.RetryAfter, caaBlockTime)
		l.caaBlocked = time.Now().Add(wait)
		l.cache.block(artCAA, l.caaBlocked)
		l.caaWarned = true
		return nil, fmt.Errorf("%v; not contacting it again until %s", err, l.caaBlocked.Local().Format("Jan 2 15:04"))
	}
	if err != nil {
		return nil, err
	}
	return newArtwork(data, "Cover Art Archive")
}
