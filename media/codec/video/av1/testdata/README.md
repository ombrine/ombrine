# AV1 adapter test clips

Generated with ffmpeg + libaom-av1 from lavfi test sources (no external content):

- testsrc-64x64-8bit.ivf: `ffmpeg -f lavfi -i testsrc=s=64x64:r=10 -frames:v 6 -pix_fmt yuv420p -color_range tv
  -colorspace bt709 -color_primaries bt709 -color_trc bt709 -c:v libaom-av1 -cpu-used 8 -crf 45 -g 6`
- testsrc-64x64-444.ivf: `-i testsrc=s=64x64:r=10 -frames:v 8 -c:v libaom-av1 -cpu-used 8 -b:v 100k -g 8`
  (rgb input: profile 1, 4:4:4, identity matrix)
- testsrc2-64x48-10bit.ivf: `-i testsrc2=s=64x48:r=10 -frames:v 6 -pix_fmt yuv420p10le -c:v libaom-av1 -cpu-used 8 -crf 40`

The .md5 files are libaom-style per-frame md5s (test/md5_helper.h layout) from libdav1d
(`ffmpeg -c:v libdav1d -i X -fps_mode passthrough -f framemd5 -`, column 6).
