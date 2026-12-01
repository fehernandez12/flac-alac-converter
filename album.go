package main

import (
	"context"
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"
)

// AlbumTrack is one track of an album handed to ResolveAlbum.
type AlbumTrack struct {
	Meta     Metadata
	Duration float64
}

// AlbumResult is the outcome of resolving a whole album online.
type AlbumResult struct {
	Tracks   []*LookupResult // parallel to the input tracks
	Source   string          // "MusicBrainz", "iTunes", or "" if no album was identified
	Summary  string          // e.g. "Artist – Album (1997)"
	Matched  int             // tracks found on the chosen release
	Warnings []string
}

// groupAlbums partitions tracks into albums. Tracks in the same folder whose
// album titles match (ignoring decorations like "(Remastered)") belong
// together, and tracks without an album title join the folder's largest
// album. dirs and metas are parallel; the result holds indexes into them.
func groupAlbums(dirs []string, metas []*Metadata) [][]int {
	byDir := map[string][]int{}
	var dirOrder []string
	for i, d := range dirs {
		if _, ok := byDir[d]; !ok {
			dirOrder = append(dirOrder, d)
		}
		byDir[d] = append(byDir[d], i)
	}
	var groups [][]int
	for _, d := range dirOrder {
		var clusters [][]int
		var untitled []int
		for _, i := range byDir[d] {
			m := metas[i]
			if m.Album == "" {
				untitled = append(untitled, i)
				continue
			}
			placed := false
			for c := range clusters {
				rep := metas[clusters[c][0]]
				if titlesMatch(rep.Album, m.Album) &&
					(rep.AlbumArtist == "" || m.AlbumArtist == "" || namesMatch(rep.AlbumArtist, m.AlbumArtist)) {
					clusters[c] = append(clusters[c], i)
					placed = true
					break
				}
			}
			if !placed {
				clusters = append(clusters, []int{i})
			}
		}
		if len(untitled) > 0 {
			if len(clusters) == 0 {
				clusters = append(clusters, untitled)
			} else {
				largest := 0
				for c := range clusters {
					if len(clusters[c]) > len(clusters[largest]) {
						largest = c
					}
				}
				clusters[largest] = append(clusters[largest], untitled...)
				sort.Ints(clusters[largest])
			}
		}
		groups = append(groups, clusters...)
	}
	return groups
}

// mostCommon returns the most frequent non-empty value of field (compared
// ignoring case and punctuation; the first spelling seen wins) and its count.
func mostCommon(ms []*Metadata, field func(*Metadata) string) (string, int) {
	counts := map[string]int{}
	spelling := map[string]string{}
	var order []string
	for _, m := range ms {
		v := strings.TrimSpace(field(m))
		if v == "" {
			continue
		}
		k := normalize(v)
		if k == "" {
			k = v
		}
		if _, ok := counts[k]; !ok {
			order = append(order, k)
			spelling[k] = v
		}
		counts[k]++
	}
	best, n := "", 0
	for _, k := range order {
		if counts[k] > n {
			best, n = spelling[k], counts[k]
		}
	}
	return best, n
}

// albumConsensus returns the album-level tags most of the tracks agree on.
// Artist holds the most common track artist.
func albumConsensus(ms []*Metadata) Metadata {
	var c Metadata
	c.Album, _ = mostCommon(ms, func(m *Metadata) string { return m.Album })
	c.AlbumArtist, _ = mostCommon(ms, func(m *Metadata) string { return m.AlbumArtist })
	var artistCount int
	c.Artist, artistCount = mostCommon(ms, func(m *Metadata) string { return m.Artist })
	c.Date, _ = mostCommon(ms, func(m *Metadata) string { return m.Date })
	c.Genre, _ = mostCommon(ms, func(m *Metadata) string { return m.Genre })
	c.ReleaseID, _ = mostCommon(ms, func(m *Metadata) string { return m.ReleaseID })
	total, _ := mostCommon(ms, func(m *Metadata) string {
		if m.TrackTotal > 0 {
			return fmt.Sprint(m.TrackTotal)
		}
		return ""
	})
	fmt.Sscan(total, &c.TrackTotal)
	for _, m := range ms {
		c.Compilation = c.Compilation || m.Compilation
		c.DiscTotal = max(c.DiscTotal, m.DiscTotal)
	}
	if c.AlbumArtist == "" && c.Artist != "" {
		// Without album artist tags, a clear majority artist is the album
		// artist; otherwise it's a various-artists compilation.
		if artistCount*2 >= len(ms) {
			c.AlbumArtist = c.Artist
		} else {
			c.AlbumArtist, c.Compilation = "Various Artists", true
		}
	}
	return c
}

// unifyAlbum makes the album-level tags of one album's tracks identical so
// players don't split the album. Tracks without any album title are left alone.
func unifyAlbum(ms []*Metadata) {
	c := albumConsensus(ms)
	if c.Album == "" {
		return
	}
	for _, m := range ms {
		m.Album, m.AlbumArtist, m.Compilation = c.Album, c.AlbumArtist, c.Compilation
		if c.Date != "" {
			m.Date = c.Date
		}
		if m.Genre == "" {
			m.Genre = c.Genre
		}
		if c.DiscTotal > 0 {
			m.DiscTotal = c.DiscTotal
		}
		if c.ReleaseID != "" {
			m.ReleaseID = c.ReleaseID
		}
	}
}

// applyAlbumFields overwrites the album-level tags of m with those of album.
func applyAlbumFields(m *Metadata, album Metadata) {
	m.Album, m.AlbumArtist, m.Compilation, m.ReleaseID = album.Album, album.AlbumArtist, album.Compilation, album.ReleaseID
	if album.Date != "" {
		m.Date = album.Date
	}
	if album.DiscTotal > 0 {
		m.DiscTotal = album.DiscTotal
	}
	if album.Genre != "" {
		m.Genre = album.Genre
	}
}

// sampleIndexes picks up to k evenly spread indexes of tracks with a title.
func sampleIndexes(tracks []AlbumTrack, k int) []int {
	var titled []int
	for i, t := range tracks {
		if t.Meta.Title != "" {
			titled = append(titled, i)
		}
	}
	if len(titled) <= k {
		return titled
	}
	out := make([]int, k)
	for i := range out {
		out[i] = titled[i*(len(titled)-1)/(k-1)]
	}
	return out
}

// enoughCoverage reports whether a release containing matched of n tracks
// can be applied to the whole album.
func enoughCoverage(matched, n int) bool {
	return matched > 0 && matched*2 >= n
}

type trackMatch struct {
	med *mbMedium
	tr  *mbTrack
}

// scoreRelease rates how well rel describes the album made of tracks. The
// number of tracks found on it dominates, so a compilation that holds only
// some of the album's songs loses to the album itself.
func scoreRelease(rel *mbRelease, tracks []AlbumTrack, cons Metadata) (score int, matches []trackMatch, matched int) {
	switch strings.ToLower(rel.Status) {
	case "bootleg", "pseudo-release":
		return 0, nil, 0
	case "official":
		score += 20
	case "promotion":
		score -= 10
	case "withdrawn":
		score -= 20
	}
	matches = make([]trackMatch, len(tracks))
	used := map[*mbTrack]bool{}
	for i, t := range tracks {
		med, tr := rel.findTrack(t.Meta, t.Meta.RecordingID)
		if tr == nil || used[tr] {
			continue
		}
		used[tr] = true
		matches[i] = trackMatch{med, tr}
		matched++
		score += 100
		if t.Duration > 0 && tr.Length > 0 && math.Abs(float64(tr.Length)/1000-t.Duration) <= 3 {
			score += 10
		}
	}

	total, sizeMatch, totalMatch := 0, false, false
	for _, med := range rel.Media {
		if isVideoMedium(med.Format) {
			continue
		}
		total += len(med.Tracks)
		sizeMatch = sizeMatch || len(med.Tracks) == len(tracks)
		totalMatch = totalMatch || (cons.TrackTotal > 0 && len(med.Tracks) == cons.TrackTotal)
	}
	if total == len(tracks) || sizeMatch {
		score += 40
	} else {
		score -= 2 * min(abs(total-len(tracks)), 20)
	}
	if totalMatch {
		score += 15
	}
	if cons.Album != "" {
		switch {
		case normalize(rel.Title) == normalize(cons.Album):
			score += 60
		case titlesMatch(rel.Title, cons.Album):
			score += 40
		default:
			score -= 40
		}
	}
	relArtist := creditString(rel.ArtistCredit)
	if want := firstNonEmpty(cons.AlbumArtist, cons.Artist); want != "" && !namesMatch(relArtist, want) &&
		!(cons.Compilation && strings.EqualFold(relArtist, "various artists")) {
		score -= 50
	}
	secondary := rel.ReleaseGroup.SecondaryTypes
	if containsFold(secondary, "compilation") && !cons.Compilation {
		score -= 80
	}
	if containsFold(secondary, "live") && !strings.Contains(strings.ToLower(cons.Album), "live") {
		score -= 60
	}
	if containsFold(secondary, "remix") {
		score -= 30
	}
	return score, matches, matched
}

func abs(n int) int {
	if n < 0 {
		return -n
	}
	return n
}

// releaseAlbumMeta returns the album-level tags of a release.
func releaseAlbumMeta(rel *mbRelease, genre string) Metadata {
	m := Metadata{
		Album:       rel.Title,
		AlbumArtist: creditString(rel.ArtistCredit),
		Date:        firstNonEmpty(rel.Date, rel.ReleaseGroup.FirstReleaseDate),
		Genre:       genre,
		DiscTotal:   len(rel.Media),
		ReleaseID:   rel.ID,
	}
	m.Compilation = containsFold(rel.ReleaseGroup.SecondaryTypes, "compilation") ||
		strings.EqualFold(m.AlbumArtist, "various artists")
	return m
}

// candidateSet accumulates candidate IDs with a prior score.
type candidateSet[K comparable] struct {
	prior map[K]int
	order []K
	tried map[K]bool
}

func newCandidateSet[K comparable]() *candidateSet[K] {
	return &candidateSet[K]{prior: map[K]int{}, tried: map[K]bool{}}
}

func (c *candidateSet[K]) add(id K, p int) {
	if _, ok := c.prior[id]; !ok {
		c.order = append(c.order, id)
	}
	c.prior[id] += p
}

// next returns up to n untried candidates, highest prior first, marking them tried.
func (c *candidateSet[K]) next(n int) []K {
	var ids []K
	for _, id := range c.order {
		if !c.tried[id] {
			ids = append(ids, id)
		}
	}
	sort.SliceStable(ids, func(i, j int) bool { return c.prior[ids[i]] > c.prior[ids[j]] })
	ids = ids[:min(n, len(ids))]
	for _, id := range ids {
		c.tried[id] = true
	}
	return ids
}

// mbAlbum finds the MusicBrainz release that best covers all tracks.
// Candidates come from release IDs in the tags, the release chosen for the
// same album earlier, a release search by album title, and recording
// searches for a sample of the tracks; the top ones are fetched and scored.
func (l *Lookup) mbAlbum(ctx context.Context, tracks []AlbumTrack, cons Metadata, key string) (*mbRelease, []trackMatch, error) {
	cands := newCandidateSet[string]()
	var best *mbRelease
	var bestMatches []trackMatch
	bestScore, bestMatched, bestDate := math.MinInt, 0, ""
	var firstErr error
	noteErr := func(err error) {
		if err != nil && firstErr == nil && !errors.Is(err, errNotFound) && ctx.Err() == nil {
			firstErr = err
		}
	}
	// evaluate fetches up to n candidates and reports whether a release
	// covering every track has been found.
	evaluate := func(n int) bool {
		for _, id := range cands.next(n) {
			if ctx.Err() != nil {
				return true
			}
			rel, err := l.mb.release(ctx, id)
			if err != nil {
				noteErr(err)
				continue
			}
			s, ms, matched := scoreRelease(rel, tracks, cons)
			if !enoughCoverage(matched, len(tracks)) {
				continue
			}
			date := sortableDate(rel.Date)
			if s > bestScore || (s == bestScore && date < bestDate) {
				best, bestMatches, bestScore, bestMatched, bestDate = rel, ms, s, matched, date
			}
		}
		return best != nil && bestMatched == len(tracks)
	}

	for _, t := range tracks {
		if t.Meta.ReleaseID != "" {
			cands.add(t.Meta.ReleaseID, 1000)
		}
	}
	if key != "" {
		l.mu.Lock()
		if id := l.albumReleases[key]; id != "" {
			cands.add(id, 900)
		}
		l.mu.Unlock()
	}
	if evaluate(2) {
		return best, bestMatches, nil
	}

	if cons.Album != "" {
		rels, err := l.mb.searchReleases(ctx, cons.Album, firstNonEmpty(cons.AlbumArtist, cons.Artist))
		noteErr(err)
		for rank, r := range rels {
			if !titlesMatch(r.Title, cons.Album) || strings.EqualFold(r.Status, "bootleg") || strings.EqualFold(r.Status, "pseudo-release") {
				continue
			}
			p := 300 - 5*rank
			if r.TrackCount == len(tracks) || (cons.TrackTotal > 0 && r.TrackCount == cons.TrackTotal) {
				p += 50
			}
			if strings.EqualFold(r.Status, "official") {
				p += 20
			}
			if containsFold(r.ReleaseGroup.SecondaryTypes, "compilation") && !cons.Compilation {
				p -= 150
			}
			cands.add(r.ID, p)
		}
		if evaluate(3) {
			return best, bestMatches, nil
		}
	}

	// Each sampled track votes for the releases it appears on; the album's
	// own releases collect votes from every track, compilations from few.
	for _, i := range sampleIndexes(tracks, 3) {
		if ctx.Err() != nil {
			break
		}
		recs, err := l.mb.recordingCandidates(ctx, tracks[i].Meta, tracks[i].Duration)
		noteErr(err)
		seen := map[string]bool{}
		for rank, c := range recs {
			if rank >= 15 {
				break
			}
			if !seen[c.ReleaseID] {
				seen[c.ReleaseID] = true
				cands.add(c.ReleaseID, 100+c.Score)
			}
		}
	}
	evaluate(4)
	if best == nil {
		return nil, nil, firstErr
	}
	return best, bestMatches, nil
}

// itunesAlbum finds the iTunes album that best covers all tracks.
func (l *Lookup) itunesAlbum(ctx context.Context, tracks []AlbumTrack, cons Metadata) (*itunesResult, []*itunesResult, error) {
	cands := newCandidateSet[int64]()
	var firstErr error
	noteErr := func(err error) {
		if err != nil && firstErr == nil && !errors.Is(err, errNotFound) && ctx.Err() == nil {
			firstErr = err
		}
	}
	artist := firstNonEmpty(cons.AlbumArtist, cons.Artist)
	if cons.Album != "" {
		results, err := l.itunes.search(ctx, strings.TrimSpace(artist+" "+cons.Album), "album")
		noteErr(err)
		for rank, r := range results {
			if !titlesMatch(r.CollectionName, cons.Album) || (artist != "" && !cons.Compilation && !namesMatch(r.ArtistName, artist)) {
				continue
			}
			p := 300 - 5*rank
			if r.TrackCount == len(tracks) {
				p += 50
			}
			if strings.EqualFold(r.CollectionType, "compilation") && !cons.Compilation {
				p -= 150
			}
			cands.add(r.CollectionID, p)
		}
	}
	if len(cands.order) == 0 {
		for _, i := range sampleIndexes(tracks, 3) {
			m := tracks[i].Meta
			a := firstNonEmpty(m.Artist, m.AlbumArtist)
			if a == "" {
				continue
			}
			results, err := l.itunes.search(ctx, a+" "+m.Title, "song")
			noteErr(err)
			seen := map[int64]bool{}
			for _, r := range results {
				if r.CollectionID != 0 && !seen[r.CollectionID] && titlesMatch(r.TrackName, m.Title) && namesMatch(r.ArtistName, a) {
					seen[r.CollectionID] = true
					cands.add(r.CollectionID, 100)
				}
			}
		}
	}

	var best *itunesResult
	var bestMatches []*itunesResult
	bestScore := math.MinInt
	for _, id := range cands.next(3) {
		coll, its, err := l.itunes.collectionTracks(ctx, id)
		if err != nil {
			noteErr(err)
			continue
		}
		matches := make([]*itunesResult, len(tracks))
		used := map[int]bool{}
		score, matched := 0, 0
		for i, t := range tracks {
			bi, bs := -1, 0
			for j := range its {
				if used[j] || !titlesMatch(its[j].TrackName, t.Meta.Title) {
					continue
				}
				s := 1
				if normalize(its[j].TrackName) == normalize(t.Meta.Title) {
					s++
				}
				if t.Meta.Track > 0 && its[j].TrackNumber == t.Meta.Track && (t.Meta.Disc == 0 || its[j].DiscNumber == t.Meta.Disc) {
					s += 2
				}
				if s > bs {
					bi, bs = j, s
				}
			}
			if bi < 0 {
				continue
			}
			used[bi] = true
			matches[i] = &its[bi]
			matched++
			score += 100
			if t.Duration > 0 && math.Abs(float64(its[bi].TrackTimeMillis)/1000-t.Duration) <= 3 {
				score += 10
			}
		}
		if !enoughCoverage(matched, len(tracks)) {
			continue
		}
		if len(its) == len(tracks) {
			score += 40
		} else {
			score -= 2 * min(abs(len(its)-len(tracks)), 20)
		}
		if cons.Album != "" && titlesMatch(coll.CollectionName, cons.Album) {
			score += 40
		}
		if strings.EqualFold(coll.CollectionType, "compilation") && !cons.Compilation {
			score -= 80
		}
		if score > bestScore {
			best, bestMatches, bestScore = coll, matches, score
		}
	}
	if best == nil {
		return nil, nil, firstErr
	}
	return best, bestMatches, nil
}

func itunesAlbumMeta(coll *itunesResult) Metadata {
	m := metadataFromITunes(coll)
	m.Title, m.Track, m.TrackTotal, m.Disc = "", 0, 0, 0
	m.AlbumArtist = firstNonEmpty(coll.ArtistName, coll.CollectionArtist)
	m.Compilation = strings.EqualFold(coll.CollectionType, "compilation") || strings.EqualFold(m.AlbumArtist, "various artists")
	return m
}

func albumSummary(m Metadata) string {
	s := m.Album
	if m.AlbumArtist != "" {
		s = m.AlbumArtist + " – " + s
	}
	if len(m.Date) >= 4 {
		s += " (" + m.Date[:4] + ")"
	}
	return s
}

// ResolveAlbum identifies the release that all tracks of one album belong to
// and returns per-track tags. Every track gets the same album-level tags
// (album, album artist, date, compilation) and the same artwork. Tracks not
// found on the release keep their own title and number.
//
// If no release covers at least half of the tracks, each track is looked up
// on its own; when the album has a title, only track-level tags are taken
// from those lookups so the album still stays together.
func (l *Lookup) ResolveAlbum(ctx context.Context, tracks []AlbumTrack) (*AlbumResult, error) {
	ms := make([]*Metadata, len(tracks))
	for i := range tracks {
		ms[i] = &tracks[i].Meta
	}
	cons := albumConsensus(ms)
	key := albumKey(cons)
	defer l.lockAlbum(key)()

	res := &AlbumResult{Tracks: make([]*LookupResult, len(tracks))}
	for i := range res.Tracks {
		res.Tracks[i] = &LookupResult{}
	}
	notFound := func(i int, album string) {
		if t := tracks[i].Meta.Title; t != "" {
			res.Warnings = append(res.Warnings, fmt.Sprintf("%q is not on %s; applied album tags only", t, album))
		}
	}

	var album Metadata
	var rel *mbRelease
	var coll *itunesResult
	rel, matches, err := l.mbAlbum(ctx, tracks, cons, key)
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	if err != nil {
		res.Warnings = append(res.Warnings, "MusicBrainz: "+err.Error())
	}
	if rel != nil {
		genre := topGenre(rel.Genres)
		if genre == "" {
			genre = topGenre(l.mb.releaseGroupGenres(ctx, rel.ReleaseGroup.ID))
		}
		album = releaseAlbumMeta(rel, genre)
		res.Source = "MusicBrainz"
		for i, mt := range matches {
			m := album
			if mt.tr != nil {
				m = metadataFromRelease(rel, mt.med, mt.tr)
				res.Matched++
			} else {
				notFound(i, "the MusicBrainz release")
			}
			applyAlbumFields(&m, album)
			res.Tracks[i].Meta, res.Tracks[i].Source = m, "MusicBrainz"
		}
		l.rememberRelease(key, rel.ID)
	} else {
		var its []*itunesResult
		coll, its, err = l.itunesAlbum(ctx, tracks, cons)
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if err != nil {
			res.Warnings = append(res.Warnings, "iTunes: "+err.Error())
		}
		if coll != nil {
			album = itunesAlbumMeta(coll)
			res.Source = "iTunes"
			for i, it := range its {
				m := album
				if it != nil {
					m = metadataFromITunes(it)
					res.Matched++
				} else {
					notFound(i, "the iTunes album")
				}
				applyAlbumFields(&m, album)
				res.Tracks[i].Meta, res.Tracks[i].Source = m, "iTunes"
			}
		}
	}

	if res.Source != "" {
		res.Summary = albumSummary(album)
		if l.fetchArt {
			merged := cons
			merged.Merge(album)
			art := l.artwork(ctx, rel, coll, merged, &res.Warnings)
			for _, t := range res.Tracks {
				t.Art = art
			}
		}
		return res, ctx.Err()
	}

	// No release covers the album: fall back to per-track lookups.
	var art *Artwork
	if l.fetchArt && cons.Album != "" {
		art = l.artwork(ctx, nil, nil, cons, &res.Warnings)
	}
	found := false
	for i, t := range tracks {
		r := l.resolveTrack(ctx, t.Meta, t.Duration, l.fetchArt && cons.Album == "")
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		res.Warnings = append(res.Warnings, r.Warnings...)
		r.Warnings = nil
		if cons.Album != "" {
			// Keep the album's own album-level tags so it isn't split up.
			r.Meta = Metadata{Title: r.Meta.Title, Artist: r.Meta.Artist, Composer: r.Meta.Composer}
			r.Art = art
		}
		found = found || r.Source != "" || r.Art != nil
		res.Tracks[i] = r
	}
	if !found {
		return res, errNoMatch
	}
	return res, nil
}
