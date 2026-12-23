# av1 testdata

- fuzz/FuzzVideoDecode/aom-seed8: first 8 temporal units of `ffmpeg -f lavfi -i testsrc=s=64x64:r=10 -frames:v 8
  -c:v libaom-av1 -cpu-used 8 -b:v 100k -g 8 seed8.ivf`, in the FuzzVideoDecode input format (byte 0 = threads-1,
  then 2-byte big-endian length + TU).
- fuzz/FuzzVideoDecode/aom-seed10: same with `-i testsrc2=s=64x48:r=10 -frames:v 6 -pix_fmt yuv420p10le -c:v libaom-av1
  -cpu-used 8 -crf 40` (10-bit), 2 threads.
- fuzz/FuzzVideoDecode/aom-seedsvt: `-i testsrc=s=64x64:r=10 -frames:v 6 -c:v libsvtav1 -preset 12 -crf 50` (SVT-AV1).
