# pdfread/jpx: notes for the PDF lead

- API: `Decode(data, Options) (*Image, error)` and `DecodeConfig(data)`; errors
  wrap `ErrFormat`, `ErrUnsupported` or `ErrLimit`. Truncated tile data is not
  an error (partial image, nil error).
- `Image.Data` is always 8 bits per sample, pixel-interleaved, `NumComps`
  samples per pixel (after a JP2 palette). Subsampled components are already
  upsampled; sYCC/YCbCr is converted to RGB (reported as `CSsRGB`), YCCK to
  CMYK (`CSCMYK`). `CSLab` samples are raw (L, a, b offset to unsigned).
- Channel order follows `cdef` (colours by association, then opacity);
  `AlphaComp` is the opacity channel index or -1. For PDF SMaskInData the
  alpha channel is in Data at that index; for /SMaskInData 0 just drop it.
- `ColorSpace == CSUnknown` for raw codestreams and for JP2 files without a
  usable `colr` box: use the PDF /ColorSpace, or guess from NumComps
  (1 gray, 3 RGB, 4 CMYK).
- `CSICC`: `Image.ICC` holds a copy of the profile; its colour space must be
  guessed from NumComps (or by reading the profile header bytes 16..19).
- ISO 32000 says /BitsPerComponent is ignored for JPXDecode images and, as
  far as I recall, /Decode too unless /ImageMask is true (please double-check
  Table 89); when applied, apply it to the 8-bit samples.
- Memory: roughly 5-7 bytes per decoded sample at peak for single-tile images
  (int32/float32 tile buffers + output); tiled images only hold one tile's
  buffers. Default MaxPixels (64M) therefore allows ~450 MB peak; consider a
  lower MaxPixels and/or Options.Reduce for thumbnails or when the page is
  rendered at low resolution (Reduce=n halves both dimensions n times and is
  much faster).
- Speed (one core, lab host): 2500x3500 RGB 9/7 (1.3 MB) ~0.95 s; 6.4 MB
  lossless 5/3 of the same size ~1.95 s. Decoding is single-threaded; decode
  several images concurrently if needed (Decode is safe for concurrent use).
