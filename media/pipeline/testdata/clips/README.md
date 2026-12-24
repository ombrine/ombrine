Synthetic test clips for the frame path benchmark (framepath_bench_test.go),
generated for this repository from ffmpeg's built-in `testsrc2` pattern (no
third-party content):

    ffmpeg -f lavfi -i "testsrc2=size=1280x720:rate=60:duration=2" -c:v libx264 -profile:v high \
      -preset medium -b:v 700k -bf 3 -g 60 -pix_fmt yuv420p \
      -movflags frag_keyframe+empty_moov+default_base_moof h264-720p60.mp4
    ffmpeg -f lavfi -i "testsrc2=size=1280x720:rate=60:duration=2" -c:v libvpx-vp9 -b:v 700k -g 60 \
      -deadline good -cpu-used 4 -row-mt 1 -pix_fmt yuv420p vp9-720p60.webm

h264-720p60.mp4 is fragmented like YouTube's DASH avc1 streams (High profile, B-frames).
