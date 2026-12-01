package main

import (
	"context"
	"math"
	"net/url"
	"strconv"
)

type itunesResult struct {
	WrapperType      string `json:"wrapperType"`
	CollectionID     int64  `json:"collectionId"`
	CollectionType   string `json:"collectionType"`
	ArtistName       string `json:"artistName"`
	CollectionName   string `json:"collectionName"`
	CollectionArtist string `json:"collectionArtistName"`
	TrackName        string `json:"trackName"`
	ReleaseDate      string `json:"releaseDate"`
	PrimaryGenreName string `json:"primaryGenreName"`
	TrackNumber      int    `json:"trackNumber"`
	TrackCount       int    `json:"trackCount"`
	DiscNumber       int    `json:"discNumber"`
	DiscCount        int    `json:"discCount"`
	TrackTimeMillis  int    `json:"trackTimeMillis"`
	Copyright        string `json:"copyright"`
	ArtworkURL100    string `json:"artworkUrl100"`
}

// iTunes is a client for the public iTunes Search API, used as a fallback
// source for tags and artwork.
type iTunes struct {
	baseURL string
	country string
	http    *httpGetter
}

func (c *iTunes) search(ctx context.Context, term, entity string) ([]itunesResult, error) {
	q := url.Values{"term": {term}, "media": {"music"}, "entity": {entity}, "limit": {"25"}}
	if c.country != "" {
		q.Set("country", c.country)
	}
	var res struct {
		Results []itunesResult `json:"results"`
	}
	err := c.http.getJSON(ctx, c.baseURL+"/search?"+q.Encode(), &res)
	return res.Results, err
}

func (c *iTunes) findSong(ctx context.Context, m Metadata, durationSec float64) (*itunesResult, error) {
	artist := firstNonEmpty(m.Artist, m.AlbumArtist)
	if m.Title == "" || artist == "" {
		return nil, nil
	}
	results, err := c.search(ctx, artist+" "+m.Title, "song")
	if err != nil {
		return nil, err
	}
	var best *itunesResult
	bestScore := 0
	for i := range results {
		r := &results[i]
		if !titlesMatch(r.TrackName, m.Title) || !namesMatch(r.ArtistName, artist) {
			continue
		}
		s := 10
		if m.Album != "" && titlesMatch(r.CollectionName, m.Album) {
			s += 20
		}
		if durationSec > 0 && r.TrackTimeMillis > 0 && math.Abs(float64(r.TrackTimeMillis)/1000-durationSec) <= 3 {
			s += 10
		}
		if s > bestScore {
			best, bestScore = r, s
		}
	}
	return best, nil
}

func (c *iTunes) findAlbum(ctx context.Context, artist, album string) (*itunesResult, error) {
	if album == "" {
		return nil, nil
	}
	results, err := c.search(ctx, artist+" "+album, "album")
	if err != nil {
		return nil, err
	}
	for i := range results {
		r := &results[i]
		if titlesMatch(r.CollectionName, album) && (artist == "" || namesMatch(r.ArtistName, artist)) {
			return r, nil
		}
	}
	return nil, nil
}

// collectionTracks returns an iTunes album and its tracks.
func (c *iTunes) collectionTracks(ctx context.Context, id int64) (*itunesResult, []itunesResult, error) {
	q := url.Values{"id": {strconv.FormatInt(id, 10)}, "entity": {"song"}, "limit": {"200"}}
	if c.country != "" {
		q.Set("country", c.country)
	}
	var res struct {
		Results []itunesResult `json:"results"`
	}
	if err := c.http.getJSON(ctx, c.baseURL+"/lookup?"+q.Encode(), &res); err != nil {
		return nil, nil, err
	}
	var coll *itunesResult
	var tracks []itunesResult
	for i := range res.Results {
		switch r := &res.Results[i]; r.WrapperType {
		case "collection":
			coll = r
		case "track":
			tracks = append(tracks, *r)
		}
	}
	if coll == nil {
		return nil, nil, errNotFound
	}
	return coll, tracks, nil
}

func metadataFromITunes(r *itunesResult) Metadata {
	date := r.ReleaseDate
	if len(date) >= 10 {
		date = date[:10]
	}
	return Metadata{
		Title:       r.TrackName,
		Artist:      r.ArtistName,
		Album:       r.CollectionName,
		AlbumArtist: firstNonEmpty(r.CollectionArtist, r.ArtistName),
		Date:        date,
		Genre:       r.PrimaryGenreName,
		Track:       r.TrackNumber,
		TrackTotal:  r.TrackCount,
		Disc:        r.DiscNumber,
		DiscTotal:   r.DiscCount,
	}
}
