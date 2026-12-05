# flac2alac

A command-line tool that converts FLAC files to Apple Lossless (ALAC) `.m4a` files that play on an iPod Classic (5th generation), and can optionally download track metadata and high-resolution album artwork.

## Features

- **iPod Classic (5th gen) compatible by default.** The iPod 5G can only play ALAC up to 16-bit, 48 kHz and stereo, and it can skip tracks that embed very large, PNG or progressive JPEG covers. So by default:
  - Files at 16-bit, 48 kHz or lower and stereo or mono are converted **losslessly** (the audio is bit-identical).
  - Hi-res files are converted to 16-bit with dither, and rates above 48 kHz are resampled to 44.1 kHz (88.2/176.4 kHz sources) or 48 kHz (96/192 kHz sources). Surround files are downmixed to stereo.
  - The embedded cover is re-encoded as a baseline JPEG no larger than 1000 px per side (`-art-size` changes this).
  - The `moov` atom is placed at the start of the file.
- **Fully lossless mode** (`-ipod=false`). Sample rate and bit depth are kept up to 24-bit (for example 24/96) and covers are copied as-is. FLAC files above 24 bits are refused in this mode because ALAC can't store them without losing data. These files will **not** play on an iPod 5G.
- **Keeps existing tags.** It copies the FLAC's tags (title, artist, album, album artist, date, genre, composer, comment, track and disc numbers, compilation).
- **Artwork on every track.** Every track of an album gets the same cover, and each output file is checked to make sure the cover is really in it. See [Cover art](#cover-art).
- **Optional online metadata** (`-m`):
  - Tags come from **MusicBrainz**. If the FLAC is already tagged with a MusicBrainz release ID (for example by Picard), that release is used directly.
  - If MusicBrainz has no good match or isn't reachable, tags come from the **iTunes Search API** instead.
  - Artwork comes from **Apple's iTunes catalog** first, usually at 1400–5000 px. The **Cover Art Archive** is only a fallback, and it's used carefully. See [Artwork and rate limits](#artwork-and-rate-limits).
  - It tries each artwork source until it finds an image at least 1400 px on its shortest side, and keeps the largest one it found.
  - Each album is looked up **as a whole**, so all of its tracks get tags from the same release and never from a compilation that happens to contain one of the songs. Artwork is downloaded once per album.
- **Consistent album tags.** All tracks of an album folder end up with the same album, album artist, date and compilation flag, even without `-m`. See [Albums and folders](#albums-and-folders).
- **Splits album images using their CUE sheet.** If a FLAC holds a whole album and has a `.cue` sheet next to it, it's split into one `.m4a` per track. See [Splitting album images](#splitting-album-images-cue-sheets).
- Directories are searched recursively, and their folder structure is copied into `-o`.
- Several files are converted in parallel (`-j`). Online requests follow MusicBrainz's limit of one request per second.
- Each output file is written under a temporary name and renamed when done, so an interrupted run doesn't leave a half-written `.m4a` behind. Files that already exist are skipped unless you pass `-f`.

## Requirements

- Go 1.25 or newer, to build.
- [FFmpeg](https://ffmpeg.org/) (`ffmpeg` and `ffprobe`) on your `PATH`:
  - macOS: `brew install ffmpeg`
  - Debian/Ubuntu: `apt install ffmpeg`

## Build

```sh
go build -o flac2alac .
```

## Usage

```sh
flac2alac [options] <file.flac | directory>...
```

You can put flags before or after the paths.

| Option | Description |
| --- | --- |
| `-o, -output DIR` | Output directory. By default each `.m4a` is written next to its source file. |
| `-m, -metadata` | Download metadata and hi-res album artwork. |
| `-no-metadata` | Never download metadata, and don't ask. |
| `-no-art` | With `-m`: download tags only, no artwork. |
| `-save-cover` | With `-m`: also save the downloaded artwork as `cover.jpg` or `cover.png` in each output folder, at full resolution. |
| `-ipod=false` | Turn off iPod compatibility: keep hi-res audio bit-exact and copy covers unchanged. iPod mode is on by default. |
| `-art-size PX` | In iPod mode, the largest embedded cover size in pixels per side. Defaults to `1000`. |
| `-no-cue` | Don't split album images using their `.cue` sheet; convert each FLAC as a single file. |
| `-f, -force` | Overwrite existing output files. |
| `-j, -jobs N` | Number of parallel conversions. Defaults to the number of CPUs. |
| `-n, -dry-run` | Show what would happen, including metadata lookups, without writing any files. |
| `-q` | Only print errors and the final summary. |
| `-art-sources LIST` | With `-m`: artwork sources to try, in order. `itunes` is Apple, `caa` is the Cover Art Archive. Defaults to `itunes,caa`. Use `itunes` to never contact the Internet Archive. |
| `-contact EMAIL` | Your e-mail or URL, sent in the User-Agent header as MusicBrainz and the Internet Archive ask. Defaults to `$FLAC2ALAC_CONTACT`. |
| `-itunes-country CC` | iTunes Store country used for fallback lookups. Defaults to `US`. |
| `-ffmpeg PATH`, `-ffprobe PATH` | Use FFmpeg binaries that aren't on your `PATH`. |
| `-version` | Print the version. |

If you pass neither `-m` nor `-no-metadata` and the tool is running in an interactive terminal, it asks whether to download metadata. In scripts or pipes it never downloads metadata unless you pass `-m`.

### Examples

```sh
# Convert an album in place, keeping its existing tags
flac2alac ~/Music/Album

# Convert a library into a separate folder and download tags + hi-res covers
flac2alac -m -o ~/Music/ALAC ~/Music/FLAC

# Preview the metadata matches without writing anything
flac2alac -m -n "~/Music/Album/03 - Song.flac"

# Keep 24-bit/96 kHz files bit-exact (for players other than the iPod 5G)
flac2alac -ipod=false -o ~/Music/HiRes ~/Music/FLAC

# Split a single-file album rip using its cue sheet
flac2alac -m -o ~/Music/ALAC "~/Music/Rips/Album.cue"
```

## Splitting album images (CUE sheets)

Some rips store a whole album in one FLAC (an "image") with a `.cue` sheet listing the tracks. When the tool converts a FLAC, it looks for a cue sheet in the same folder that describes it:

- A sheet named after the FLAC (`Album.cue` or `Album.flac.cue`) is checked first, then any other `.cue` in the folder.
- A sheet matches when one of its `FILE` entries names the FLAC. Names are also matched without their extension, because rippers often write `FILE "Album.wav"` even after the rip was compressed to FLAC.
- The FLAC is split only if that `FILE` entry contains two or more audio tracks. Cue sheets for already-split rips (one file per track) are ignored.

You can also pass the `.cue` file itself on the command line.

Each track becomes `NN - Title.m4a`, or `D-NN - Title.m4a` when the sheet has `REM DISCNUMBER` and `REM TOTALDISCS`. Tracks go in the same folder the image's `.m4a` would have gone to.

- **Exact cuts.** Tracks are cut at exact sample positions, and pregaps (`INDEX 00`) are added to the end of the previous track. Track 1 starts at the beginning of the file, so no audio is dropped and gapless albums play back seamlessly. In lossless mode the tracks join back into audio bit-identical to the image. After each cut the tool checks the track's sample count, so a cue sheet that doesn't match its file is reported as an error.
- **Tags.** Tags come from the cue sheet:
  - `TITLE` and `PERFORMER` give the album title and album artist, and each track's `TITLE` and `PERFORMER` give its title and artist.
  - `SONGWRITER` gives the composer.
  - `REM GENRE`, `REM DATE`, `REM DISCNUMBER` and `REM TOTALDISCS` give the genre, date and disc numbers.

  Album-level tags on the image file fill in anything the sheet doesn't have. With `-m`, each track is then looked up online like any other file. The track lengths from the cue sheet help matching.
- **Cover.** The image's embedded cover is copied into every track.
- **Text encoding.** Cue sheets in UTF-8, UTF-16 (with BOM) and Windows-1252/Latin-1 are supported.
- **Use `-no-cue`** to convert images as a single file instead.

Cue sheets embedded inside the FLAC (the `CUESHEET` block or tag) are not used, only `.cue` files.

## Albums and folders

Tracks are grouped into albums before any tags are written:

- **Grouping.** Tracks in the same folder belong to the same album when their album titles match. Case, punctuation and decorations such as "(Remastered)" or "[Deluxe]" are ignored. Tracks with no album tag join the folder's largest album, and a folder whose tracks name different albums is split into those albums. Multi-disc sets in one folder stay together.
- **Unifying local tags.** Within each album, the most common album title, album artist and date are written to every track, a compilation flag on any track applies to all of them, and empty genres are filled in. If there are no album artist tags, the track artist shared by at least half the tracks is used. Otherwise the album is marked as a "Various Artists" compilation. Folders of loose tracks with no album tags at all are left alone.

## Cover art

Each album gets a single cover, which is embedded in **all** of its tracks. The tool picks the largest of these, preferring them in this order when sizes tie:

1. the artwork downloaded with `-m`;
2. a cover image in the album folder: `cover`, `folder`, `front`, `albumart`, `album` or `artwork`, as `.jpg`, `.jpeg` or `.png`, in any letter case;
3. the covers embedded in the album's tracks. When one track has a cover and others don't, it's copied to the rest.

Details:

- If a FLAC embeds several pictures, the one tagged as the front cover is used, even if a back cover or booklet scan is bigger.
- Covers in other formats, such as BMP or GIF, are converted to JPEG, because MP4 files (and iPods) only support JPEG and PNG.
- Loose tracks with no album tag keep their own embedded cover, falling back to the downloaded cover and then the folder image.
- After converting, each file is checked. If a cover should be there and isn't, that track fails instead of being written without one.
- Tracks for which no cover exists anywhere are listed with a warning, plus a count at the end.

## Artwork and rate limits

The Cover Art Archive's images are hosted by the **Internet Archive**, which blocks clients that download too fast (HTTP 403). The tool is built to stay well within every service's limits:

- **Apple first.** By default artwork comes from Apple's iTunes catalog (`-art-sources itunes,caa`). The Cover Art Archive is only contacted when Apple doesn't have a cover of at least 1400 px.
- **Gentle Cover Art Archive use.** When it is used:
  - downloads happen one at a time, at least 3 s apart;
  - covers are only requested for releases that MusicBrainz says have one;
  - in iPod mode the 1200 px thumbnail is downloaded instead of the original scan, which can be tens of MB. The original is still used with `-ipod=false` or `-save-cover`.
- **Automatic back-off.** If the archive refuses a request (403 or 429), the tool stops contacting it for 24 hours, or for as long as its `Retry-After` header asks. Albums still get Apple artwork in the meantime. The block is saved to disk, so later runs respect it too.
- **Disk cache.** Downloaded covers are cached, so converting the same albums again (for example with `-f`) doesn't download them again. Covers that don't exist are remembered for 7 days. The cache is in `~/Library/Caches/flac2alac` on macOS and `~/.cache/flac2alac` on Linux. Delete that folder to clear it, including any saved block.
- **Other services.** MusicBrainz requests are spaced 1.1 s apart, and iTunes Search requests 3 s apart (Apple allows about 20 per minute). Pass `-contact you@example.com` so the services know who to contact instead of blocking the tool.

To avoid the Internet Archive completely, use `-art-sources itunes`.

## How metadata matching works

With `-m`, each album is resolved once, as a whole:

1. **Existing tags.** The tool reads each FLAC's tags. If there's no title tag, it guesses one from the file name. Names like `03 - Artist - Title.flac` work.
2. **Candidate releases.** Candidates come from:
   - MusicBrainz release IDs already in the tags;
   - the release chosen earlier for the same album, for example another disc folder;
   - a release search by album title and artist;
   - recording searches for up to three of the album's tracks. Each track "votes" for the releases it appears on. The album's own releases get votes from every track; a compilation usually gets just one.
3. **Choosing the release.** The best candidates are downloaded with their full track lists and scored. The main factor is **how many of the folder's tracks are on the release**. Other factors:
   - title and duration agreement;
   - album title;
   - matching track count;
   - artist;
   - release status and type. Official studio albums are preferred, compilations, live and remix releases are penalized, and bootlegs are excluded.

   A release is only used if it contains at least half of the tracks. When scores tie, the earliest release date wins.
4. **Applying it.** Every track gets the release's album, album artist, date, genre, disc count and artwork. Tracks found on the release also get their title, artist and track number from it. Tracks that aren't on it, such as bonus tracks, keep their own title and number, and a warning is printed.
5. **iTunes fallback.** If MusicBrainz has no suitable release, the same album-level matching runs against the iTunes catalog.
6. **Last resort.** If neither source has a release covering the album, each track is looked up on its own. If the album has a title, only track-level tags (title, artist, composer) are taken from those lookups, so the album still isn't split apart.

The individual recording searches start narrow and widen each time: album and official studio releases, then album only, then official studio releases, then any release. Video recordings are excluded.

Downloaded tags replace the local ones. Fields the online source doesn't provide, such as comments, keep their local values.

## Tests

```sh
go test ./...
```

The end-to-end tests run FFmpeg against fake MusicBrainz, Cover Art Archive and iTunes servers. They check that:

- the tags and artwork are correct;
- in lossless mode, the decoded PCM is bit-identical to the source;
- in iPod mode, the output is 16-bit, at most 48 kHz and stereo, with a bounded JPEG cover and `moov` first, and CD-quality sources stay bit-identical;
- tracks in a folder get the album's tags even when one track's best individual match is a compilation;
- every track of an album gets a cover, from the folder image or another track's embedded cover (including BMP covers), and front covers win over back covers;
- artwork comes from Apple first, is cached, and a refused Cover Art Archive request stops further requests, in the same run and in later runs;
- tracks split from a CUE image have exact sample counts and, in lossless mode, join back bit-identically to the image.

If FFmpeg isn't installed, these tests are skipped.
