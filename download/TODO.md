
## From contentblock (phishing and malware lists)

- A download refused by the threat lists fails with
  net::ERR_BLOCKED_BY_CLIENT like any blocked request (netload refuses
  `Request.Download` fetches to listed hosts; the engine refuses
  navigations that become downloads and logs to the console). The
  downloads UI could say "Blocked: the site is on a malware list" using
  `contentblock.Service.ThreatFor(url)`.
- Request.Loader (the initiating tab's profile, e.g. a container) is not
  persisted: a download restored at the next start resumes or retries
  with Config.Loader (the main profile's cookies). Persist the
  container id and resolve its loader on restore.
- Android (from android-lead): finishing a download calls link(2) first
  (target.go linkFile). The app sandbox denies it (SELinux "avc: denied
  { link }" in logcat for each download), and the renameat2 fallback
  then succeeds. On GOOS=android, or when internal/androidenv.Active(),
  try moveNoReplace (renameat2 RENAME_NOREPLACE) first so the log stays
  clean.
