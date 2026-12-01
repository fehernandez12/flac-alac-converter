package main

import "testing"

func rel(id, title, status, date, primary string, secondary ...string) mbRelease {
	return mbRelease{ID: id, Title: title, Status: status, Date: date,
		ReleaseGroup: mbReleaseGroup{PrimaryType: primary, SecondaryTypes: secondary},
		Media:        []mbMedium{{Position: 1}}}
}

func TestPickRecordingPrefersOfficialOriginalRelease(t *testing.T) {
	credit := []mbArtistCredit{{Name: "Daft Punk"}}
	recs := []mbRecording{
		{ID: "video", Title: "Get Lucky", Score: 100, Video: true, ArtistCredit: credit,
			Releases: []mbRelease{rel("r-video", "Random Access Memories", "Official", "2013-01-01", "Album")}},
		{ID: "bootleg", Title: "Get Lucky", Score: 100, ArtistCredit: credit,
			Releases: []mbRelease{rel("r-boot", "Random Access Memories", "Bootleg", "", "Album")}},
		{ID: "remix", Title: "Get Lucky (Club Mix)", Score: 100, ArtistCredit: credit,
			Releases: []mbRelease{rel("r-remix", "Random Access Memories", "Official", "2013-05-17", "Album")}},
		{ID: "canonical", Title: "Get Lucky", Score: 52, ArtistCredit: credit, Releases: []mbRelease{
			rel("r-comp", "Hits 2013", "Official", "2013-07-01", "Album", "Compilation"),
			rel("r-2023", "Random Access Memories", "Official", "2023-05-12", "Album"),
			rel("r-2013-month", "Random Access Memories", "Official", "2013-05", "Album"),
			rel("r-2013", "Random Access Memories", "Official", "2013-05-17", "Album"),
		}},
	}
	m := Metadata{Title: "Get Lucky", Artist: "Daft Punk", Album: "Random Access Memories"}

	rec, release := pickRecording(recs, m, 0, true)
	if rec != "canonical" || release != "r-2013" {
		t.Fatalf("got %s/%s, want canonical/r-2013", rec, release)
	}

	// Without an album the compilation must still lose to the studio album.
	m.Album = ""
	if _, release = pickRecording(recs, m, 0, true); release != "r-2013" {
		t.Fatalf("without album got %s, want r-2013", release)
	}
}

func TestPickRecordingExactVersusLoose(t *testing.T) {
	recs := []mbRecording{{ID: "rm", Title: "Song (Remastered)", Score: 100,
		Releases: []mbRelease{rel("r1", "Album", "Official", "2010", "Album")}}}
	m := Metadata{Title: "Song"}
	if _, r := pickRecording(recs, m, 0, true); r != "" {
		t.Fatalf("exact mode must ignore decorated titles, got %s", r)
	}
	if _, r := pickRecording(recs, m, 0, false); r != "r1" {
		t.Fatalf("loose mode should accept decorated titles, got %q", r)
	}
	if _, r := pickRecording(recs, Metadata{Title: "Song", Artist: "Someone Else"}, 0, false); r != "" {
		t.Fatal("artist mismatch must be rejected")
	}
}

func TestFindTrackPrefersExactTitleAndPosition(t *testing.T) {
	r := &mbRelease{Media: []mbMedium{
		{Position: 1, Format: "DVD-Video", Tracks: []mbTrack{{Position: 1, Title: "Get Lucky"}}},
		{Position: 2, Tracks: []mbTrack{
			{Position: 8, Title: "Get Lucky"},
			{Position: 15, Title: "Get Lucky (Club Mix)"},
		}}}}
	_, tr := r.findTrack(Metadata{Title: "Get Lucky"}, "")
	if tr == nil || tr.Position != 8 {
		t.Fatalf("got %+v, want track 8", tr)
	}
	if _, tr := r.findTrack(Metadata{Title: "Unrelated"}, ""); tr != nil {
		t.Fatalf("unexpected match %+v", tr)
	}
}

func TestSortableDate(t *testing.T) {
	if !(sortableDate("2013-05-17") < sortableDate("2013-05") && sortableDate("2013-05") < sortableDate("2014") && sortableDate("2014") < sortableDate("")) {
		t.Fatal("dates must sort earliest and most precise first, unknown last")
	}
}
