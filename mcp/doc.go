// Package mcp implements the Model Context Protocol (MCP) server side
// used by the browser's agent control, plus a small client for tests and
// harnesses. It depends on the standard library only.
//
// # Changes to the design contract
//
// Additions only: Options.MaxQueued; Options.ToolView; GrantHeader;
// Client.Grant, SetGrant; Session.Closed; Embedded (embedded
// resource content); the Err* values passed to OnCallDone; the Code*
// constants; Client.SetHTTPClient, SetVersion, NegotiatedVersion,
// SessionID; HTTPError; CallToolResult.Text. Behaviour choices within
// the contract: Call.Progress is never nil (a no-op without a
// progressToken); a nil HTTPOptions.Approve approves every client;
// server/discover never asks for approval; with a progressToken the HTTP
// response becomes text/event-stream only once the handler reports
// progress (plain JSON otherwise).
//
// # Protocol revisions
//
// The package is dual-era. The current revision, 2026-07-28 ("modern"),
// is stateless: every request carries _meta
// io.modelcontextprotocol/protocolVersion and clientCapabilities
// (required; missing: -32602, HTTP 400) and optionally clientInfo and
// progressToken; there is no initialize handshake. server/discover
// returns supportedVersions, capabilities, instructions and caching
// hints; every modern result carries resultType "complete" and
// _meta io.modelcontextprotocol/serverInfo; tools/list, resources/list,
// resources/read and server/discover results carry ttlMs and cacheScope.
// An unsupported version gets -32022 with data {supported, requested}.
//
// Legacy clients (2025-11-25, 2025-06-18, 2025-03-26) open with
// initialize; the server negotiates (the requested legacy version if
// served, else 2025-11-25), answers ping and accepts
// notifications/initialized. Era selection is per request: a request
// carrying the modern _meta protocolVersion is served statelessly; one
// without it is served under the legacy version negotiated on the
// connection (stdio: the process after initialize; HTTP: the
// Mcp-Session-Id session). Without either it gets -32602 (only ping is
// answered before initialize). Legacy results omit the modern-only
// fields (resultType, ttlMs, cacheScope, result _meta) and resource not
// found uses the legacy code -32002 (modern: -32602).
//
// Capabilities advertise only what is implemented: tools (always) and
// resources (when a resource or a ResourceReader is registered), never
// listChanged, subscriptions, prompts or logging. Lists are not
// paginated (a cursor gets -32602). tools/list is sorted by name.
//
// # Messages and limits
//
// Messages are JSON-RPC 2.0, validated strictly: "jsonrpc" must be
// "2.0"; ids must be strings (at most 256 bytes) or 64-bit integers,
// never null; method names at most 128 bytes; params, if present, an
// object. Batches (JSON arrays) are rejected with -32600 because MCP
// does not use batching. JSON nesting deeper than 64 is rejected before
// decoding. Incoming messages are capped at Options.MaxMessageBytes
// (4 MiB); results at Options.MaxResultBytes (16 MiB; a larger tool
// result becomes an IsError result). Error responses to messages whose
// id cannot be read carry no id (the MCP schema makes it optional).
// Self-reported client names are stripped of control characters and cut
// at 256 bytes.
//
// Tool errors are results (isError: true) carrying the error text; a
// handler returning an *RPCError produces that JSON-RPC error instead.
// An unknown tool is a protocol error (-32602). A panicking handler
// yields -32603.
//
// Per session at most Options.MaxConcurrent (8) requests run and
// Options.MaxQueued (32) wait; beyond that requests are refused
// (tools/call with an IsError "server busy" result, others with
// CodeBusy). tools/call is rate limited per session by a token bucket
// (Options.RatePerSecond 20/s, Options.RateBurst 40); over the limit the
// call gets an IsError result "rate limited, retry in Xs" (HTTP 200).
// OnCall/OnCallDone see every tools/call, refused ones included
// (ErrRateLimited, ErrBusy, ErrUnknownTool, ErrTooLarge).
//
// Progress: Call.Progress sends notifications/progress when the request
// had a progressToken, at most 10 per second per request, with strictly
// increasing values, never after the handler returned.
//
// # stdio
//
// ServeStdio reads newline-delimited messages and writes one message per
// line through a single writer. Requests run concurrently;
// notifications/cancelled cancels the named request's context and its
// response is suppressed. A line longer than the message limit gets a
// parse error and reading resumes at the next newline. EOF ends the
// session after in-flight requests finish (at most 10 s, then they are
// cancelled).
//
// # Streamable HTTP
//
// NewHTTPHandler serves POST on HTTPOptions.Path. Checks, in order: Host
// must be 127.0.0.1, localhost or [::1] with the listener's port (DNS
// rebinding; the port is taken from the connection's local address and
// not checked when that is unknown, e.g. with httptest.NewRecorder),
// else 403; an Origin header not in HTTPOptions.AllowedOrigins: 403; the
// bearer token (constant-time compare): else 401 with WWW-Authenticate:
// Bearer and error CodeUnauthorized. GET is 405; DELETE ends a legacy
// session (405 without Mcp-Session-Id, 404 for an unknown one).
// Content-Type must be application/json (415); Accept must allow JSON or
// SSE (406); bodies are capped (413).
//
// Modern requests must carry MCP-Protocol-Version, Mcp-Method and, for
// tools/call, resources/read and prompts/get, Mcp-Name (plain visible
// ASCII or the "=?base64?...?=" sentinel); a missing or mismatching
// header gets 400 with -32020; an unsupported MCP-Protocol-Version 400
// with -32022; a missing required _meta field 400 with -32602; an
// unknown method 404 with -32601. Other JSON-RPC errors are sent with
// HTTP 200 unless RPCError.HTTPStatus says otherwise (legacy sessions:
// always 200 after the session exists). Notifications get 202.
//
// Responses are application/json; when the handler reports progress
// (the request had a progressToken) the response switches to a
// text/event-stream carrying the progress notifications and then the
// response (X-Accel-Buffering: no). Closing the response stream cancels
// the request's context. Legacy sessions also honour
// notifications/cancelled.
//
// Approval: a modern request (other than server/discover) without a
// GrantHeader (Mcp-Grant), and every legacy initialize, calls
// HTTPOptions.Approve (concurrent requests of one client label share one
// prompt; 2 min timeout; a denial is remembered for 5 s). Denied: 403
// with CodeNotApproved. An approved modern client receives a random
// grant secret in the Mcp-Grant response header and must send it with
// every later request; grants are looked up by that secret only, never
// by clientInfo.name, so a second client with the same token and name
// needs its own approval. Grants and legacy sessions expire after
// HTTPOptions.IdleTimeout without activity (15 min); CloseAll and Close
// end them and their Session.Done closes. Requests naming an ended grant
// or legacy session are refused with the reason (a session the user
// stopped: 403 CodeNotApproved, so that clients do not re-initialize and
// prompt again; expired: 403 or 404 CodeSessionNotFound with "expired").
// At most 256 sessions are live at once. clientInfo is a label only: the
// token, the user's approval and the grant secret are the security
// inputs.
package mcp
