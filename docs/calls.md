# Video calls

Ombrine can make video and audio calls in the browser (WebRTC), share your
screen and use your camera and microphone. Calls are on by default. Sites
still ask before they use your camera, microphone or screen. Expect some
services not to work yet.

## Turn calls off

![Camera, microphone and WebRTC settings](images/calls-settings-media.png)

1. Open **Settings › Site settings › Camera, microphone and WebRTC**.
2. Untick **Real-time communication (WebRTC)**.

While it is off, sites see no call support at all, and requests for the
camera or microphone are refused without asking you. A switch you turned
off before calls were on by default normally stays off; check the setting if
you are unsure.

For one run, start Ombrine with `-no-webrtc` to turn calls off, or with
`-webrtc` to turn them on even if the setting is off. `about:version` shows
whether WebRTC is on.

The same section has three more options:

- **Network addresses used for calls** (see [Your network
  address](#your-network-address)).
- **Allow calls on insecure (HTTP) pages**: off by default, so only HTTPS
  pages and `localhost` can make calls.
- **Send calls directly when a proxy is set**: off by default. With a proxy,
  calls then go only through relay servers reached via the proxy, so your
  address is not revealed.

## Which sites work

| Service | State |
|---|---|
| Jitsi Meet | Works on Jitsi servers that don't need a login: video and audio both ways through the server, tested with Chrome on the other side. On meet.jit.si, rooms need a host who is logged in. End-to-end encryption is turned off, and Jitsi falls back to VP8 video. |
| Whereby | Not verified. A room needs a host account. |
| BigBlueButton | Works on BigBlueButton 3.0: microphone audio and webcam video both ways, tested with Chrome on the other side. |
| Google Meet | Not tested. Meet may refuse browsers it doesn't know, even when calls would work. |
| Microsoft Teams, Webex | Not tested. Their video needs H.264, which works only with a hardware or system decoder (see [Codecs](#codecs)); audio doesn't depend on it. |
| Discord voice and video | Not verified in a real call yet. Its end-to-end encryption works in Ombrine's own tests, but takes much more processor time than in Chrome: each 720p video stream you send or receive uses about a tenth of a processor core, and joining or someone else joining takes about 2 seconds to set up the encryption. |
| Zoom (web client) | Expected to work on computers with a hardware or system H.264 codec (see [Codecs](#codecs)), but not tested in a real meeting. Without one, Zoom runs its own audio and video code in WebAssembly, which is too slow in Ombrine. |

Calls between Ombrine and Chrome (VP8 video, Opus audio and data channels)
were tested in the lab.

## Allow the camera and microphone

![The camera and microphone prompt](images/calls-camera-prompt.png)

When a site wants your camera or microphone, a bubble under the address bar
says "meet.example wants to", with a row for each device:

- **Block** refuses, and the site is remembered as blocked.
- **Allow this time** allows it until you leave or reload the page.
- **Allow always** remembers the permission for the site.

The bubble doesn't take your keyboard until you click it, and its buttons
ignore clicks for half a second after it appears. Once you click into it,
Enter presses the focused button, which is never **Allow** by default. If an
embedded site asks, the bubble says so ("asks (embedded)").

If no device is connected, a message says "No camera found. Connect a
camera and try again." (or the same for the microphone).

When a site is blocked, a crossed-out camera or microphone appears in the
address bar. Click it and choose **Allow**, then reload the page.

### Choose a camera or microphone

If you have more than one camera or microphone, click its row in the bubble
to pick another device. The system's default device is selected first.
There is no browser-wide default device setting; most call sites also offer
a device menu of their own.

### Choose the speaker

Calls play through the system's default audio output. Picking another
speaker in a site's settings doesn't work yet: change the default output
in your system's sound settings instead.

### Change permissions later

**Settings › Site settings › Camera, microphone and WebRTC** lists the sites
with a saved decision. For each one, set **Camera** and **Microphone** to
**Ask**, **Allow** or **Block**, or click **Reset**. If you closed a site's
prompt three times, it can't ask for 7 days ("Blocked from asking until
…").

**Reset device identifiers** gives sites new identifiers for your cameras
and microphones. Sites see different identifiers for the same device, and
clearing cookies and site data resets them too.

## Share your screen

When a site wants to share your screen, Ombrine shows **Choose what to share
with meet.example**. Choose one of:

- **This tab** (the page only, without the browser's toolbar);
- a whole screen or a window, with a preview;
- **Use the system picker…** where the system has its own picker.

Then click **Share**. Nothing is selected at first, and Enter never shares.
Screen sharing is never remembered: the site asks every time.

When you share this tab, **Share tab audio** also sends the tab's sound.
Sharing a screen or window sends no sound: the box is shown only for a tab.

| System | Screen and window sharing |
|---|---|
| Linux (X11) | Screens and windows, in Ombrine's picker. |
| Linux (Wayland) | Through the system's screen-sharing dialog (the desktop portal and PipeWire). |
| Windows | Screens and windows, in Ombrine's picker. |
| macOS 12.3 or later | Screens and windows, in Ombrine's picker. macOS asks you once to allow screen recording. |

## See and stop what is shared

While a site uses your camera, microphone or screen:

- its tab shows a dot on its icon (red for the camera or microphone, blue
  for the screen), even in the background;
- a red icon in the address bar says what is in use, for example "Using
  your camera and microphone". Click it and choose **Stop** to stop
  everything on that tab;
- while you share a screen, window or tab, a bar at the bottom of the page
  says what is shared with whom, with **Stop sharing**.

These indicators are drawn by the browser and go away only when the devices
are really closed. Pages can't hide them. A tab in the background keeps its
camera and microphone, as in other browsers.

## Codecs

Audio uses Opus, with echo cancellation, noise suppression and automatic
gain. On macOS, the system's voice processing is used for echo
cancellation.

For video, Ombrine relies on your hardware or operating system where it can:

| Codec | Sending | Receiving |
|---|---|---|
| VP8 | Built-in software encoder (a hardware encoder if available) | Built-in decoder |
| H.264 | Linux: VA-API or V4L2 hardware. Windows: Media Foundation. macOS: VideoToolbox. | The same, plus Android: MediaCodec. **On Linux without hardware support, H.264 video can't be received.** |
| VP9 | Not supported | Built-in decoder (hardware on Windows) |
| AV1 | Not supported (except on some V4L2 hardware) | Built-in decoder (hardware on Windows) |

On Linux, hardware video uses the system's VA-API library (libva).
`about:version` shows it on the **Hardware video** line. A build made with
the `novaapi` tag has no VA-API support.

Hardware and system codecs are used only on the sites in **Settings › Site
settings › Hardware video**. Its built-in list has the common call services:
meet.google.com, teams.microsoft.com, teams.live.com, webex.com, zoom.us
(including app.zoom.us), discord.com, meet.jit.si and whereby.com. Teams and
Webex need H.264, and Zoom's web client uses its faster mode only when the
browser offers H.264. On other sites, calls send and receive VP8 (and receive
VP9 and AV1) with Ombrine's own codecs, and H.264 isn't offered. To use
hardware video for another call service, allow it under **Manage sites** in
that settings section or with the **Hardware video** switch in the site
information popup. See
[Hardware video](privacy-security.md#hardware-video).

## Your network address

A call connects your computer directly to the other people or to the
service's server when it can, which can reveal your IP address. To limit
that:

- Until you allow a site to use your camera or microphone, it may use only
  your default network route, and your local network address is replaced by
  a random name.
- **Network addresses used for calls** sets the rule:
  - **Default**: all your addresses, only on sites you allowed to use your
    camera or microphone;
  - **Public address only**;
  - **Relay or proxy only**: calls go only through the service's relay
    servers, never directly.
- Ombrine has no relay (STUN or TURN) servers of its own. Only the servers
  the site names are contacted.
- Calls are encrypted with DTLS 1.2 and SRTP, as in other browsers.

## Known limits

- Calls are new: expect some services not to work yet.
- Picking a speaker in a site (`setSinkId`, `selectAudioOutput`) doesn't
  work: audio uses the system's default output.
- No background blur, virtual backgrounds or AI noise suppression.
- No picture-in-picture.
- End-to-end encrypted calls (Discord, and Jitsi with encryption turned
  on) use much more processor time than in Chrome, because the encryption
  runs in WebAssembly, which Ombrine runs more slowly.
- No scalable video coding (VP9 and AV1 SVC), and no VP9 or AV1 sending.
- No lip sync between audio and video yet.
- The software VP8 encoder gives lower quality than Chrome's, and sharing a
  1080p screen may drop frames on slow computers.
- Up to 64 connections per page, 50 incoming videos and 4 outgoing videos,
  up to 4K incoming.
- DTLS 1.3 isn't supported.
- On Linux, Flatpak and Snap camera access through the desktop portal isn't
  supported.
- On Android, camera and microphone work for calls (Android asks for
  permission only when a page uses them, and releases them when the call
  ends or Ombrine goes to the background); screen sharing and hardware
  H.264 sending aren't supported yet.
- macOS needs a signed app bundle for camera and microphone access.
