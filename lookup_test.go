package main

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"image/jpeg"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

type artServer struct {
	itunesSearch, itunesImage, caa atomic.Int32
	caaStatus                      int
	itunesSize                     int
}

func jpegOf(t *testing.T, side int) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := jpeg.Encode(&b, image.NewRGBA(image.Rect(0, 0, side, side)), nil); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func (s *artServer) start(t *testing.T) lookupEndpoints {
	t.Helper()
	itunesImg, caaImg := jpegOf(t, s.itunesSize), jpegOf(t, 1200)
	srv := httptest.NewServer(nil)
	mux := http.NewServeMux()
	mux.HandleFunc("/search", func(w http.ResponseWriter, r *http.Request) {
		s.itunesSearch.Add(1)
		if s.itunesSize == 0 {
			fmt.Fprint(w, `{"results":[]}`)
			return
		}
		fmt.Fprintf(w, `{"results":[{"collectionName":"Album","artistName":"Band","artworkUrl100":"%s/img/a.jpg/100x100bb.jpg"}]}`, srv.URL)
	})
	mux.HandleFunc("/img/", func(w http.ResponseWriter, r *http.Request) {
		s.itunesImage.Add(1)
		w.Write(itunesImg)
	})
	mux.HandleFunc("/release/", func(w http.ResponseWriter, r *http.Request) {
		s.caa.Add(1)
		if s.caaStatus != 0 {
			w.WriteHeader(s.caaStatus)
			return
		}
		w.Write(caaImg)
	})
	mux.HandleFunc("/release-group/", func(w http.ResponseWriter, r *http.Request) {
		s.caa.Add(1)
		http.NotFound(w, r)
	})
	srv.Config.Handler = mux
	t.Cleanup(srv.Close)
	return lookupEndpoints{CoverArt: srv.URL, ITunes: srv.URL, MinInterval: time.Millisecond, CacheDir: t.TempDir()}
}

func fetchArt(l *Lookup, relID string) (*Artwork, []string) {
	rel := &mbRelease{ID: relID, ReleaseGroup: mbReleaseGroup{ID: "rg-" + relID}}
	rel.CoverArtArchive.Front = true
	var warnings []string
	art := l.artwork(context.Background(), rel, nil, Metadata{Album: "Album", AlbumArtist: "Band"}, &warnings)
	return art, warnings
}

func TestArtworkPrefersITunesAndCaches(t *testing.T) {
	s := &artServer{itunesSize: 1600}
	ep := s.start(t)
	art, _ := fetchArt(NewLookup(LookupConfig{Endpoints: ep, FetchArt: true}), "r1")
	if art == nil || art.Source != "iTunes" || art.Width != 1600 {
		t.Fatalf("want 1600px iTunes art, got %v", describeArt(art))
	}
	if s.caa.Load() != 0 {
		t.Fatal("the Cover Art Archive must not be contacted when iTunes has hi-res art")
	}

	// A later run finds the image in the disk cache.
	before := s.itunesImage.Load()
	if art, _ := fetchArt(NewLookup(LookupConfig{Endpoints: ep, FetchArt: true}), "r1"); art == nil {
		t.Fatal("no art from cache")
	}
	if s.itunesImage.Load() != before {
		t.Fatal("cached artwork was downloaded again")
	}
}

func TestCAABlockIsRespectedAcrossRuns(t *testing.T) {
	s := &artServer{caaStatus: http.StatusForbidden}
	ep := s.start(t)
	l := NewLookup(LookupConfig{Endpoints: ep, FetchArt: true, ArtSources: []string{artCAA}})

	art, warnings := fetchArt(l, "r1")
	if art != nil || s.caa.Load() != 1 {
		t.Fatalf("want one refused request, got art=%v requests=%d", art, s.caa.Load())
	}
	if !strings.Contains(strings.Join(warnings, "\n"), "HTTP 403") {
		t.Errorf("missing warning: %v", warnings)
	}

	// No further requests in this run (not even the release-group fallback)…
	fetchArt(l, "r2")
	// …nor in the next one.
	_, warnings = fetchArt(NewLookup(LookupConfig{Endpoints: ep, FetchArt: true, ArtSources: []string{artCAA}}), "r3")
	if n := s.caa.Load(); n != 1 {
		t.Fatalf("Cover Art Archive contacted %d times after refusing, want 1", n)
	}
	if !strings.Contains(strings.Join(warnings, "\n"), "not contacted until") {
		t.Errorf("missing blocked notice: %v", warnings)
	}
}

func TestCAAUsesThumbnailUnlessFullSize(t *testing.T) {
	c := &coverArtArchive{baseURL: "https://caa"}
	if got := c.frontURL("release", "id", false); got != "https://caa/release/id/front-1200" {
		t.Errorf("thumbnail URL = %s", got)
	}
	if got := c.frontURL("release", "id", true); got != "https://caa/release/id/front" {
		t.Errorf("original URL = %s", got)
	}
}

func describeArt(a *Artwork) string {
	if a == nil {
		return "nil"
	}
	return fmt.Sprintf("%dx%d from %s", a.Width, a.Height, a.Source)
}
