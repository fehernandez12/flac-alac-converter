package main

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

// CD frames per second used by CUE sheet timestamps (mm:ss:ff).
const cueFramesPerSec = 75

// CueSheet is a parsed .cue file.
type CueSheet struct {
	Path       string
	Title      string
	Performer  string
	Songwriter string
	Genre      string
	Date       string
	Comment    string
	Disc       int
	DiscTotal  int
	Files      []string
	Tracks     []*CueTrack // audio tracks only, in sheet order
}

// CueTrack is one audio track of a cue sheet. Index times are in CD frames;
// Index00 is -1 when the track has no pregap index.
type CueTrack struct {
	Number     int
	File       int // index into CueSheet.Files of the file holding INDEX 01
	Title      string
	Performer  string
	Songwriter string
	ISRC       string
	Index00    int
	Index01    int
}

// CueSegment describes one track to extract from an image file.
type CueSegment struct {
	Sheet *CueSheet
	Track *CueTrack
	// StartFrame and EndFrame delimit the audio to extract. EndFrame is -1
	// for the last track in the file (until end of file).
	StartFrame int
	EndFrame   int
}

// decodeCueText converts cue sheet bytes to UTF-8. Sheets are commonly
// UTF-8 (with or without BOM), UTF-16 with BOM, or Windows-1252.
func decodeCueText(b []byte) string {
	switch {
	case bytes.HasPrefix(b, []byte{0xEF, 0xBB, 0xBF}):
		return string(b[3:])
	case bytes.HasPrefix(b, []byte{0xFF, 0xFE}), bytes.HasPrefix(b, []byte{0xFE, 0xFF}):
		le := b[0] == 0xFF
		b = b[2:]
		u := make([]uint16, len(b)/2)
		for i := range u {
			if le {
				u[i] = uint16(b[2*i]) | uint16(b[2*i+1])<<8
			} else {
				u[i] = uint16(b[2*i])<<8 | uint16(b[2*i+1])
			}
		}
		return string(utf16.Decode(u))
	case utf8.Valid(b):
		return string(b)
	}
	var sb strings.Builder
	for _, c := range b {
		if c >= 0x80 && c < 0xA0 && cp1252[c-0x80] != 0 {
			sb.WriteRune(cp1252[c-0x80])
		} else {
			sb.WriteRune(rune(c))
		}
	}
	return sb.String()
}

// cp1252 maps Windows-1252 bytes 0x80-0x9F; other bytes equal Latin-1.
var cp1252 = [32]rune{
	'€', 0, '‚', 'ƒ', '„', '…', '†', '‡', 'ˆ', '‰', 'Š', '‹', 'Œ', 0, 'Ž', 0,
	0, '‘', '’', '“', '”', '•', '–', '—', '˜', '™', 'š', '›', 'œ', 0, 'ž', 'Ÿ',
}

var cueTokenRe = regexp.MustCompile(`"([^"]*)"?|(\S+)`)

func cueTokens(line string) []string {
	var toks []string
	for _, m := range cueTokenRe.FindAllStringSubmatch(line, -1) {
		if strings.HasPrefix(m[0], `"`) {
			toks = append(toks, m[1])
		} else {
			toks = append(toks, m[2])
		}
	}
	return toks
}

func parseCueTime(s string) (int, error) {
	p := strings.Split(s, ":")
	if len(p) != 3 {
		return 0, fmt.Errorf("invalid time %q", s)
	}
	var v [3]int
	for i, x := range p {
		n, err := strconv.Atoi(x)
		if err != nil || n < 0 {
			return 0, fmt.Errorf("invalid time %q", s)
		}
		v[i] = n
	}
	if v[1] >= 60 || v[2] >= cueFramesPerSec {
		return 0, fmt.Errorf("invalid time %q", s)
	}
	return (v[0]*60+v[1])*cueFramesPerSec + v[2], nil
}

func parseCue(data []byte) (*CueSheet, error) {
	cs := &CueSheet{}
	var cur *CueTrack // current TRACK, nil if outside one or not AUDIO
	inTrack := false
	for n, line := range strings.Split(decodeCueText(data), "\n") {
		toks := cueTokens(strings.TrimSpace(line))
		if len(toks) == 0 {
			continue
		}
		arg := func(i int) string {
			if i < len(toks) {
				return toks[i]
			}
			return ""
		}
		fail := func(format string, a ...any) error {
			return fmt.Errorf("line %d: %s", n+1, fmt.Sprintf(format, a...))
		}
		switch strings.ToUpper(toks[0]) {
		case "FILE":
			if arg(1) == "" {
				return nil, fail("FILE without a name")
			}
			cs.Files = append(cs.Files, arg(1))
		case "TRACK":
			num, err := strconv.Atoi(arg(1))
			if err != nil {
				return nil, fail("invalid track number %q", arg(1))
			}
			inTrack, cur = true, nil
			if strings.EqualFold(arg(2), "AUDIO") {
				cur = &CueTrack{Number: num, File: -1, Index00: -1, Index01: -1}
				cs.Tracks = append(cs.Tracks, cur)
			}
		case "INDEX":
			if cur == nil {
				continue
			}
			num, err := strconv.Atoi(arg(1))
			if err != nil {
				return nil, fail("invalid index number %q", arg(1))
			}
			t, err := parseCueTime(arg(2))
			if err != nil {
				return nil, fail("%v", err)
			}
			switch num {
			case 0:
				cur.Index00 = t
			case 1:
				if len(cs.Files) == 0 {
					return nil, fail("INDEX before any FILE")
				}
				cur.Index01, cur.File = t, len(cs.Files)-1
			}
		case "TITLE", "PERFORMER", "SONGWRITER":
			field := map[string]*string{}
			if inTrack {
				if cur == nil {
					continue
				}
				field["TITLE"], field["PERFORMER"], field["SONGWRITER"] = &cur.Title, &cur.Performer, &cur.Songwriter
			} else {
				field["TITLE"], field["PERFORMER"], field["SONGWRITER"] = &cs.Title, &cs.Performer, &cs.Songwriter
			}
			*field[strings.ToUpper(toks[0])] = strings.TrimSpace(arg(1))
		case "ISRC":
			if cur != nil {
				cur.ISRC = arg(1)
			}
		case "REM":
			if inTrack {
				continue
			}
			val := strings.TrimSpace(strings.Join(toks[min(2, len(toks)):], " "))
			switch strings.ToUpper(arg(1)) {
			case "GENRE":
				cs.Genre = val
			case "DATE":
				cs.Date = val
			case "COMMENT":
				cs.Comment = val
			case "DISCNUMBER":
				cs.Disc, _ = strconv.Atoi(val)
			case "TOTALDISCS":
				cs.DiscTotal, _ = strconv.Atoi(val)
			}
		}
	}
	for _, t := range cs.Tracks {
		if t.Index01 < 0 {
			return nil, fmt.Errorf("track %02d has no INDEX 01", t.Number)
		}
	}
	return cs, nil
}

func readCue(path string) (*CueSheet, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	cs, err := parseCue(data)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	cs.Path = path
	return cs, nil
}

// cueBase returns the file name part of a FILE entry, which may be a Windows path.
func cueBase(name string) string {
	if i := strings.LastIndexAny(name, `/\`); i >= 0 {
		name = name[i+1:]
	}
	return name
}

func stem(name string) string {
	return strings.TrimSuffix(name, filepath.Ext(name))
}

// fileIndexFor returns the index of the FILE entry that refers to audioPath.
// Rippers often reference the original "Album.wav", so names are also
// matched without their extension.
func (cs *CueSheet) fileIndexFor(audioPath string) int {
	base := filepath.Base(audioPath)
	for i, f := range cs.Files {
		if strings.EqualFold(cueBase(f), base) {
			return i
		}
	}
	for i, f := range cs.Files {
		if strings.EqualFold(stem(cueBase(f)), stem(base)) {
			return i
		}
	}
	return -1
}

// Segments returns the tracks stored in file index fi. Pregaps are appended to
// the previous track ("gaps appended"), and the first track starts at the
// beginning of the file, so no audio is dropped.
func (cs *CueSheet) Segments(fi int) []CueSegment {
	var segs []CueSegment
	for _, t := range cs.Tracks {
		if t.File == fi {
			segs = append(segs, CueSegment{Sheet: cs, Track: t, StartFrame: t.Index01, EndFrame: -1})
		}
	}
	for i := range segs {
		if i == 0 {
			segs[i].StartFrame = 0
		}
		if i+1 < len(segs) {
			segs[i].EndFrame = segs[i+1].Track.Index01
		}
	}
	return segs
}

// splitSegments returns the segments to split audioPath into according to
// cs, or nil if the sheet doesn't describe audioPath as a multi-track image.
func (cs *CueSheet) splitSegments(audioPath string) []CueSegment {
	fi := cs.fileIndexFor(audioPath)
	if fi < 0 {
		return nil
	}
	segs := cs.Segments(fi)
	if len(segs) < 2 {
		return nil
	}
	for i := 1; i < len(segs); i++ {
		if segs[i].StartFrame <= segs[i-1].Track.Index01 {
			return nil
		}
	}
	return segs
}

// LookupDuration is the track length used to match online metadata. It is
// measured from INDEX 01, like the lengths in MusicBrainz's disc TOCs.
func (s CueSegment) LookupDuration(fileDuration float64) float64 {
	start := float64(s.Track.Index01) / cueFramesPerSec
	if s.EndFrame >= 0 {
		return float64(s.EndFrame)/cueFramesPerSec - start
	}
	return fileDuration - start
}

// Metadata combines the image file's tags (album-level information) with the
// track's cue sheet entries, which take precedence.
func (s CueSegment) Metadata(image Metadata) Metadata {
	m := image
	m.Title, m.Track, m.TrackTotal, m.RecordingID = "", 0, 0, ""
	cs, t := s.Sheet, s.Track
	m.Merge(Metadata{
		Title:       t.Title,
		Artist:      firstNonEmpty(t.Performer, cs.Performer),
		Album:       cs.Title,
		AlbumArtist: cs.Performer,
		Composer:    firstNonEmpty(t.Songwriter, cs.Songwriter),
		Genre:       cs.Genre,
		Date:        cs.Date,
		Track:       t.Number,
		TrackTotal:  len(cs.Tracks),
		Disc:        cs.Disc,
		DiscTotal:   cs.DiscTotal,
	})
	if m.Artist == "" {
		m.Artist = m.AlbumArtist
	}
	return m
}

var unsafeFileChars = regexp.MustCompile(`[/\\:*?"<>|\x00-\x1f]`)

// FileName returns an output file name like "03 - Title.m4a".
func (s CueSegment) FileName() string {
	title := strings.Trim(strings.TrimSpace(unsafeFileChars.ReplaceAllString(s.Track.Title, "_")), ".")
	if p := []rune(title); len(p) > 120 {
		title = strings.TrimSpace(string(p[:120]))
	}
	if title == "" {
		title = fmt.Sprintf("Track %02d", s.Track.Number)
	}
	if cs := s.Sheet; cs.Disc > 0 && (cs.DiscTotal > 1 || cs.Disc > 1) {
		return fmt.Sprintf("%d-%02d - %s.m4a", cs.Disc, s.Track.Number, title)
	}
	return fmt.Sprintf("%02d - %s.m4a", s.Track.Number, title)
}
