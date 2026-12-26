# Roadmap

What we plan to work on after 0.2, roughly in order. Plans change: the
[changelog](../CHANGELOG.md) says what actually shipped. Ideas, bug
reports and help are welcome on
[GitHub](https://github.com/ombrine/ombrine/issues).

Some rules don't change: no C libraries for untrusted input, no
just-in-time compiler for JavaScript (see the [FAQ](faq.md)), no
telemetry, no automatic updates.

## 0.3

### Speed

The main theme. Several ideas come from studying other independent
engines (Ladybird, Servo, Hermes, QuickJS, goja, Boa, NetSurf); the
details are in the TODO files of the packages concerned.

- **JavaScript.** Smaller values in the interpreter (16 or 24 bytes
  instead of 32), the prototype stored in object shapes so property
  caches stay valid longer, shape transitions that don't keep dead
  shapes alive, object literals built from a template, more compact
  regular expression code, and faster `JSON.parse`.
- **Styles and layout.** Elements with the same style share it instead
  of computing it again, finer invalidation when a page changes (also
  for `:has()`), caches for shadows and rounded corners, and leaner
  internal structures.
- **Images.** Read only an image's size at first, and decode it when it
  comes near the screen.
- **3D graphics.** Show GPU-rendered WebGL frames without copying them,
  for a steady 60 frames per second.
- **Phones.** Smoother touch scrolling: the app moves an already
  rendered area itself while the engine draws the edges.

### Web compatibility

- More standards fixes found while comparing Ombrine with other
  browsers: Fetch Metadata headers, behavior across frames, Trusted
  Types, event properties.
- `getComputedStyle` lists and values closer to the standards.
- Acid3 at 100/100.
- A full web-platform-tests run, and results on
  [wpt.fyi](https://wpt.fyi) (this needs WebDriver support).

### Security

- Certificate Transparency: refuse certificates that public CT logs
  don't know about, once we have a log list we may use.

### Data use

- On a metered connection, put off refreshing the filter and threat
  lists until the device is back on an unmetered network.

### iPhone and iPad

The app ships as a preview in 0.2. Next:

- Sound, camera and microphone, and downloads to Files.
- Keyboard and input-method polish.
- Memory behavior on real devices, including 3 GB iPads.

### The web version

- Profiles in the web version.
- Pairing a phone with the web version.

## 0.4

### Long-lived tabs

Some people keep tabs open for weeks, sometimes hundreds of them. Memory
Saver already unloads tabs left unused. Next:

- Bring an unloaded tab back as it was: scroll position, form contents
  and media position.
- Restore large sessions quickly after a restart, loading each tab only
  when it's opened.
- Keep the tab strip, tab search and session saving fast with hundreds
  or thousands of tabs.
- Stay stable over days of use: long-running memory tests, and slowing
  timers further in background tabs.

## Later

- Remaining items in the packages' TODO files.
- Ideas from the community: open an issue.
