# mcp / agent — TODO

- HTTP authentication (Basic/Digest) for agents. Today a page driven over
  MCP that hits a 401 ends on the server's 401 page and the console gets a
  warning ("HTTP authentication requested by <origin> (realm "...") was
  not prompted for ..."). URLs with credentials are refused on purpose
  (checkNavURL: they would reach the audit log and history); docs/mcp.md
  sends the user to the sign-in prompt of a headed or attached browser
  and its password manager. If agents ever answer prompts themselves
  (decision needed: it puts passwords in the agent's context), the
  engine and netload hooks exist:
  - `engine.AgentAuthObserver` (engine/httpauth.go): an AgentObserver
    (agent.Recorder) that also implements
    `AgentAuth(r engine.AuthRequest) (engine.AuthResult, bool)` is asked
    first for the page's prompts (rate limits already applied; return
    when r.Closed closes). It could park the request like AgentDialog and
    answer it from a `browser_http_auth {username, password}` tool, or
    report it in browser_snapshot as a pending sign-in.
  - Or, without a pending request: `Loader.Auth.Provide(origin, user,
    pass)` (netload/httpauth_cache.go) answers the origin's next
    challenge once, whatever its realm; then reload.
  The credentials are secrets: never echo them in tool results, logs or
  recordings.
