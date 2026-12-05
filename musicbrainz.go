package main

import (
	"context"
	"fmt"
	"math"
	"net/url"
	"sort"
	"strings"
	"sync"
	"unicode"
)

type mbArtistCredit struct {
	Name       string `json:"name"`
	JoinPhrase string `json:"joinphrase"`
}

func creditString(cs []mbArtistCredit) string {
	var b strings.Builder
	for _, c := range cs {
		b.WriteString(c.Name)
		b.WriteString(c.JoinPhrase)
	}
	return strings.TrimSpace(b.String())
}

type mbGenre struct {
	Name  string `json:"name"`
	Count int    `json:"count"`
}

type mbReleaseGroup struct {
	ID               string    `json:"id"`
	PrimaryType      string    `json:"primary-type"`
	SecondaryTypes   []string  `json:"secondary-types"`
	FirstReleaseDate string    `json:"first-release-date"`
	Genres           []mbGenre `json:"genres"`
}

type mbTrack struct {
	ID           string           `json:"id"`
	Number       string           `json:"number"`
	Position     int              `json:"position"`
	Title        string           `json:"title"`
	Length       int              `json:"length"`
	ArtistCredit []mbArtistCredit `json:"artist-credit"`
	Recording    struct {
		ID    string `json:"id"`
		Title string `json:"title"`
	} `json:"recording"`
}

type mbMedium struct {
	Position   int       `json:"position"`
	Format     string    `json:"format"`
	TrackCount int       `json:"track-count"`
	Tracks     []mbTrack `json:"tracks"` // release lookups
	Track      []mbTrack `json:"track"`  // search results
}

type mbRelease struct {
	ID           string           `json:"id"`
	Title        string           `json:"title"`
	Status       string           `json:"status"`
	Date         string           `json:"date"`
	Country      string           `json:"country"`
	TrackCount   int              `json:"track-count"`
	ArtistCredit []mbArtistCredit `json:"artist-credit"`
	ReleaseGroup mbReleaseGroup   `json:"release-group"`
	Media        []mbMedium       `json:"media"`
	Genres       []mbGenre        `json:"genres"`
	// CoverArtArchive tells whether the release has artwork, so the
	// archive is only asked for covers that exist.
	CoverArtArchive struct {
		Front bool `json:"front"`
	} `json:"cover-art-archive"`
}

type mbRecording struct {
	ID           string           `json:"id"`
	Title        string           `json:"title"`
	Score        int              `json:"score"`
	Length       int              `json:"length"`
	Video        bool             `json:"video"`
	ArtistCredit []mbArtistCredit `json:"artist-credit"`
	Releases     []mbRelease      `json:"releases"`
}

// musicBrainz is a minimal client for the MusicBrainz web service (JSON, v2).
// Requests are rate limited to MusicBrainz's 1 request/second policy.
type musicBrainz struct {
	baseURL string
	http    *httpGetter

	mu       sync.Mutex
	releases map[string]*mbRelease
	rgGenres map[string][]mbGenre
}

func newMusicBrainz(baseURL string, g *httpGetter) *musicBrainz {
	return &musicBrainz{baseURL: baseURL, http: g, releases: map[string]*mbRelease{}, rgGenres: map[string][]mbGenre{}}
}

func luceneQuote(s string) string {
	s = strings.ReplaceAll(s, `\`, `\\`)
	return `"` + strings.ReplaceAll(s, `"`, `\"`) + `"`
}

// recordingCandidates searches MusicBrainz for m and returns matching
// (recording, release) pairs, best first. Searches start narrow (album + official studio
// releases) and are relaxed step by step, because unfiltered searches for
// popular songs are often dominated by bootlegs and live recordings.
func (c *musicBrainz) recordingCandidates(ctx context.Context, m Metadata, durationSec float64) ([]recCandidate, error) {
	if m.Title == "" {
		return nil, nil
	}
	base := []string{"recording:" + luceneQuote(m.Title)}
	if artist := firstNonEmpty(m.Artist, m.AlbumArtist); artist != "" {
		base = append(base, "artist:"+luceneQuote(artist))
	}
	filters := []string{"status:official", "NOT video:true"}
	if !strings.Contains(strings.ToLower(m.Title+" "+m.Album), "live") {
		filters = append(filters, "NOT secondarytype:live")
	}
	if !m.Compilation {
		filters = append(filters, "NOT secondarytype:compilation")
	}
	var queries [][]string
	if m.Album != "" {
		withAlbum := append(append([]string(nil), base...), "release:"+luceneQuote(m.Album))
		queries = append(queries, append(append([]string(nil), withAlbum...), filters...), withAlbum)
	}
	queries = append(queries, append(append([]string(nil), base...), filters...), base)

	var loose []recCandidate
	for _, parts := range queries {
		q := url.Values{"query": {strings.Join(parts, " AND ")}, "fmt": {"json"}, "limit": {"25"}}
		var res struct {
			Recordings []mbRecording `json:"recordings"`
		}
		if err := c.http.getJSON(ctx, c.baseURL+"/recording?"+q.Encode(), &res); err != nil {
			if len(loose) > 0 {
				return loose, nil
			}
			return nil, err
		}
		if cands := rankRecordings(res.Recordings, m, durationSec, true); len(cands) > 0 {
			return cands, nil
		}
		if len(loose) == 0 {
			loose = rankRecordings(res.Recordings, m, durationSec, false)
		}
	}
	return loose, nil
}

// findRecording returns the best matching recording and release IDs for m.
func (c *musicBrainz) findRecording(ctx context.Context, m Metadata, durationSec float64) (recordingID, releaseID string, err error) {
	cands, err := c.recordingCandidates(ctx, m, durationSec)
	if len(cands) == 0 {
		return "", "", err
	}
	return cands[0].RecordingID, cands[0].ReleaseID, nil
}

// searchReleases searches releases by album title and artist, official first.
func (c *musicBrainz) searchReleases(ctx context.Context, album, artist string) ([]mbRelease, error) {
	base := []string{"release:" + luceneQuote(album)}
	if artist != "" {
		base = append(base, "artist:"+luceneQuote(artist))
	}
	for _, parts := range [][]string{append(append([]string(nil), base...), "status:official"), base} {
		q := url.Values{"query": {strings.Join(parts, " AND ")}, "fmt": {"json"}, "limit": {"25"}}
		var res struct {
			Releases []mbRelease `json:"releases"`
		}
		if err := c.http.getJSON(ctx, c.baseURL+"/release?"+q.Encode(), &res); err != nil {
			return nil, err
		}
		if len(res.Releases) > 0 {
			return res.Releases, nil
		}
	}
	return nil, nil
}

func (c *musicBrainz) release(ctx context.Context, id string) (*mbRelease, error) {
	c.mu.Lock()
	r, ok := c.releases[id]
	c.mu.Unlock()
	if ok {
		return r, nil
	}
	q := url.Values{"inc": {"recordings+artist-credits+release-groups+genres"}, "fmt": {"json"}}
	// "+" must stay literal in the inc parameter.
	u := fmt.Sprintf("%s/release/%s?%s", c.baseURL, url.PathEscape(id), strings.ReplaceAll(q.Encode(), "%2B", "+"))
	r = &mbRelease{}
	if err := c.http.getJSON(ctx, u, r); err != nil {
		return nil, err
	}
	c.mu.Lock()
	c.releases[id] = r
	c.mu.Unlock()
	return r, nil
}

func (c *musicBrainz) releaseGroupGenres(ctx context.Context, id string) []mbGenre {
	if id == "" {
		return nil
	}
	c.mu.Lock()
	g, ok := c.rgGenres[id]
	c.mu.Unlock()
	if ok {
		return g
	}
	var rg mbReleaseGroup
	if err := c.http.getJSON(ctx, fmt.Sprintf("%s/release-group/%s?inc=genres&fmt=json", c.baseURL, url.PathEscape(id)), &rg); err != nil {
		return nil
	}
	c.mu.Lock()
	c.rgGenres[id] = rg.Genres
	c.mu.Unlock()
	return rg.Genres
}

// rankRecordings scores the (recording, release) pairs in search results.
// MusicBrainz's own search score is only a weak signal, so candidates are
// ranked mainly by title/duration/album agreement and by preferring official,
// original studio releases. When exactTitle is set, only recordings whose
// title equals m.Title (ignoring case/punctuation) are considered; otherwise
// decorated variants such as "Title (Remastered)" are accepted too.
// Pairs scoring below a plausibility threshold are dropped.
func rankRecordings(recs []mbRecording, m Metadata, durationSec float64, exactTitle bool) []recCandidate {
	// Candidates scoring below this are left to the iTunes fallback instead.
	const minScore = 40
	var cands []recCandidate
	artist := firstNonEmpty(m.Artist, m.AlbumArtist)
	wantLive := strings.Contains(strings.ToLower(m.Title+" "+m.Album), "live")
	for _, rec := range recs {
		exact := normalize(rec.Title) == normalize(m.Title)
		if rec.Video || exactTitle && !exact || !titlesMatch(rec.Title, m.Title) {
			continue
		}
		if artist != "" && !namesMatch(creditString(rec.ArtistCredit), artist) {
			continue
		}
		base := rec.Score / 5
		if exact {
			base += 30
		}
		if durationSec > 0 && rec.Length > 0 {
			diff := math.Abs(float64(rec.Length)/1000 - durationSec)
			switch {
			case diff <= 3:
				base += 25
			case diff <= 10:
				base += 10
			default:
				base -= 25
			}
		}
		for _, rel := range rec.Releases {
			s := base
			if m.Album != "" {
				switch {
				case normalize(rel.Title) == normalize(m.Album):
					s += 40
				case titlesMatch(rel.Title, m.Album):
					s += 25
				default:
					s -= 20
				}
			}
			switch strings.ToLower(rel.Status) {
			case "official":
				s += 15
			case "promotion":
				s -= 5
			case "withdrawn":
				s -= 20
			case "bootleg", "pseudo-release":
				continue
			}
			if strings.EqualFold(rel.ReleaseGroup.PrimaryType, "album") {
				s += 5
			}
			secondary := rel.ReleaseGroup.SecondaryTypes
			if containsFold(secondary, "compilation") && !m.Compilation {
				s -= 15
			}
			if containsFold(secondary, "live") && !wantLive {
				s -= 40
			}
			if containsFold(secondary, "remix") {
				s -= 10
			}
			if containsFold(secondary, "soundtrack") {
				s -= 5
			}
			if m.TrackTotal > 0 && rel.TrackCount == m.TrackTotal {
				s += 10
			}
			for _, med := range rel.Media {
				if med.Position == max(m.Disc, 1) {
					s += 5
					break
				}
			}
			if s >= minScore {
				cands = append(cands, recCandidate{RecordingID: rec.ID, ReleaseID: rel.ID, Score: s, date: sortableDate(rel.Date)})
			}
		}
	}
	// Prefer the earliest dated release on ties.
	sort.SliceStable(cands, func(i, j int) bool {
		if cands[i].Score != cands[j].Score {
			return cands[i].Score > cands[j].Score
		}
		return cands[i].date < cands[j].date
	})
	return cands
}

type recCandidate struct {
	RecordingID, ReleaseID string
	Score                  int
	date                   string
}

// pickRecording returns the best (recording, release) pair, or empty IDs.
func pickRecording(recs []mbRecording, m Metadata, durationSec float64, exactTitle bool) (recordingID, releaseID string) {
	if cands := rankRecordings(recs, m, durationSec, exactTitle); len(cands) > 0 {
		return cands[0].RecordingID, cands[0].ReleaseID
	}
	return "", ""
}

// sortableDate pads partial dates so that earlier and more precise dates sort
// first ("2013-05-17" < "2013-05" < "2014"); unknown dates sort last.
func sortableDate(d string) string {
	const unknown = "9999-99-99"
	if len(d) >= len(unknown) {
		return d[:len(unknown)]
	}
	return d + unknown[len(d):]
}

// findTrack locates the track for m within a release. It requires either a
// recording ID match or a title match.
func (r *mbRelease) findTrack(m Metadata, recordingID string) (*mbMedium, *mbTrack) {
	var bm *mbMedium
	var bt *mbTrack
	best := 0
	for i := range r.Media {
		med := &r.Media[i]
		if isVideoMedium(med.Format) {
			continue
		}
		for j := range med.Tracks {
			t := &med.Tracks[j]
			s := 0
			if recordingID != "" && t.Recording.ID == recordingID {
				s += 100
			}
			switch {
			case normalize(t.Title) == normalize(m.Title) || normalize(t.Recording.Title) == normalize(m.Title):
				s += 60
			case titlesMatch(t.Title, m.Title) || titlesMatch(t.Recording.Title, m.Title):
				s += 40
			}
			if s == 0 {
				continue
			}
			if m.Track > 0 && t.Position == m.Track {
				s += 10
				if m.Disc == 0 || m.Disc == med.Position {
					s += 5
				}
			}
			if s > best {
				best, bm, bt = s, med, t
			}
		}
	}
	return bm, bt
}

func metadataFromRelease(rel *mbRelease, med *mbMedium, t *mbTrack) Metadata {
	m := Metadata{
		Title:       t.Title,
		Artist:      firstNonEmpty(creditString(t.ArtistCredit), creditString(rel.ArtistCredit)),
		Album:       rel.Title,
		AlbumArtist: creditString(rel.ArtistCredit),
		Date:        firstNonEmpty(rel.Date, rel.ReleaseGroup.FirstReleaseDate),
		Genre:       topGenre(rel.Genres),
		Track:       t.Position,
		TrackTotal:  med.TrackCount,
		Disc:        med.Position,
		DiscTotal:   len(rel.Media),
		ReleaseID:   rel.ID,
		RecordingID: t.Recording.ID,
	}
	if m.TrackTotal == 0 {
		m.TrackTotal = len(med.Tracks)
	}
	m.Compilation = containsFold(rel.ReleaseGroup.SecondaryTypes, "compilation") ||
		strings.EqualFold(m.AlbumArtist, "various artists")
	return m
}

func topGenre(gs []mbGenre) string {
	if len(gs) == 0 {
		return ""
	}
	sorted := append([]mbGenre(nil), gs...)
	sort.SliceStable(sorted, func(i, j int) bool { return sorted[i].Count > sorted[j].Count })
	return titleCase(sorted[0].Name)
}

func titleCase(s string) string {
	rs := []rune(s)
	for i := range rs {
		if i == 0 || rs[i-1] == ' ' || rs[i-1] == '-' || rs[i-1] == '/' {
			rs[i] = unicode.ToUpper(rs[i])
		}
	}
	return string(rs)
}

func isVideoMedium(format string) bool {
	f := strings.ToLower(format)
	for _, v := range []string{"dvd-video", "blu-ray", "vhs", "video", "laserdisc", "umd"} {
		if strings.Contains(f, v) {
			return true
		}
	}
	return f == "dvd"
}

func containsFold(list []string, s string) bool {
	for _, v := range list {
		if strings.EqualFold(v, s) {
			return true
		}
	}
	return false
}

func firstNonEmpty(vals ...string) string {
	for _, v := range vals {
		if v != "" {
			return v
		}
	}
	return ""
}
