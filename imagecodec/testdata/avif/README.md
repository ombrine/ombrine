# AVIF / AV1 test vectors

Test vectors for the pure-Go AVIF decoder (`imagecodec/internal/avif/...`).
`vectors.tsv` lists every file with its size, bit depth, chroma format, the coding
tools or container features it exercises, the expected result and its references.

## vectors.tsv

Tab-separated, one line per file, `#` starts the header line. Columns:

1. `file`: path relative to this directory.
2. `width`, 3. `height`: size of the decoded AV1 frame (the upscaled size for
   superres), i.e. the size of the `.yuv.gz` reference. For hand-built grid files
   it is the grid's output size (they have no YUV reference); for libavif grid files
   it is empty.
4. `bitdepth`, 5. `chroma` (`420`, `422`, `444`, `400`).
6. `features`: free text, then ` | `-separated notes:
   - `hdr: ...` is a parse of the sequence header and first frame header (checked
     against ffmpeg's `trace_headers` bitstream filter for every `obu/` file):
     `rsph` = reduced_still_picture_header, `range=full|limited`,
     `cicp=primaries/transfer/matrix` (only when color_description_present_flag),
     `sb128`, `fi`/`ief`/`sr`/`cdef`/`lr`/`fg` = the sequence-level enable flags,
     then per frame `q` = base_q_idx, `sct` = allow_screen_content_tools,
     `intrabc`, `superres=<denominator>`, `tiles=<cols>x<rows>`, `dq=[...]` = the
     DC/AC delta q values, `qm=y/u/v`, `seg`, `deltaq`, `deltalf`, `lossless`,
     `lf=` loop filter levels, `cdef(bits=n)` when any strength is non-zero,
     `lr=<types>/<luma unit size>`, the TX mode, `reduced_tx_set`, `grain`.
   - `verified: ...` records a re-encode with one tool switched off: if the
     bitstream changes, the encoder used the tool (for block-level tools such as
     palette, CfL, intra block copy, smooth/Paeth, 64-point transforms that do not
     show in the headers).
   - `chromium: ...` says what Chromium 156 did with an AVIF file.
7. `expected`: `ok`, `error`, or a relaxed `ok-or-error` / `error-or-ignore`
   (invalid input a decoder may reject or tolerate; it must not crash).
8. `references`: comma-separated reference files (paths relative to this
   directory) and, where a reference would be too large for the repository,
   `sha256(<what>)=<hex>` of the raw bytes it would contain.
9. `command`: the command that produced the file. `<k23>` etc. name the sources
   below; `mkavif.py` and `aomctypes.py` are generator scripts that are not part of
   the repository (the AVIF boxes of `mk_*` files are written by hand from the AV1
   stream made by the quoted ffmpeg command).

## Reference formats

- `<name>.yuv.gz` (next to its file, so `obu/x.obu` has `obu/x.yuv.gz`): the
  dav1d decode, gzip of the raw planes in ffmpeg `rawvideo` layout: Y, then U, then
  V, row by row with no padding. Chroma planes are `ceil(w/2) x ceil(h/2)` for
  4:2:0, `ceil(w/2) x h` for 4:2:2, `w x h` for 4:4:4 and absent for 4:0:0. One byte
  per sample at 8 bits, two bytes little-endian at 10 and 12 bits. For AVIF files
  it is the decode of the primary colour item's AV1 data before any container
  transform (grid, clap, irot, imir), and for animations the first frame.
- `<name>.nograin.yuv.gz`: film-grain vectors only; the same decode without film
  grain synthesis. `<name>.yuv.gz` has the grain applied as dav1d does by default
  (bit-exact with the specification's film grain process).
- `<name>.alpha.yuv.gz`: AVIF files with an alpha auxiliary item; the decode of the
  alpha item (Y plane only).
- `<name>.png`: AVIF files; the image as Chromium 156 renders it (alpha, grid,
  irot and imir applied), made by drawing the image into a float16 2D canvas and
  reading it back unpremultiplied with `getImageData(..., {pixelFormat:
  'rgba-float16'})`, rounded to 8 bits. RGB when the image is opaque, RGBA
  otherwise. Expect small differences (a few levels) from other YUV to RGB
  implementations. Chromium ignores `clap` (its PNG is uncropped; the manifest
  gives the crop rectangle the specification asks for) and scales the decode to
  the `ispe` size when they disagree.

Reference decodes were made with dav1d 1.5 through ffmpeg 7.1:

    ffmpeg -c:v libdav1d [-filmgrain 0] -i FILE [-map 0:1] -frames:v 1 -f rawvideo OUT.yuv

dav1d is bit-exact with libaom and the AV1 specification for conformant streams, so a
correct decoder must match the `.yuv.gz` files exactly, every sample of every plane.

## Groups of files

- `obu/*.obu`: raw AV1 in the low-overhead OBU format (`ffmpeg -f obu`: temporal
  delimiter, sequence header and one frame OBU, all with `obu_has_size_field=1`),
  one coding tool per file where possible. Encoders: libaom 3.12 (mostly
  `-still-picture 1 -usage allintra`, i.e. reduced still picture headers; the
  `aomctypes.py` ones drive libaom's API directly to reach `rc_superres_mode`),
  SVT-AV1 2.3 (`*_svt*`, superres d9/d12/d16) and rav1e (`*_rav1e*`). The two
  `bench_1000x1000_*` files are performance benchmarks (hash-only references).
- `*.avif` at the top level: `ff_*` and `k23_128x96_420_8b.avif` from ffmpeg's
  AVIF muxer (`k23_128x96_420_8b.avif` carries the same AV1 bytes as
  `obu/k23_128x96_420_8b.obu`), `magick_*` from ImageMagick 7 with libheif 1.19,
  `mk_*` hand-built ISOBMFF (grids, irot/imir/clap, idat, extents, 32-bit item IDs,
  64-bit offsets, alpha and premultiplied alpha, ICC, malformed boxes), and
  `trunc_*` truncated copies of valid files.
- `libavif/*.avif`: a selection of libavif's `tests/data` files (see below).

## Sources and licences

- `<k23>`, `<k03>`, `<k23y>`: Kodak PhotoCD images kodim23 and kodim03 (768x512)
  from libavif's `tests/data/kodim23_yuv420_8bpc.y4m` and `kodim03_yuv420_8bpc.y4m`
  (`<k23>`/`<k03>` are those converted to RGB PNG with ffmpeg). Released by the
  Eastman Kodak Company for unrestricted usage. The benchmark source is a mosaic of
  both images (mirrored copies) cropped to 1000x1000.
- `<cosmos>`: first frame of libavif's `tests/data/cosmos1650_yuv444_10bpc_p3pq.y4m`,
  a frame of the "Cosmos Laundromat" film, (c) Blender Foundation, Creative Commons
  Attribution 3.0 (https://creativecommons.org/licenses/by/3.0/).
- `<screen>`, `<logo>`, `<alpha_synth>`: synthetic images drawn with ImageMagick for
  this repository (text, flat shapes, transparency). `<alpha_photo>`: a 128x96 crop of
  kodim23 with a blurred circular alpha mask.
- `libavif/*.avif`: copied unchanged from libavif (https://github.com/AOMediaCodec/libavif,
  `tests/data`), BSD 2-Clause licence, Copyright 2019 Joe Drago and libavif authors;
  `kodim23_yuv420_8bpc.avif` is Kodak content (unrestricted) and
  `cosmos1650_yuv444_10bpc_p3pq.avif` is Cosmos Laundromat content (CC BY 3.0, as
  above). Each file's origin is described in libavif's `tests/data/README.md`.
- `mk_still_icc*.avif` embed `sRGB2014.icc` from the International Color Consortium,
  which may be copied and embedded without restriction.
- All other encodes, reference decodes and PNG references were generated for this
  repository and are covered by its licence (the source content keeps the terms
  above).
