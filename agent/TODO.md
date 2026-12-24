# agent: open items

- Network bodies of streamed fetch() responses (webapi live fetch,
  fetch_live.go): netobs keeps the body only when it arrived with the
  headers, so `browser_network {"body": true}` shows "not kept" for them
  (TestE2EConsoleAndNetwork fails while the live fetch work is in the
  tree). Needs a netload.Stream observer (or webapi handing the finished
  body to the agent recorder) to capture the rest, bounded by
  maxBodyBytes.
- Attached mode: popups opened by an agent's tab (target=_blank,
  window.open) are not owned by the session (ui marks only tabs opened
  with browser_tabs new), so the session needs all_tabs to use them; the
  click result says so. The ui host could report the opener tab so the
  controller can hand the popup to the opener's session.
- `-mcp` without a download manager refuses downloads (reported in the
  action result). Saving them into -mcp-out and reading them back would
  need a download.Manager in agent.Headless.
- Modern (2026-07-28) HTTP clients must echo the Mcp-Grant header
  (mcp.GrantHeader); a client that cannot is re-prompted on each request.
  Revisit if the MCP specification standardizes per-client state.

## From the assistant's security review (fs-assist, 2026-12-23)

Found by an independent review of the in-browser assistant; outside
assistant/, so recorded here for the agent owner.

- browser_query prints the `value` attribute of `<input type=password>`
  in cleartext, in keyAttrs (tools_page.go) and in the html:true output
  (engine Doc.AgentOuterHTML). The snapshot masks it. Mask or drop
  `value` for password inputs in both (engine part: engine/TODO.md).
- Script-opened windows: a click on an innocent-looking control
  ("Continue") gives the page user activation, so its `window.open` to a
  collector address runs with no confirmation from the assistant (the
  data-flow gate only sees addresses the model composes). Consider
  blocking or reporting popups that an agent action opens when the
  session asks for it (assistant sessions outside YOLO).
- Redirects: browser_navigate to an address the gate allowed may
  redirect cross-origin carrying its query. Consider reporting the
  final address in the result and letting a session refuse cross-origin
  redirects of agent navigations.
- Upload jail (tools_input.go readUploads): the review found it holds
  (.., absolute, symlink escape, NUL, directories rejected), with these
  leftovers: EvalSymlinks then Open is a TOCTOU window (os.OpenRoot
  closes it); filepath.Clean("/"+rel) strips a leading ../ instead of
  rejecting it; each file is checked against the whole 50 MiB cap, not
  the remainder; checkUploadDir accepts the profile directory itself
  (assistant-keys.bin, passwords.vault).
- ui (attached mode): Stop / Disconnect should also cancel approval and
  permission prompts still open (mcp now voids an approval answered
  across a Stop, but the dialog stays up until answered); and session
  lifecycle (approved, denied, stopped, disconnected) could go to the
  audit log next to the tool calls.
- browser_text mode=dump loads the page again with the profile's loader
  (the tab's JavaScript setting, recording and offline emulation apply);
  in the GUI the tab's content blocker and user agent are not carried
  over. Rendering the tab's own document as a text grid would need an
  engine entry point that lays out a non-text-mode document in cells.
