package main

import (
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"unicode"
)

// Metadata is the set of tags written to the output file.
type Metadata struct {
	Title       string
	Artist      string
	Album       string
	AlbumArtist string
	Date        string
	Genre       string
	Composer    string
	Comment     string
	Copyright   string
	Track       int
	TrackTotal  int
	Disc        int
	DiscTotal   int
	Compilation bool

	// MusicBrainz identifiers, used for lookups only.
	ReleaseID   string
	RecordingID string
}

func firstTag(tags map[string]string, keys ...string) string {
	for _, k := range keys {
		if v := strings.TrimSpace(tags[k]); v != "" {
			return v
		}
	}
	return ""
}

// parseNumberPair parses values such as "3", "3/12" or " 03 / 12 ".
func parseNumberPair(s string) (int, int) {
	a, b, _ := strings.Cut(strings.TrimSpace(s), "/")
	n, _ := strconv.Atoi(strings.TrimSpace(a))
	t, _ := strconv.Atoi(strings.TrimSpace(b))
	return n, t
}

// metadataFromTags builds Metadata from FLAC/Vorbis comments as reported by ffprobe.
// Keys are matched case-insensitively and both raw Vorbis names and ffmpeg's
// normalized names are accepted.
func metadataFromTags(raw map[string]string) Metadata {
	tags := make(map[string]string, len(raw))
	for k, v := range raw {
		tags[strings.ToLower(k)] = v
	}
	m := Metadata{
		Title:       firstTag(tags, "title"),
		Artist:      firstTag(tags, "artist"),
		Album:       firstTag(tags, "album"),
		AlbumArtist: firstTag(tags, "album_artist", "albumartist", "album artist"),
		Date:        firstTag(tags, "date", "year", "originaldate"),
		Genre:       firstTag(tags, "genre"),
		Composer:    firstTag(tags, "composer"),
		Comment:     firstTag(tags, "comment", "description"),
		Copyright:   firstTag(tags, "copyright"),
		ReleaseID:   firstTag(tags, "musicbrainz_albumid", "musicbrainz album id"),
		RecordingID: firstTag(tags, "musicbrainz_trackid", "musicbrainz track id"),
	}
	m.Track, m.TrackTotal = parseNumberPair(firstTag(tags, "track", "tracknumber"))
	m.Disc, m.DiscTotal = parseNumberPair(firstTag(tags, "disc", "discnumber"))
	if t, _ := strconv.Atoi(firstTag(tags, "tracktotal", "totaltracks")); t > 0 {
		m.TrackTotal = t
	}
	if t, _ := strconv.Atoi(firstTag(tags, "disctotal", "totaldiscs")); t > 0 {
		m.DiscTotal = t
	}
	c := strings.ToLower(firstTag(tags, "compilation"))
	m.Compilation = c == "1" || c == "true"
	return m
}

var leadingTrackRe = regexp.MustCompile(`^(\d{1,3})(?:\s*[-._)]\s*|\s+)(.+)$`)

// applyFilenameFallback fills in title (and possibly artist/track) from file
// names like "03 - Artist - Title.flac" when the file has no title tag.
func (m *Metadata) applyFilenameFallback(path string) {
	if m.Title != "" {
		return
	}
	name := strings.TrimSuffix(filepath.Base(path), filepath.Ext(path))
	if mm := leadingTrackRe.FindStringSubmatch(name); mm != nil {
		if m.Track == 0 {
			m.Track, _ = strconv.Atoi(mm[1])
		}
		name = mm[2]
	}
	if artist, title, ok := strings.Cut(name, " - "); ok && m.Artist == "" {
		m.Artist = strings.TrimSpace(artist)
		name = title
	}
	m.Title = strings.TrimSpace(name)
}

// Merge overwrites fields of m with the non-empty fields of o.
func (m *Metadata) Merge(o Metadata) {
	str := func(dst *string, v string) {
		if v != "" {
			*dst = v
		}
	}
	num := func(dst *int, v int) {
		if v > 0 {
			*dst = v
		}
	}
	str(&m.Title, o.Title)
	str(&m.Artist, o.Artist)
	str(&m.Album, o.Album)
	str(&m.AlbumArtist, o.AlbumArtist)
	str(&m.Date, o.Date)
	str(&m.Genre, o.Genre)
	str(&m.Composer, o.Composer)
	str(&m.Comment, o.Comment)
	str(&m.Copyright, o.Copyright)
	str(&m.ReleaseID, o.ReleaseID)
	str(&m.RecordingID, o.RecordingID)
	num(&m.Track, o.Track)
	num(&m.TrackTotal, o.TrackTotal)
	num(&m.Disc, o.Disc)
	num(&m.DiscTotal, o.DiscTotal)
	if o.Compilation {
		m.Compilation = true
	}
}

// ffmpegArgs returns "-metadata key=value" pairs understood by ffmpeg's MP4/iPod muxer.
func (m Metadata) ffmpegArgs() []string {
	var args []string
	add := func(k, v string) {
		if v != "" {
			args = append(args, "-metadata", k+"="+v)
		}
	}
	pair := func(n, t int) string {
		if n <= 0 {
			return ""
		}
		if t > 0 {
			return strconv.Itoa(n) + "/" + strconv.Itoa(t)
		}
		return strconv.Itoa(n)
	}
	add("title", m.Title)
	add("artist", m.Artist)
	add("album", m.Album)
	add("album_artist", m.AlbumArtist)
	add("date", m.Date)
	add("genre", m.Genre)
	add("composer", m.Composer)
	add("comment", m.Comment)
	add("copyright", m.Copyright)
	add("track", pair(m.Track, m.TrackTotal))
	add("disc", pair(m.Disc, m.DiscTotal))
	if m.Compilation {
		add("compilation", "1")
	}
	return args
}

// normalize lowercases s and keeps only letters and digits, for fuzzy comparisons.
func normalize(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

var decorationRe = regexp.MustCompile(`(?i)\s*(\([^)]*\)|\[[^\]]*\]|\s-\s.*(remaster|version|edit|mix|live|mono|stereo).*)`)

// titlesMatch compares two titles ignoring case, punctuation and decorations
// such as "(Remastered 2011)" or " - Single Version".
func titlesMatch(a, b string) bool {
	na, nb := normalize(a), normalize(b)
	if na == "" || nb == "" {
		return false
	}
	if na == nb {
		return true
	}
	la, lb := normalize(decorationRe.ReplaceAllString(a, "")), normalize(decorationRe.ReplaceAllString(b, ""))
	return la != "" && la == lb
}

// namesMatch is a lenient artist comparison: equal or one contains the other.
func namesMatch(a, b string) bool {
	na, nb := normalize(a), normalize(b)
	if na == "" || nb == "" {
		return false
	}
	return na == nb || strings.Contains(na, nb) || strings.Contains(nb, na)
}
