package main

import (
	"reflect"
	"testing"
)

func TestMetadataFromTags(t *testing.T) {
	m := metadataFromTags(map[string]string{
		"TITLE":               "Song",
		"album_artist":        "Band",
		"track":               "3",
		"TRACKTOTAL":          "12",
		"disc":                "1/2",
		"MUSICBRAINZ_ALBUMID": "rel-id",
		"COMPILATION":         "1",
	})
	want := Metadata{Title: "Song", AlbumArtist: "Band", Track: 3, TrackTotal: 12, Disc: 1, DiscTotal: 2, ReleaseID: "rel-id", Compilation: true}
	if !reflect.DeepEqual(m, want) {
		t.Fatalf("got %+v, want %+v", m, want)
	}
}

func TestApplyFilenameFallback(t *testing.T) {
	tests := []struct {
		path          string
		title, artist string
		track         int
	}{
		{"/x/03 - Radiohead - Paranoid Android.flac", "Paranoid Android", "Radiohead", 3},
		{"/x/07. Song Name.flac", "Song Name", "", 7},
		{"/x/Artist - Title.flac", "Title", "Artist", 0},
		{"/x/1999.flac", "1999", "", 0},
	}
	for _, tt := range tests {
		var m Metadata
		m.applyFilenameFallback(tt.path)
		if m.Title != tt.title || m.Artist != tt.artist || m.Track != tt.track {
			t.Errorf("%s: got title=%q artist=%q track=%d", tt.path, m.Title, m.Artist, m.Track)
		}
	}

	m := Metadata{Title: "Tagged"}
	m.applyFilenameFallback("/x/01 - Other - Name.flac")
	if m.Title != "Tagged" || m.Artist != "" {
		t.Errorf("fallback must not override existing title: %+v", m)
	}
}

func TestMergeKeepsLocalFieldsMissingOnline(t *testing.T) {
	m := Metadata{Title: "local", Comment: "keep", Track: 1}
	m.Merge(Metadata{Title: "online", Track: 2, TrackTotal: 10})
	if m.Title != "online" || m.Comment != "keep" || m.Track != 2 || m.TrackTotal != 10 {
		t.Fatalf("unexpected merge result %+v", m)
	}
}

func TestTitlesMatch(t *testing.T) {
	if !titlesMatch("Don’t Stop", "don't stop!") {
		t.Error("punctuation/case should be ignored")
	}
	if !titlesMatch("Song (Remastered 2011)", "Song") || !titlesMatch("Song - 2009 Remaster", "Song") {
		t.Error("decorations should be ignored")
	}
	if titlesMatch("Song", "Another Song") {
		t.Error("different titles must not match")
	}
}

func TestHiResITunesArtworkURLs(t *testing.T) {
	got := hiResITunesArtworkURLs("https://is1.mzstatic.com/image/thumb/a/b.jpg/100x100bb.jpg")
	if got[0] != "https://is1.mzstatic.com/image/thumb/a/b.jpg/10000x10000-999.jpg" || len(got) != 3 {
		t.Fatalf("unexpected candidates %v", got)
	}
}
