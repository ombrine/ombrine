// Package doh is the browser's DNS over HTTPS client (RFC 8484) and the
// secure DNS policy built on it.
//
// It owns a strict DNS wire-format parser and query builder (BuildQuery,
// ParseMessage), SVCB/HTTPS records (ECH configs, ALPN, address hints),
// the provider presets and custom URL templates (Provider, ParseTemplate),
// and the "secureDNS" preferences section (Prefs: ModeOff, ModeFallback,
// ModeStrict).
//
// Entry points: New builds a Resolver from a Config; the Resolver
// implements netload.Resolver, keeps local and company names on the system
// resolver, falls back to it or fails according to the mode, and reports
// captive portal hints. profile/securedns.go installs one per profile.
// Caching is netload's job, per network partition.
package doh
