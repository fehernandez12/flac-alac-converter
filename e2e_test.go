package main

import (
	"bytes"
	"context"
	"crypto/md5"
	"encoding/json"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func requireFFmpeg(t *testing.T) {
	t.Helper()
	for _, bin := range []string{"ffmpeg", "ffprobe"} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skipf("%s not installed", bin)
		}
	}
}

func ffmpegRun(t *testing.T, args ...string) []byte {
	t.Helper()
	out, err := exec.Command("ffmpeg", append([]string{"-v", "error", "-y"}, args...)...).CombinedOutput()
	if err != nil {
		t.Fatalf("ffmpeg %v: %v\n%s", args, err, out)
	}
	return out
}

// makeCover writes a single-frame test image (.jpg or .png) of the given size.
func makeCover(t *testing.T, path, size string) string {
	t.Helper()
	ffmpegRun(t, "-f", "lavfi", "-i", "testsrc=s="+size, "-frames:v", "1", path)
	return path
}

// makeFLACWithCover encodes audio (ffmpeg input/filter/format args) to FLAC and
// embeds cover. Done in two steps because -frames:v also ends the audio.
func makeFLACWithCover(t *testing.T, path string, audioArgs []string, cover string, tags ...string) {
	t.Helper()
	tmp := path + ".audio.flac"
	ffmpegRun(t, append(append([]string{}, audioArgs...), "-c:a", "flac", tmp)...)
	defer os.Remove(tmp)
	args := []string{"-i", tmp, "-i", cover, "-map", "0", "-map", "1", "-c", "copy", "-disposition:v", "attached_pic"}
	for _, tag := range tags {
		args = append(args, "-metadata", tag)
	}
	ffmpegRun(t, append(args, path)...)
}

// makeFLAC creates a 24-bit/96 kHz FLAC with tags and a 64x64 embedded cover.
func makeFLAC(t *testing.T, path string) {
	t.Helper()
	makeFLACWithCover(t, path,
		[]string{"-f", "lavfi", "-i", "sine=frequency=440:duration=1:sample_rate=96000", "-sample_fmt", "s32"},
		makeCover(t, path+".cover.jpg", "64x64"),
		"TITLE=Test Song", "ARTIST=Test Artist", "ALBUM=Test Album", "TRACKNUMBER=2", "COMMENT=local comment")
}

func pcmHash(t *testing.T, path string) [16]byte {
	t.Helper()
	return md5.Sum(ffmpegRun(t, "-i", path, "-map", "0:a:0", "-f", "s32le", "-"))
}

type probed struct {
	Streams []struct {
		CodecName        string `json:"codec_name"`
		Channels         int    `json:"channels"`
		SampleRate       string `json:"sample_rate"`
		BitsPerRawSample string `json:"bits_per_raw_sample"`
		Width            int    `json:"width"`
		Height           int    `json:"height"`
	} `json:"streams"`
	Format struct {
		Tags map[string]string `json:"tags"`
	} `json:"format"`
}

func probe(t *testing.T, path string) probed {
	t.Helper()
	out, err := exec.Command("ffprobe", "-v", "error", "-print_format", "json", "-show_streams", "-show_format", path).Output()
	if err != nil {
		t.Fatalf("ffprobe %s: %v", path, err)
	}
	var p probed
	if err := json.Unmarshal(out, &p); err != nil {
		t.Fatal(err)
	}
	return p
}

func fakeServices(t *testing.T) lookupEndpoints {
	t.Helper()
	var cover bytes.Buffer
	img := image.NewRGBA(image.Rect(0, 0, 1500, 1500))
	for i := range img.Pix {
		img.Pix[i] = 0x80
	}
	img.Set(0, 0, color.White)
	if err := png.Encode(&cover, img); err != nil {
		t.Fatal(err)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/ws/2/recording", func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(r.URL.Query().Get("query"), `recording:"Test Song"`) {
			http.Error(w, "bad query", http.StatusBadRequest)
			return
		}
		fmt.Fprint(w, `{"recordings":[{"id":"rec-1","title":"Test Song","score":100,"length":1000,
			"artist-credit":[{"name":"Test Artist"}],
			"releases":[{"id":"rel-1","title":"Test Album","status":"Official","date":"1999-01-02",
				"release-group":{"id":"rg-1","primary-type":"Album"},"media":[{"position":1}]}]}]}`)
	})
	mux.HandleFunc("/ws/2/release/rel-1", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"id":"rel-1","title":"Test Album","status":"Official","date":"1999-01-02","cover-art-archive":{"front":true},
			"artist-credit":[{"name":"Test Artist"}],
			"release-group":{"id":"rg-1","primary-type":"Album"},
			"genres":[{"name":"indie rock","count":3},{"name":"pop","count":1}],
			"media":[{"position":1,"track-count":10,"tracks":[
				{"position":1,"title":"Intro","recording":{"id":"rec-0","title":"Intro"}},
				{"position":2,"title":"Test Song","artist-credit":[{"name":"Test Artist","joinphrase":" feat. "},{"name":"Guest"}],
				 "recording":{"id":"rec-1","title":"Test Song"}}]}]}`)
	})
	mux.HandleFunc("/release/rel-1/front", func(w http.ResponseWriter, r *http.Request) {
		w.Write(cover.Bytes())
	})
	mux.HandleFunc("/search", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"results":[]}`)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return lookupEndpoints{MusicBrainz: srv.URL + "/ws/2", CoverArt: srv.URL, ITunes: srv.URL, MinInterval: time.Millisecond, CacheDir: t.TempDir()}
}

func TestEndToEndWithOnlineMetadata(t *testing.T) {
	requireFFmpeg(t)
	dir := t.TempDir()
	src := filepath.Join(dir, "in", "disc", "02 Test Song.flac")
	if err := os.MkdirAll(filepath.Dir(src), 0o755); err != nil {
		t.Fatal(err)
	}
	makeFLAC(t, src)
	outDir := filepath.Join(dir, "out")

	var stdout, stderr bytes.Buffer
	code := run(context.Background(), []string{filepath.Join(dir, "in"), "-m", "-save-cover", "-ipod=false", "-o", outDir},
		strings.NewReader(""), &stdout, &stderr, fakeServices(t))
	if code != 0 {
		t.Fatalf("exit %d\nstdout:\n%s\nstderr:\n%s", code, stdout.String(), stderr.String())
	}

	out := filepath.Join(outDir, "disc", "02 Test Song.m4a")
	p := probe(t, out)
	if len(p.Streams) != 2 {
		t.Fatalf("want audio + cover streams, got %+v", p.Streams)
	}
	a, v := p.Streams[0], p.Streams[1]
	if a.CodecName != "alac" || a.SampleRate != "96000" || a.BitsPerRawSample != "24" {
		t.Errorf("unexpected audio stream %+v", a)
	}
	if v.Width != 1500 || v.Height != 1500 {
		t.Errorf("expected downloaded 1500x1500 cover, got %dx%d", v.Width, v.Height)
	}
	tags := p.Format.Tags
	for k, want := range map[string]string{
		"title": "Test Song", "artist": "Test Artist feat. Guest", "album": "Test Album",
		"album_artist": "Test Artist", "date": "1999-01-02", "genre": "Indie Rock",
		"track": "2/10", "disc": "1/1", "comment": "local comment",
	} {
		if tags[k] != want {
			t.Errorf("tag %s = %q, want %q", k, tags[k], want)
		}
	}
	if pcmHash(t, src) != pcmHash(t, out) {
		t.Error("decoded audio differs: conversion is not lossless")
	}
	if st, err := os.Stat(filepath.Join(outDir, "disc", "cover.png")); err != nil || st.Size() == 0 {
		t.Errorf("cover.png not saved: %v", err)
	}
	if st, _ := os.Stat(out); st.Mode().Perm() != 0o644 {
		t.Errorf("output mode = %v, want 0644", st.Mode().Perm())
	}
}

func TestEndToEndOfflineKeepsTagsAndSkipsExisting(t *testing.T) {
	requireFFmpeg(t)
	dir := t.TempDir()
	src := filepath.Join(dir, "song.flac")
	makeFLAC(t, src)
	noNetwork := lookupEndpoints{MusicBrainz: "http://127.0.0.1:1", CoverArt: "http://127.0.0.1:1", ITunes: "http://127.0.0.1:1"}

	var stdout, stderr bytes.Buffer
	if code := run(context.Background(), []string{src}, strings.NewReader("y\n"), &stdout, &stderr, noNetwork); code != 0 {
		t.Fatalf("exit %d: %s", code, stderr.String())
	}
	out := filepath.Join(dir, "song.m4a")
	p := probe(t, out)
	if len(p.Streams) != 2 || p.Streams[1].Width != 64 {
		t.Errorf("embedded source cover not preserved: %+v", p.Streams)
	}
	if a := p.Streams[0]; a.SampleRate != "48000" || a.BitsPerRawSample != "16" {
		t.Errorf("default (iPod) mode should output 16-bit/48kHz, got %+v", a)
	}
	if p.Format.Tags["title"] != "Test Song" || p.Format.Tags["track"] != "2" {
		t.Errorf("source tags not preserved: %v", p.Format.Tags)
	}

	stdout.Reset()
	if code := run(context.Background(), []string{src}, strings.NewReader(""), &stdout, &stderr, noNetwork); code != 0 {
		t.Fatalf("second run exit %d", code)
	}
	if !strings.Contains(stdout.String(), "1 skipped") {
		t.Errorf("existing output should be skipped without -f:\n%s", stdout.String())
	}
}

// moovBeforeMdat reports whether the moov atom precedes mdat (faststart).
func moovBeforeMdat(t *testing.T, path string) bool {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return bytes.Index(data, []byte("moov")) < bytes.Index(data, []byte("mdat"))
}

func TestIPodCompatibleOutput(t *testing.T) {
	requireFFmpeg(t)
	tests := []struct {
		name, layout, sampleFmt string
		rate                    int
		wantRate                string
		bitExact                bool
	}{
		{"cd", "stereo", "s16", 44100, "44100", true},
		{"hires-surround", "5.1", "s32", 88200, "44100", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			src := filepath.Join(dir, tt.name+".flac")
			makeFLACWithCover(t, src, []string{
				"-f", "lavfi", "-i", fmt.Sprintf("sine=frequency=440:duration=1:sample_rate=%d", tt.rate),
				"-af", "pan=" + tt.layout + "|c0=c0|c1=0.5*c0", "-sample_fmt", tt.sampleFmt,
			}, makeCover(t, filepath.Join(dir, "cover.png"), "2400x1800"))

			var stdout, stderr bytes.Buffer
			if code := run(context.Background(), []string{"-no-metadata", src}, strings.NewReader(""), &stdout, &stderr, defaultEndpoints); code != 0 {
				t.Fatalf("exit %d: %s", code, stderr.String())
			}
			out := filepath.Join(dir, tt.name+".m4a")
			p := probe(t, out)
			if len(p.Streams) != 2 {
				t.Fatalf("want audio + cover, got %+v", p.Streams)
			}
			a, v := p.Streams[0], p.Streams[1]
			if a.CodecName != "alac" || a.SampleRate != tt.wantRate || a.BitsPerRawSample != "16" || a.Channels != 2 {
				t.Errorf("audio not iPod compatible: %+v", a)
			}
			if v.CodecName != "mjpeg" || v.Width != 1000 || v.Height != 750 {
				t.Errorf("cover should be a JPEG scaled to fit 1000px, got %s %dx%d", v.CodecName, v.Width, v.Height)
			}
			if !moovBeforeMdat(t, out) {
				t.Error("moov atom should precede mdat")
			}
			if tt.bitExact && pcmHash(t, src) != pcmHash(t, out) {
				t.Error("16-bit/44.1kHz stereo source must stay bit-exact in iPod mode")
			}
		})
	}
}

func sampleCountOf(t *testing.T, path string) int {
	t.Helper()
	out, err := exec.Command("ffprobe", "-v", "error", "-select_streams", "a:0", "-show_entries", "stream=duration_ts", "-of", "csv=p=0", path).Output()
	if err != nil {
		t.Fatal(err)
	}
	var n int
	fmt.Sscan(string(out), &n)
	return n
}

func TestCueSplit(t *testing.T) {
	requireFFmpeg(t)
	const cue = "PERFORMER \"Test Artist\"\nTITLE \"Cue Album\"\nREM DATE 2001\nFILE \"Image.wav\" WAVE\n" +
		"  TRACK 01 AUDIO\n    TITLE \"One\"\n    INDEX 01 00:00:00\n" +
		"  TRACK 02 AUDIO\n    TITLE \"Two\"\n    INDEX 00 00:03:00\n    INDEX 01 00:03:37\n" +
		"  TRACK 03 AUDIO\n    TITLE \"Three\"\n    PERFORMER \"Guest\"\n    INDEX 01 00:07:01\n"
	// 10 s image; track lengths in CD frames (1/75 s).
	frames := []int{3*75 + 37, (7*75 + 1) - (3*75 + 37), 10*75 - (7*75 + 1)}
	names := []string{"01 - One.m4a", "02 - Two.m4a", "03 - Three.m4a"}

	setup := func(t *testing.T, rate int, sampleFmt string) (dir, src string) {
		dir = t.TempDir()
		src = filepath.Join(dir, "rip", "Image.flac")
		os.MkdirAll(filepath.Dir(src), 0o755)
		makeFLACWithCover(t, src, []string{
			"-f", "lavfi", "-i", fmt.Sprintf("anoisesrc=d=10:r=%d:a=0.3,aformat=channel_layouts=stereo", rate),
			"-sample_fmt", sampleFmt,
		}, makeCover(t, filepath.Join(dir, "cover.jpg"), "64x64"), "TITLE=Whole Image")
		if err := os.WriteFile(filepath.Join(dir, "rip", "Image.cue"), []byte(cue), 0o644); err != nil {
			t.Fatal(err)
		}
		return dir, src
	}
	convert := func(t *testing.T, args ...string) {
		var stdout, stderr bytes.Buffer
		if code := run(context.Background(), append([]string{"-no-metadata"}, args...), strings.NewReader(""), &stdout, &stderr, defaultEndpoints); code != 0 {
			t.Fatalf("exit %d\n%s%s", code, stdout.String(), stderr.String())
		}
	}

	t.Run("lossless tracks join bit-exactly", func(t *testing.T) {
		dir, src := setup(t, 96000, "s32")
		out := filepath.Join(dir, "out")
		convert(t, "-ipod=false", "-o", out, filepath.Join(dir, "rip"))

		var joined []byte
		for i, name := range names {
			path := filepath.Join(out, name)
			p := probe(t, path)
			if len(p.Streams) != 2 {
				t.Fatalf("%s: want audio + cover, got %+v", name, p.Streams)
			}
			if n := sampleCountOf(t, path); n != frames[i]*96000/75 {
				t.Errorf("%s: %d samples, want %d", name, n, frames[i]*96000/75)
			}
			joined = append(joined, ffmpegRun(t, "-i", path, "-map", "0:a:0", "-f", "s32le", "-")...)
		}
		if md5.Sum(joined) != pcmHash(t, src) {
			t.Error("split tracks do not join back into the original audio")
		}

		tags := probe(t, filepath.Join(out, names[2])).Format.Tags
		for k, want := range map[string]string{"title": "Three", "artist": "Guest", "album_artist": "Test Artist", "album": "Cue Album", "date": "2001", "track": "3/3"} {
			if tags[k] != want {
				t.Errorf("tag %s = %q, want %q", k, tags[k], want)
			}
		}
		if _, err := os.Stat(filepath.Join(out, "Image.m4a")); err == nil {
			t.Error("the unsplit image must not be converted as well")
		}
	})

	t.Run("hi-res split for iPod via .cue argument", func(t *testing.T) {
		dir, _ := setup(t, 96000, "s32")
		out := filepath.Join(dir, "out")
		convert(t, "-o", out, filepath.Join(dir, "rip", "Image.cue"))
		for i, name := range names {
			path := filepath.Join(out, name)
			if a := probe(t, path).Streams[0]; a.SampleRate != "48000" || a.BitsPerRawSample != "16" {
				t.Errorf("%s: not iPod compatible: %+v", name, a)
			}
			if n := sampleCountOf(t, path); n != frames[i]*48000/75 {
				t.Errorf("%s: %d samples, want %d", name, n, frames[i]*48000/75)
			}
		}
	})

	t.Run("-no-cue converts the image as one file", func(t *testing.T) {
		dir, _ := setup(t, 44100, "s16")
		convert(t, "-no-cue", filepath.Join(dir, "rip"))
		if _, err := os.Stat(filepath.Join(dir, "rip", "Image.m4a")); err != nil {
			t.Error(err)
		}
		if _, err := os.Stat(filepath.Join(dir, "rip", names[0])); err == nil {
			t.Error("tracks must not be split with -no-cue")
		}
	})
}

// TestAlbumConsistencyAvoidsCompilations reproduces a folder where one track's
// best individual match is a compilation: every track must still get the
// album's tags.
func TestAlbumConsistencyAvoidsCompilations(t *testing.T) {
	requireFFmpeg(t)
	const albumJSON = `{"id":"rel-album","title":"Real Album","status":"Official","date":"1999-05-01","cover-art-archive":{"front":true},
		"artist-credit":[{"name":"Band"}],"release-group":{"id":"rg-a","primary-type":"Album"},
		"genres":[{"name":"rock","count":5}],
		"media":[{"position":1,"track-count":3,"tracks":[
			{"position":1,"title":"Intro","recording":{"id":"r1","title":"Intro"}},
			{"position":2,"title":"Hit","recording":{"id":"r2","title":"Hit"}},
			{"position":3,"title":"Outro","recording":{"id":"r3","title":"Outro"}}]}]}`
	const compJSON = `{"id":"rel-comp","title":"Greatest Hits of 1999","status":"Official","date":"2001-01-01",
		"artist-credit":[{"name":"Various Artists"}],"release-group":{"id":"rg-c","primary-type":"Album","secondary-types":["Compilation"]},
		"media":[{"position":1,"track-count":20,"tracks":[
			{"position":7,"title":"Hit","recording":{"id":"r2","title":"Hit"}}]}]}`
	rec := func(id, title, relID, relTitle string, secondary string) string {
		return fmt.Sprintf(`{"id":%q,"title":%q,"score":100,"artist-credit":[{"name":"Band"}],"releases":[{"id":%q,"title":%q,"status":"Official",
			"release-group":{"primary-type":"Album","secondary-types":[%s]},"media":[{"position":1}]}]}`, id, title, relID, relTitle, secondary)
	}

	var cover bytes.Buffer
	png.Encode(&cover, image.NewRGBA(image.Rect(0, 0, 1600, 1600)))
	mux := http.NewServeMux()
	mux.HandleFunc("/ws/2/release", func(w http.ResponseWriter, r *http.Request) {
		// Release search: the compilation is (unhelpfully) ranked first.
		fmt.Fprint(w, `{"releases":[`+compJSON+`,`+albumJSON+`]}`)
	})
	mux.HandleFunc("/ws/2/release/rel-album", func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, albumJSON) })
	mux.HandleFunc("/ws/2/release/rel-comp", func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, compJSON) })
	mux.HandleFunc("/ws/2/recording", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query().Get("query")
		switch {
		case strings.Contains(q, `"Hit"`): // only found on the compilation
			fmt.Fprint(w, `{"recordings":[`+rec("r2", "Hit", "rel-comp", "Greatest Hits of 1999", `"Compilation"`)+`]}`)
		case strings.Contains(q, `"Intro"`):
			fmt.Fprint(w, `{"recordings":[`+rec("r1", "Intro", "rel-album", "Real Album", "")+`]}`)
		default:
			fmt.Fprint(w, `{"recordings":[`+rec("r3", "Outro", "rel-album", "Real Album", "")+`]}`)
		}
	})
	mux.HandleFunc("/release/", func(w http.ResponseWriter, r *http.Request) { w.Write(cover.Bytes()) })
	mux.HandleFunc("/search", func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, `{"results":[]}`) })
	srv := httptest.NewServer(mux)
	defer srv.Close()
	ep := lookupEndpoints{MusicBrainz: srv.URL + "/ws/2", CoverArt: srv.URL, ITunes: srv.URL, MinInterval: time.Millisecond, CacheDir: t.TempDir()}

	dir := t.TempDir()
	src := filepath.Join(dir, "album")
	os.MkdirAll(src, 0o755)
	files := map[string][]string{
		"01.flac": {"TITLE=Intro", "ARTIST=Band", "ALBUM=Real Album"},
		"02.flac": {"TITLE=Hit", "ARTIST=Band"}, // no album tag
		"03.flac": {"TITLE=Outro", "ARTIST=Band", "ALBUM=Real Album (Remaster)"},
		"04.flac": {"TITLE=Bonus Demo", "ARTIST=Band", "ALBUM=Real Album"},
	}
	for name, tags := range files {
		makeFLACWithCover(t, filepath.Join(src, name),
			[]string{"-f", "lavfi", "-i", "sine=duration=1:sample_rate=44100", "-sample_fmt", "s16"},
			makeCover(t, filepath.Join(dir, name+".jpg"), "32x32"), tags...)
	}

	out := filepath.Join(dir, "out")
	var stdout, stderr bytes.Buffer
	if code := run(context.Background(), []string{"-m", "-o", out, src}, strings.NewReader(""), &stdout, &stderr, ep); code != 0 {
		t.Fatalf("exit %d\n%s%s", code, stdout.String(), stderr.String())
	}
	want := map[string]string{"01.m4a": "1/3", "02.m4a": "2/3", "03.m4a": "3/3", "04.m4a": ""}
	for name, track := range want {
		p := probe(t, filepath.Join(out, name))
		tags := p.Format.Tags
		if tags["album"] != "Real Album" || tags["album_artist"] != "Band" || tags["date"] != "1999-05-01" || tags["genre"] != "Rock" {
			t.Errorf("%s: album tags not consistent: %v", name, tags)
		}
		if tags["track"] != track {
			t.Errorf("%s: track = %q, want %q", name, tags["track"], track)
		}
		if len(p.Streams) != 2 || p.Streams[1].Width != 1000 {
			t.Errorf("%s: expected the album's cover (resized for iPod), got %+v", name, p.Streams)
		}
	}
	if !strings.Contains(stdout.String(), "Band – Real Album (1999) [MusicBrainz, 3/4 tracks matched]") {
		t.Errorf("missing album summary:\n%s", stdout.String())
	}
	if !strings.Contains(stderr.String(), `"Bonus Demo" is not on the MusicBrainz release`) {
		t.Errorf("missing warning for the unmatched track:\n%s", stderr.String())
	}
}

func TestEveryTrackGetsArtwork(t *testing.T) {
	requireFFmpeg(t)
	dir := t.TempDir()
	audio := []string{"-f", "lavfi", "-i", "sine=duration=1:sample_rate=44100", "-sample_fmt", "s16"}
	plain := func(path string, tags ...string) {
		args := append([]string{}, audio...)
		for _, tag := range tags {
			args = append(args, "-metadata", tag)
		}
		ffmpegRun(t, append(append(args, "-c:a", "flac"), path)...)
	}
	mkdir := func(name string) string {
		d := filepath.Join(dir, "in", name)
		os.MkdirAll(d, 0o755)
		return d
	}

	// Album A: one BMP cover (dropped before), one small JPEG, one without art.
	a := mkdir("A")
	makeFLACWithCover(t, filepath.Join(a, "1.flac"), audio, makeCover(t, filepath.Join(dir, "a.bmp"), "600x600"), "ALBUM=A", "TITLE=1")
	makeFLACWithCover(t, filepath.Join(a, "2.flac"), audio, makeCover(t, filepath.Join(dir, "a.jpg"), "300x300"), "ALBUM=A", "TITLE=2")
	plain(filepath.Join(a, "3.flac"), "ALBUM=A", "TITLE=3")

	// Album B: no embedded art, only a folder.jpg next to the files.
	b := mkdir("B")
	plain(filepath.Join(b, "1.flac"), "ALBUM=B", "TITLE=1")
	plain(filepath.Join(b, "2.flac"), "ALBUM=B", "TITLE=2")
	makeCover(t, filepath.Join(b, "Folder.jpg"), "800x800")

	// C: the front cover must win over a larger back cover.
	c := mkdir("C")
	tmp := filepath.Join(dir, "c-audio.flac")
	plain(tmp)
	ffmpegRun(t, "-i", tmp, "-i", makeCover(t, filepath.Join(dir, "back.png"), "900x900"),
		"-i", makeCover(t, filepath.Join(dir, "front.png"), "400x400"),
		"-map", "0", "-map", "1", "-map", "2", "-c", "copy",
		"-disposition:v", "attached_pic", "-metadata:s:v:0", "comment=Cover (back)", "-metadata:s:v:1", "comment=Cover (front)",
		"-metadata", "ALBUM=C", filepath.Join(c, "1.flac"))

	// D: a loose track with no artwork anywhere.
	plain(filepath.Join(mkdir("D"), "1.flac"), "TITLE=Lonely")

	out := filepath.Join(dir, "out")
	var stdout, stderr bytes.Buffer
	if code := run(context.Background(), []string{"-no-metadata", "-o", out, filepath.Join(dir, "in")}, strings.NewReader(""), &stdout, &stderr, defaultEndpoints); code != 0 {
		t.Fatalf("exit %d\n%s%s", code, stdout.String(), stderr.String())
	}
	for path, side := range map[string]int{"A/1.m4a": 600, "A/2.m4a": 600, "A/3.m4a": 600, "B/1.m4a": 800, "B/2.m4a": 800, "C/1.m4a": 400} {
		p := probe(t, filepath.Join(out, path))
		if len(p.Streams) != 2 || p.Streams[1].CodecName != "mjpeg" || p.Streams[1].Width != side {
			t.Errorf("%s: want a %dpx JPEG cover, got %+v", path, side, p.Streams)
		}
	}
	if p := probe(t, filepath.Join(out, "D/1.m4a")); len(p.Streams) != 1 {
		t.Errorf("D/1.m4a: unexpected streams %+v", p.Streams)
	}
	if !strings.Contains(stderr.String(), "1 track(s) have no artwork") {
		t.Errorf("missing no-artwork summary:\n%s", stderr.String())
	}
}
