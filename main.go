package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
)

const version = "1.0.0"

type options struct {
	outDir        string
	force         bool
	jobs          int
	fetch         bool
	noFetch       bool
	noArt         bool
	saveCover     bool
	dryRun        bool
	quiet         bool
	itunesCountry string
	ffmpeg        string
	ffprobe       string
	showVersion   bool
	ipod          bool
	artSize       int
	noCue         bool
	artSources    string
	contact       string
}

type job struct {
	in, out string
	seg     *CueSegment // non-nil when extracting one track of a cue sheet image
}

func (j job) label() string {
	if j.seg != nil {
		return fmt.Sprintf("%s [track %02d]", j.in, j.seg.Track.Number)
	}
	return j.in
}

type app struct {
	opts   options
	conv   *Converter
	lookup *Lookup
	stdout io.Writer
	stderr io.Writer

	outMu       sync.Mutex
	coverMu     sync.Mutex
	coversSaved map[string]bool
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	os.Exit(run(ctx, os.Args[1:], os.Stdin, os.Stdout, os.Stderr, defaultEndpoints))
}

func newFlagSet(o *options, stderr io.Writer) *flag.FlagSet {
	fs := flag.NewFlagSet("flac2alac", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.StringVar(&o.outDir, "o", "", "output `directory` (default: next to each source file)")
	fs.StringVar(&o.outDir, "output", "", "same as -o")
	fs.BoolVar(&o.force, "f", false, "overwrite existing output files")
	fs.BoolVar(&o.force, "force", false, "same as -f")
	fs.IntVar(&o.jobs, "j", runtime.NumCPU(), "number of parallel conversions")
	fs.IntVar(&o.jobs, "jobs", runtime.NumCPU(), "same as -j")
	fs.BoolVar(&o.fetch, "m", false, "download metadata and hi-res album artwork online")
	fs.BoolVar(&o.fetch, "metadata", false, "same as -m")
	fs.BoolVar(&o.noFetch, "no-metadata", false, "never download metadata (skip the interactive prompt)")
	fs.BoolVar(&o.noArt, "no-art", false, "with -m: download tags only, not artwork")
	fs.BoolVar(&o.saveCover, "save-cover", false, "with -m: also save downloaded artwork as cover.jpg/png in each output folder")
	fs.BoolVar(&o.dryRun, "n", false, "dry run: show what would be done without writing files")
	fs.BoolVar(&o.dryRun, "dry-run", false, "same as -n")
	fs.BoolVar(&o.quiet, "q", false, "only print errors and the final summary")
	fs.StringVar(&o.itunesCountry, "itunes-country", "US", "iTunes Store country code used for fallback lookups")
	fs.StringVar(&o.ffmpeg, "ffmpeg", "ffmpeg", "path to the ffmpeg executable")
	fs.StringVar(&o.ffprobe, "ffprobe", "ffprobe", "path to the ffprobe executable")
	fs.BoolVar(&o.showVersion, "version", false, "print version and exit")
	fs.BoolVar(&o.ipod, "ipod", true, "iPod Classic (5th gen) compatible output: max 16-bit/48kHz stereo, baseline JPEG cover.\nUse -ipod=false to keep hi-res audio (24-bit, >48kHz) bit-exact and covers untouched")
	fs.IntVar(&o.artSize, "art-size", defaultArtSize, "with -ipod: maximum embedded cover size in `pixels` per side")
	fs.StringVar(&o.artSources, "art-sources", "itunes,caa", "with -m: artwork sources to try, in order (itunes = Apple, caa = Cover Art Archive)")
	fs.StringVar(&o.contact, "contact", os.Getenv("FLAC2ALAC_CONTACT"), "your e-mail or URL, sent in the User-Agent as MusicBrainz and the Internet Archive request (default $FLAC2ALAC_CONTACT)")
	fs.BoolVar(&o.noCue, "no-cue", false, "don't split single-file album images using their .cue sheet")
	fs.Usage = func() {
		fmt.Fprintf(stderr, `flac2alac %s - convert FLAC files to Apple Lossless (ALAC, .m4a)

Usage:
  flac2alac [options] <file.flac | directory>...

Directories are searched recursively. Existing tags and embedded artwork are
always preserved. With -m, tags and the original-resolution album artwork are
downloaded from MusicBrainz / Cover Art Archive (falling back to iTunes).
If neither -m nor -no-metadata is given and stdin is a terminal, you are asked.

A FLAC file holding a whole album is split into tracks when a .cue sheet next
to it describes it ("Album.cue", or any .cue whose FILE entry names it). You can
also pass the .cue file itself. Use -no-cue to convert images as one file.

By default output is iPod Classic (5th gen) compatible: hi-res files are
converted to 16-bit/44.1 or 48kHz stereo and covers to baseline JPEGs of at
most -art-size pixels. 16-bit/<=48kHz stereo files stay bit-exact.

Options:
`, version)
		fs.PrintDefaults()
	}
	return fs
}

// parseInterleaved allows flags to appear after positional arguments.
func parseInterleaved(fs *flag.FlagSet, args []string) ([]string, error) {
	var pos []string
	for {
		if err := fs.Parse(args); err != nil {
			return nil, err
		}
		rest := fs.Args()
		consumed := len(args) - len(rest)
		if len(rest) == 0 {
			return pos, nil
		}
		if consumed > 0 && args[consumed-1] == "--" {
			return append(pos, rest...), nil
		}
		pos = append(pos, rest[0])
		args = rest[1:]
	}
}

func run(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer, ep lookupEndpoints) int {
	var o options
	fs := newFlagSet(&o, stderr)
	paths, err := parseInterleaved(fs, args)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if o.showVersion {
		fmt.Fprintln(stdout, "flac2alac", version)
		return 0
	}
	if len(paths) == 0 {
		fs.Usage()
		return 2
	}
	if o.fetch && o.noFetch {
		fmt.Fprintln(stderr, "error: -metadata and -no-metadata are mutually exclusive")
		return 2
	}
	var artSources []string
	for _, src := range strings.Split(o.artSources, ",") {
		switch src = strings.ToLower(strings.TrimSpace(src)); src {
		case artITunes, artCAA:
			artSources = append(artSources, src)
		case "":
		default:
			fmt.Fprintf(stderr, "error: unknown artwork source %q (use itunes and/or caa)\n", src)
			return 2
		}
	}
	setContact(o.contact)
	if o.jobs < 1 {
		o.jobs = 1
	}

	conv := &Converter{IPod: o.ipod, IPodArtSize: o.artSize}
	if conv.FFmpeg, err = exec.LookPath(o.ffmpeg); err != nil {
		fmt.Fprintf(stderr, "error: ffmpeg not found (%v)\nInstall it, e.g. `brew install ffmpeg` or `apt install ffmpeg`, or pass -ffmpeg PATH.\n", err)
		return 1
	}
	if conv.FFprobe, err = exec.LookPath(o.ffprobe); err != nil {
		fmt.Fprintf(stderr, "error: ffprobe not found (%v)\nIt ships with ffmpeg; pass -ffprobe PATH if it is installed elsewhere.\n", err)
		return 1
	}

	jobs, errs, warnings := collectJobs(paths, o.outDir, !o.noCue)
	for _, w := range warnings {
		fmt.Fprintln(stderr, "warning:", w)
	}
	for _, e := range errs {
		fmt.Fprintln(stderr, "error:", e)
	}
	if len(jobs) == 0 {
		fmt.Fprintln(stderr, "error: no FLAC files found")
		return 1
	}

	fetch := o.fetch
	if !o.fetch && !o.noFetch && isTerminal(stdin) {
		fetch = askYesNo(stdin, stderr, fmt.Sprintf("Download metadata and hi-res album artwork for %d track(s) from MusicBrainz/Cover Art Archive? [y/N]: ", len(jobs)))
	}

	a := &app{opts: o, conv: conv, stdout: stdout, stderr: stderr, coversSaved: map[string]bool{}}
	if fetch {
		a.lookup = NewLookup(LookupConfig{
			Endpoints:     ep,
			FetchArt:      !o.noArt,
			ITunesCountry: o.itunesCountry,
			ArtSources:    artSources,
			// The iPod gets a <=1000px cover, so the 1200px thumbnail suffices.
			CAAFullSize: !o.ipod || o.saveCover,
		})
	}

	failed, skipped := a.runJobs(ctx, jobs)
	converted := len(jobs) - failed - skipped
	verb := "converted"
	if o.dryRun {
		verb = "would convert"
	}
	fmt.Fprintf(stdout, "\nDone: %d %s, %d skipped, %d failed.\n", converted, verb, skipped, failed)
	if len(errs) > 0 || failed > 0 || ctx.Err() != nil {
		return 1
	}
	return 0
}

func isTerminal(r io.Reader) bool {
	f, ok := r.(*os.File)
	if !ok {
		return false
	}
	st, err := f.Stat()
	return err == nil && st.Mode()&os.ModeCharDevice != 0
}

func askYesNo(stdin io.Reader, w io.Writer, prompt string) bool {
	fmt.Fprint(w, prompt)
	line, _ := bufio.NewReader(stdin).ReadString('\n')
	switch strings.ToLower(strings.TrimSpace(line)) {
	case "y", "yes":
		return true
	}
	return false
}

func isFLAC(name string) bool {
	return strings.EqualFold(filepath.Ext(name), ".flac") && !strings.HasPrefix(filepath.Base(name), "._")
}

func m4aName(name string) string {
	return strings.TrimSuffix(name, filepath.Ext(name)) + ".m4a"
}

func isCue(name string) bool {
	return strings.EqualFold(filepath.Ext(name), ".cue") && !strings.HasPrefix(filepath.Base(name), "._")
}

// collector expands the command-line paths into conversion jobs.
type collector struct {
	outDir   string
	useCue   bool
	jobs     []job
	errs     []error
	warnings []string
	seen     map[string]bool
	sheets   map[string][]*CueSheet // directory -> parsed cue sheets
}

// collectJobs expands the given files/directories into conversion jobs.
// For directories, the relative folder structure is mirrored under outDir.
// When useCue is set, FLAC images described by a cue sheet are split into
// one job per track.
func collectJobs(paths []string, outDir string, useCue bool) ([]job, []error, []string) {
	c := &collector{outDir: outDir, useCue: useCue, seen: map[string]bool{}, sheets: map[string][]*CueSheet{}}
	for _, p := range paths {
		c.addPath(p)
	}
	c.checkCollisions()
	return c.jobs, c.errs, c.warnings
}

func (c *collector) addPath(p string) {
	st, err := os.Stat(p)
	if err != nil {
		c.errs = append(c.errs, err)
		return
	}
	if !st.IsDir() {
		dir := filepath.Dir(p)
		if c.outDir != "" {
			dir = c.outDir
		}
		switch {
		case isFLAC(p):
			c.addAudio(p, dir, nil)
		case isCue(p):
			c.addCue(p, dir)
		default:
			c.errs = append(c.errs, fmt.Errorf("%s: not a .flac or .cue file", p))
		}
		return
	}
	root := p
	var found []string
	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			c.errs = append(c.errs, err)
			return nil
		}
		if d.IsDir() && path != root && strings.HasPrefix(d.Name(), ".") {
			return filepath.SkipDir
		}
		if !d.IsDir() && isFLAC(path) {
			found = append(found, path)
		}
		return nil
	})
	if err != nil {
		c.errs = append(c.errs, err)
	}
	sort.Strings(found)
	for _, f := range found {
		dir := filepath.Dir(f)
		if c.outDir != "" {
			rel, err := filepath.Rel(root, dir)
			if err != nil {
				c.errs = append(c.errs, err)
				continue
			}
			dir = filepath.Join(c.outDir, rel)
		}
		c.addAudio(f, dir, nil)
	}
}

func (c *collector) add(j job) {
	key, err := filepath.Abs(j.in)
	if err != nil {
		key = j.in
	}
	if j.seg != nil {
		key += "#" + strconv.Itoa(j.seg.Track.Number)
	}
	if !c.seen[key] {
		c.seen[key] = true
		c.jobs = append(c.jobs, j)
	}
}

// addAudio adds the jobs for a FLAC file whose outputs go to outDir.
func (c *collector) addAudio(in, outDir string, prefer *CueSheet) {
	if c.useCue {
		if segs := c.cueSegments(in, prefer); segs != nil {
			for i := range segs {
				c.add(job{in: in, out: filepath.Join(outDir, segs[i].FileName()), seg: &segs[i]})
			}
			return
		}
	}
	c.add(job{in: in, out: filepath.Join(outDir, m4aName(filepath.Base(in)))})
}

// addCue adds the FLAC files referenced by a cue sheet given on the command line.
func (c *collector) addCue(path, outDir string) {
	cs, err := readCue(path)
	if err != nil {
		c.errs = append(c.errs, err)
		return
	}
	dir := filepath.Dir(path)
	entries, _ := os.ReadDir(dir)
	added := false
	for _, f := range cs.Files {
		var audio string
		for _, e := range entries {
			if !e.IsDir() && isFLAC(e.Name()) && strings.EqualFold(e.Name(), cueBase(f)) {
				audio = e.Name()
			}
		}
		for _, e := range entries {
			if audio == "" && !e.IsDir() && isFLAC(e.Name()) && strings.EqualFold(stem(e.Name()), stem(cueBase(f))) {
				audio = e.Name()
			}
		}
		if audio == "" {
			c.errs = append(c.errs, fmt.Errorf("%s: no FLAC file found for %q", path, f))
			continue
		}
		c.addAudio(filepath.Join(dir, audio), outDir, cs)
		added = true
	}
	if !added && len(cs.Files) == 0 {
		c.errs = append(c.errs, fmt.Errorf("%s: cue sheet references no files", path))
	}
}

// sheetsIn returns the parsed cue sheets in dir (cached).
func (c *collector) sheetsIn(dir string) []*CueSheet {
	if s, ok := c.sheets[dir]; ok {
		return s
	}
	var sheets []*CueSheet
	entries, err := os.ReadDir(dir)
	if err != nil {
		c.errs = append(c.errs, err)
	}
	for _, e := range entries {
		if e.IsDir() || !isCue(e.Name()) {
			continue
		}
		cs, err := readCue(filepath.Join(dir, e.Name()))
		if err != nil {
			c.warnings = append(c.warnings, "ignoring cue sheet: "+err.Error())
			continue
		}
		sheets = append(sheets, cs)
	}
	c.sheets[dir] = sheets
	return sheets
}

// cueSegments returns the tracks to split in into, or nil if no cue sheet
// describes it as a multi-track image. A sheet named like the FLAC file
// ("Album.cue" or "Album.flac.cue") wins over other sheets in the folder.
func (c *collector) cueSegments(in string, prefer *CueSheet) []CueSegment {
	sheets := c.sheetsIn(filepath.Dir(in))
	if prefer != nil {
		sheets = append([]*CueSheet{prefer}, sheets...)
	}
	name := filepath.Base(in)
	sort.SliceStable(sheets, func(i, j int) bool {
		match := func(cs *CueSheet) bool {
			if cs == prefer {
				return true
			}
			b := stem(filepath.Base(cs.Path))
			return strings.EqualFold(b, stem(name)) || strings.EqualFold(b, name)
		}
		return match(sheets[i]) && !match(sheets[j])
	})
	for _, cs := range sheets {
		if segs := cs.splitSegments(in); segs != nil {
			return segs
		}
	}
	return nil
}

// checkCollisions drops jobs that would write to the same output file, which
// can happen when several images in one folder are split into tracks.
func (c *collector) checkCollisions() {
	first := map[string]job{}
	kept := c.jobs[:0]
	for _, j := range c.jobs {
		key := strings.ToLower(filepath.Clean(j.out))
		if prev, ok := first[key]; ok {
			c.errs = append(c.errs, fmt.Errorf("%s: output %s is already produced by %s; convert it separately with -o", j.label(), j.out, prev.label()))
			continue
		}
		first[key] = j
		kept = append(kept, j)
	}
	c.jobs = kept
}

// task is the per-job state carried between the run phases.
type task struct {
	j         job
	prefix    string
	info      *AudioInfo
	meta      Metadata
	duration  float64
	lookup    *LookupResult
	warnings  []string
	cover     *Artwork // cover to embed; nil means the track's own embedded cover, if any
	noArt     bool
	skipped   bool
	converted bool
	err       error
}

// forEach runs fn for the given indexes on up to a.opts.jobs goroutines.
func (a *app) forEach(ctx context.Context, idxs []int, fn func(int)) {
	ch := make(chan int)
	var wg sync.WaitGroup
	for w := 0; w < min(a.opts.jobs, len(idxs)); w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for i := range ch {
				fn(i)
			}
		}()
	}
	for _, i := range idxs {
		if ctx.Err() != nil {
			break
		}
		ch <- i
	}
	close(ch)
	wg.Wait()
}

func (a *app) fail(t *task, err error) {
	t.err = err
	a.logf(a.stderr, "%s ✗ %s: %v\n", t.prefix, t.j.label(), err)
}

// runJobs probes every input, groups the tracks into albums, makes each
// album's tags consistent (resolving it online if enabled) and converts.
func (a *app) runJobs(ctx context.Context, jobs []job) (failed, skipped int) {
	tasks := make([]*task, len(jobs))
	all := make([]int, len(jobs))
	for i, j := range jobs {
		tasks[i] = &task{j: j, prefix: fmt.Sprintf("[%d/%d]", i+1, len(jobs))}
		all[i] = i
	}

	a.forEach(ctx, all, func(i int) { a.prepare(ctx, tasks[i]) })

	var ready []int
	var dirs []string
	var metas []*Metadata
	for i, t := range tasks {
		if t.err == nil && !t.skipped && t.info != nil {
			ready = append(ready, i)
			dirs = append(dirs, filepath.Dir(t.j.in))
			metas = append(metas, &t.meta)
		}
	}
	var albums [][]int
	for _, g := range groupAlbums(dirs, metas) {
		album := make([]int, len(g))
		gm := make([]*Metadata, len(g))
		for k, idx := range g {
			album[k] = ready[idx]
			gm[k] = metas[idx]
		}
		unifyAlbum(gm)
		albums = append(albums, album)
	}

	if a.lookup != nil && len(albums) > 0 {
		if !a.opts.quiet {
			a.logf(a.stdout, "Looking up metadata for %d album(s)…\n", len(albums))
		}
		gi := make([]int, len(albums))
		for i := range gi {
			gi[i] = i
		}
		a.forEach(ctx, gi, func(g int) { a.resolveAlbum(ctx, tasks, albums[g]) })
	}

	a.chooseCovers(ctx, tasks, albums)
	a.forEach(ctx, ready, func(i int) { a.convert(ctx, tasks[i]) })

	for _, t := range tasks {
		switch {
		case t.skipped:
			skipped++
		case !t.converted: // failed or interrupted
			failed++
		}
	}
	noArt := 0
	for _, t := range tasks {
		if t.converted && t.noArt {
			noArt++
		}
	}
	if noArt > 0 {
		hint := ""
		if a.lookup == nil {
			hint = " Use -m to download covers, or put a cover.jpg in the album folder."
		}
		a.logf(a.stderr, "\nwarning: %d track(s) have no artwork.%s\n", noArt, hint)
	}
	return failed, skipped
}

func fileExists(p string) bool {
	_, err := os.Stat(p)
	return err == nil
}

func (a *app) logf(w io.Writer, format string, args ...any) {
	a.outMu.Lock()
	defer a.outMu.Unlock()
	fmt.Fprintf(w, format, args...)
}

func formatString(rate, bits, channels int) string {
	s := fmt.Sprintf("%gkHz", float64(rate)/1000)
	if bits > 0 {
		s = fmt.Sprintf("%d-bit/%s", bits, s)
	}
	if channels > 2 {
		s += fmt.Sprintf(" %dch", channels)
	}
	return s
}

func describeFormat(info *AudioInfo, ipod bool) string {
	s := formatString(info.SampleRate, info.BitDepth, info.Channels)
	if ipod && needsIPodConversion(info) {
		rate, bits := iPodOutputFormat(info)
		s += " → " + formatString(rate, bits, min(info.Channels, iPodMaxChannels)) + " for iPod"
	}
	return s
}

// prepare checks for an existing output, probes the input and builds its
// local metadata.
func (a *app) prepare(ctx context.Context, t *task) {
	j := t.j
	if !a.opts.force && fileExists(j.out) {
		t.skipped = true
		if !a.opts.quiet {
			a.logf(a.stdout, "%s – %s: output exists, skipping (use -f to overwrite)\n", t.prefix, j.out)
		}
		return
	}
	info, err := a.conv.Probe(ctx, j.in)
	if err != nil {
		a.fail(t, err)
		return
	}
	if info.Codec != "flac" {
		a.fail(t, fmt.Errorf("audio stream is %q, not FLAC", info.Codec))
		return
	}
	if info.BitDepth > 24 && !a.opts.ipod {
		// ffmpeg's ALAC encoder is limited to 24 bits; refusing keeps the conversion lossless.
		a.fail(t, fmt.Errorf("%d-bit audio cannot be encoded losslessly to ALAC (max 24-bit)", info.BitDepth))
		return
	}
	t.meta, t.duration = info.Tags, info.Duration
	if j.seg != nil {
		if info.Duration > 0 && float64(j.seg.StartFrame)/cueFramesPerSec >= info.Duration {
			a.fail(t, fmt.Errorf("cue sheet %s does not match this file: track %02d starts after its end", filepath.Base(j.seg.Sheet.Path), j.seg.Track.Number))
			return
		}
		t.meta = j.seg.Metadata(info.Tags)
		t.duration = j.seg.LookupDuration(info.Duration)
	} else {
		t.meta.applyFilenameFallback(j.in)
	}
	t.info = info
}

// resolveAlbum looks up one album (indexes into tasks) online.
func (a *app) resolveAlbum(ctx context.Context, tasks []*task, album []int) {
	tracks := make([]AlbumTrack, len(album))
	for k, i := range album {
		tracks[k] = AlbumTrack{Meta: tasks[i].meta, Duration: tasks[i].duration}
	}
	res, err := a.lookup.ResolveAlbum(ctx, tracks)
	if ctx.Err() != nil || res == nil {
		return
	}
	first := tasks[album[0]]
	dir := filepath.Dir(first.j.in)
	if !a.opts.quiet {
		if res.Source != "" {
			a.logf(a.stdout, "  ♫ %s: %s [%s, %d/%d tracks matched]\n", dir, res.Summary, res.Source, res.Matched, len(album))
		} else {
			a.logf(a.stdout, "  ♫ %s: album not identified, looked up %d track(s) individually\n", dir, len(album))
		}
	}
	for _, w := range res.Warnings {
		a.logf(a.stderr, "  warning: %s: %s\n", dir, w)
	}
	if err != nil {
		a.logf(a.stderr, "  warning: %s: %v\n", dir, err)
	}
	for k, i := range album {
		tasks[i].lookup = res.Tracks[k]
	}
}

// convert writes one output file.
func (a *app) convert(ctx context.Context, t *task) {
	if ctx.Err() != nil {
		return
	}
	j, info, meta := t.j, t.info, t.meta
	var notes []string
	warnings := t.warnings
	if res := t.lookup; res != nil {
		warnings = append(warnings, res.Warnings...)
		if res.Source != "" {
			meta.Merge(res.Meta)
			notes = append(notes, "tags: "+res.Source)
		}
	}
	art := t.cover
	if n := coverNote(t); n != "" {
		notes = append(notes, n)
	} else {
		t.noArt = true
		warnings = append(warnings, "no artwork: none embedded, no cover image in the folder, and none found online")
	}
	if a.opts.ipod && (art != nil || info.HasArt) {
		w, h := info.ArtWidth, info.ArtHeight
		if art != nil {
			w, h = art.Width, art.Height
		}
		if max(w, h) > a.conv.artSize() {
			notes = append(notes, fmt.Sprintf("cover resized to fit %dpx for iPod", a.conv.artSize()))
		}
	}

	if !a.opts.dryRun {
		if err := os.MkdirAll(filepath.Dir(j.out), 0o755); err != nil {
			a.fail(t, err)
			return
		}
		if err := a.conv.Convert(ctx, j.in, j.out, info, meta, art, j.seg); err != nil {
			a.fail(t, err)
			return
		}
		if a.opts.saveCover && art != nil && t.lookup != nil && art == t.lookup.Art {
			if err := a.saveCover(filepath.Dir(j.out), art); err != nil {
				warnings = append(warnings, "saving cover: "+err.Error())
			}
		}
	}

	t.converted = true
	if !a.opts.quiet {
		line := fmt.Sprintf("%s ✓ %s → %s (%s", t.prefix, j.label(), j.out, describeFormat(info, a.opts.ipod))
		if meta.Album != "" {
			line += "; album: " + meta.Album
		}
		if len(notes) > 0 {
			line += "; " + strings.Join(notes, "; ")
		}
		a.logf(a.stdout, "%s)\n", line)
	}
	for _, w := range warnings {
		a.logf(a.stderr, "%s   warning: %s: %s\n", t.prefix, filepath.Base(j.out), w)
	}
}

func (a *app) saveCover(dir string, art *Artwork) error {
	a.coverMu.Lock()
	defer a.coverMu.Unlock()
	if a.coversSaved[dir] {
		return nil
	}
	a.coversSaved[dir] = true
	path := filepath.Join(dir, "cover"+art.Ext)
	if _, err := os.Stat(path); err == nil && !a.opts.force {
		return nil
	}
	return os.WriteFile(path, art.Data, 0o644)
}
