package main

import (
	"reflect"
	"testing"
)

func TestGroupAlbums(t *testing.T) {
	ms := []*Metadata{
		{Album: "Abbey Road"},
		{Album: "Abbey Road (Remastered)"},
		{Album: ""}, // joins the folder's largest album
		{Album: "Let It Be"},
		{Album: "Abbey Road"}, // different folder
		{Album: ""},
		{Album: ""},
	}
	dirs := []string{"a", "a", "a", "a", "b", "c", "c"}
	got := groupAlbums(dirs, ms)
	want := [][]int{{0, 1, 2}, {3}, {4}, {5, 6}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("groupAlbums = %v, want %v", got, want)
	}
}

func TestUnifyAlbum(t *testing.T) {
	ms := []*Metadata{
		{Title: "1", Artist: "Band", Album: "Album", Date: "1997"},
		{Title: "2", Artist: "Band feat. X", Album: "Album (Remastered)", Date: "1997"},
		{Title: "3", Artist: "Band", Album: "Album", Date: "2011", Genre: "Rock"},
		{Title: "4", Artist: "Band"},
	}
	unifyAlbum(ms)
	for _, m := range ms {
		if m.Album != "Album" || m.AlbumArtist != "Band" || m.Date != "1997" || m.Genre == "" || m.Compilation {
			t.Errorf("track %s not unified: %+v", m.Title, m)
		}
	}
	if ms[1].Artist != "Band feat. X" {
		t.Error("track artists must be kept")
	}

	va := []*Metadata{{Artist: "A", Album: "Hits"}, {Artist: "B", Album: "Hits"}, {Artist: "C", Album: "Hits"}}
	unifyAlbum(va)
	for _, m := range va {
		if m.AlbumArtist != "Various Artists" || !m.Compilation {
			t.Errorf("mixed artists without album artist should become a compilation: %+v", m)
		}
	}

	loose := []*Metadata{{Title: "x", Artist: "A"}, {Title: "y", Artist: "B"}}
	unifyAlbum(loose)
	if loose[0].AlbumArtist != "" || loose[1].Album != "" {
		t.Error("tracks without any album title must be left alone")
	}
}

func testRelease(id, title, artist string, secondary []string, titles ...string) *mbRelease {
	rel := &mbRelease{ID: id, Title: title, Status: "Official", ArtistCredit: []mbArtistCredit{{Name: artist}},
		ReleaseGroup: mbReleaseGroup{PrimaryType: "Album", SecondaryTypes: secondary}}
	med := mbMedium{Position: 1, TrackCount: len(titles)}
	for i, tt := range titles {
		med.Tracks = append(med.Tracks, mbTrack{Position: i + 1, Title: tt})
	}
	rel.Media = []mbMedium{med}
	return rel
}

func TestScoreReleasePrefersAlbumOverCompilation(t *testing.T) {
	tracks := []AlbumTrack{{Meta: Metadata{Title: "Intro"}}, {Meta: Metadata{Title: "Hit"}}, {Meta: Metadata{Title: "Outro"}}}
	cons := Metadata{Album: "Real Album", Artist: "Band", AlbumArtist: "Band"}

	album := testRelease("a", "Real Album", "Band", nil, "Intro", "Hit", "Outro")
	comp := testRelease("c", "Real Album Hits", "Various Artists", []string{"Compilation"}, "Hit", "Other", "Another")

	as, _, am := scoreRelease(album, tracks, cons)
	cs, _, cm := scoreRelease(comp, tracks, cons)
	if am != 3 || cm != 1 {
		t.Fatalf("matched album=%d compilation=%d", am, cm)
	}
	if as <= cs {
		t.Fatalf("album score %d should beat compilation %d", as, cs)
	}
	if enoughCoverage(cm, len(tracks)) {
		t.Fatal("a release holding 1 of 3 tracks must not be applied to the album")
	}
}
