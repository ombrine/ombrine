package all

// Android: MediaCodec runs in the shell's media service process; the
// mediahelper package installs the "mediacodec" proxy backend when the
// browser runs under the Android shell. (The x86_64 APK carries a
// GOOS=linux binary, which gets it through all_linux.go.)
import _ "browser/platform/mediahelper"
