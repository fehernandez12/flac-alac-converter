package main

import (
	"reflect"
	"testing"
)

const sampleCue = "\xEF\xBB\xBFREM GENRE \"Art Pop\"\r\n" +
	"REM DATE 1997\r\n" +
	"REM DISCNUMBER 2\r\n" +
	"REM TOTALDISCS 2\r\n" +
	"PERFORMER \"Björk\"\r\n" +
	"TITLE \"Homogenic\"\r\n" +
	"FILE \"C:\\rips\\Album.wav\" WAVE\r\n" +
	"  TRACK 01 AUDIO\r\n" +
	"    TITLE \"Hunter\"\r\n" +
	"    INDEX 01 00:00:32\r\n" +
	"  TRACK 02 AUDIO\r\n" +
	"    TITLE \"Jóga\"\r\n" +
	"    PERFORMER \"Björk & Guest\"\r\n" +
	"    SONGWRITER \"Someone\"\r\n" +
	"    INDEX 00 04:10:00\r\n" +
	"    INDEX 01 04:12:15\r\n" +
	"  TRACK 03 MODE1/2352\r\n" +
	"    TITLE \"Data\"\r\n" +
	"    INDEX 01 08:00:00\r\n" +
	"  TRACK 04 AUDIO\r\n" +
	"    TITLE \"Unravel\"\r\n" +
	"    INDEX 01 09:00:00\r\n"

func TestParseCueAndSegments(t *testing.T) {
	cs, err := parseCue([]byte(sampleCue))
	if err != nil {
		t.Fatal(err)
	}
	if cs.Title != "Homogenic" || cs.Performer != "Björk" || cs.Genre != "Art Pop" || cs.Date != "1997" || cs.Disc != 2 || cs.DiscTotal != 2 {
		t.Fatalf("unexpected sheet fields %+v", cs)
	}
	if len(cs.Tracks) != 3 {
		t.Fatalf("data track must be skipped, got %d tracks", len(cs.Tracks))
	}

	// The sheet names "Album.wav", but the FLAC with the same stem matches.
	segs := cs.splitSegments("/music/Album.flac")
	type span struct{ n, start, end int }
	var got []span
	for _, s := range segs {
		got = append(got, span{s.Track.Number, s.StartFrame, s.EndFrame})
	}
	// Gaps appended: track 1 starts at 0, each track ends at the next INDEX 01.
	want := []span{{1, 0, (4*60+12)*75 + 15}, {2, (4*60+12)*75 + 15, 9 * 60 * 75}, {4, 9 * 60 * 75, -1}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("segments = %v, want %v", got, want)
	}
	if segs := cs.splitSegments("/music/Other.flac"); segs != nil {
		t.Fatal("unrelated file must not match")
	}

	m := segs[1].Metadata(Metadata{Title: "Whole Album", Album: "Old", Comment: "rip log", Track: 9})
	if m.Title != "Jóga" || m.Artist != "Björk & Guest" || m.AlbumArtist != "Björk" || m.Album != "Homogenic" ||
		m.Composer != "Someone" || m.Track != 2 || m.TrackTotal != 3 || m.Disc != 2 || m.Comment != "rip log" {
		t.Fatalf("unexpected track metadata %+v", m)
	}
	if got := segs[0].FileName(); got != "2-01 - Hunter.m4a" {
		t.Fatalf("FileName = %q", got)
	}
}

func TestCueEncodings(t *testing.T) {
	cp1252 := []byte("TITLE \"Caf\xe9 \x93Live\x94\"\nFILE \"a.flac\" WAVE\nTRACK 01 AUDIO\nINDEX 01 00:00:00\n")
	cs, err := parseCue(cp1252)
	if err != nil || cs.Title != "Café “Live”" {
		t.Fatalf("Windows-1252: got %q, %v", cs.Title, err)
	}

	utf16le := []byte{0xFF, 0xFE}
	for _, r := range "TITLE \"Ñu\"\n" {
		utf16le = append(utf16le, byte(r), byte(r>>8))
	}
	if cs, err := parseCue(utf16le); err != nil || cs.Title != "Ñu" {
		t.Fatalf("UTF-16: got %+v, %v", cs, err)
	}
}

func TestCueTrackBelongsToFileOfIndex01(t *testing.T) {
	// One file per track (not an image): track 2's pregap sits in a.flac,
	// but its INDEX 01 is in b.flac.
	cs, err := parseCue([]byte(`FILE "a.flac" WAVE
  TRACK 01 AUDIO
    INDEX 01 00:00:00
  TRACK 02 AUDIO
    INDEX 00 03:00:00
FILE "b.flac" WAVE
    INDEX 01 00:00:00
`))
	if err != nil {
		t.Fatal(err)
	}
	if cs.Tracks[1].File != 1 {
		t.Fatalf("track 2 should belong to b.flac, got file %d", cs.Tracks[1].File)
	}
	if cs.splitSegments("/x/a.flac") != nil || cs.splitSegments("/x/b.flac") != nil {
		t.Fatal("single-track files must not be split")
	}
}

func TestCueRejectsBadInput(t *testing.T) {
	for _, in := range []string{
		"FILE \"a.flac\" WAVE\nTRACK 01 AUDIO\nINDEX 01 00:61:00\n",
		"FILE \"a.flac\" WAVE\nTRACK 01 AUDIO\nTITLE \"x\"\n",
		"TRACK 01 AUDIO\nINDEX 01 00:00:00\n",
	} {
		if _, err := parseCue([]byte(in)); err == nil {
			t.Errorf("expected error for %q", in)
		}
	}
}

func TestCueFileNameSanitized(t *testing.T) {
	s := CueSegment{Sheet: &CueSheet{}, Track: &CueTrack{Number: 7, Title: `AC/DC: "Live"?`}}
	if got := s.FileName(); got != "07 - AC_DC_ _Live__.m4a" {
		t.Fatalf("FileName = %q", got)
	}
	s.Track.Title = ""
	if got := s.FileName(); got != "07 - Track 07.m4a" {
		t.Fatalf("FileName = %q", got)
	}
}
