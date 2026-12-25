# Profiles, containers and private windows

Your **profile** is the folder where Ombrine keeps your data: cookies,
history, bookmarks, passwords, settings and site storage. **Containers** keep
separate identities inside one profile. **Private windows** keep nothing at
all.

## Find your profile folder

| System | Profile | Disk cache |
|---|---|---|
| Linux and BSD | `~/.local/share/ombrine/profile` (or `$XDG_DATA_HOME/ombrine/profile`) | `~/.cache/ombrine/cache` (or `$XDG_CACHE_HOME/ombrine/cache`) |
| macOS | `~/Library/Application Support/Ombrine/profile` | `~/Library/Caches/Ombrine/cache` |
| Windows | `%LOCALAPPDATA%\Ombrine\User Data` | `%LOCALAPPDATA%\Ombrine\Cache` |

**Settings › You and your data › Your profile** shows the folder in use, and
so does `about:version`. `ombrine -help` prints the default location.

Profiles from older versions, named `browser-go`, are moved to the new
location automatically.

What the folder holds, in brief: `cookies.json`, `history.jsonl`,
`bookmarks.json`, `prefs.json` (settings and per-site settings),
`session.json` (open tabs), `passwords.vault` (encrypted passwords,
addresses and passkeys), `localstorage/` and `storage/` (site data),
`contentblock/` (filter lists and My filters), `Dictionaries/` (spelling) and
`containers/`. Files are readable only by you. [Privacy statement](privacy.md)
has the full list.

Only one Ombrine can use a profile at a time. If you start it again with
the same profile while it's running, the second launch hands its links to
the running window (or opens a new window there) and quits, as Chrome
does. Only if the running Ombrine doesn't answer (it's closing, or has
crashed) does the new one open a temporary private session, which saves
nothing. A bar then says "Your profile is in use by another Ombrine
window", with **Try again** (which switches to your profile once it's
free) and **Continue in a temporary session**. See
[Command line](command-line.md) for the details.

## Use another profile folder

Start Ombrine with `-profile` and a folder:

```sh
ombrine -profile ~/ombrine-work
```

The folder is created if it doesn't exist. Its disk cache is kept inside it,
in `cache/`. Use separate folders for completely separate setups, for
example one for work and one for home. Each one has its own settings,
passwords and bookmarks, and you can run them side by side.

To run without a profile at all, use `-private` (see below).

## Use containers

A container is a separate identity inside your profile, as in Firefox's
Multi-Account Containers. Container tabs keep cookies, site data, cached
files, permissions and logins apart. A site can't tell that a Work tab and a
Shopping tab belong to the same person. You can be signed in to two accounts
of the same site at once, one in each container.

Four containers come ready: **Personal**, **Work**, **Shopping** and
**Banking**. Each has a color.

### What a container keeps apart, and what it shares

| Kept separate in each container | Shared with the rest of the profile |
|---|---|
| Cookies | History |
| Site storage (localStorage, IndexedDB, caches) | Bookmarks |
| The HTTP cache | Settings and per-site settings |
| DNS and connection state | Download history |
| Learned HTTPS-only (HSTS) sites | Saved passwords and addresses |
| Camera, microphone and other permission decisions | |
| Passkeys | |

Saved passwords are shared: Ombrine offers them in every container, and you
choose which account to fill.

### Open a container tab

- Right-click the **new tab** button (**+**) and choose **New container tab ▸**.
- Right-click a link and choose **Open link in container ▸**.
- Right-click a tab and choose **Reopen in container ▸** (this opens a new
  tab and closes the old one).

A container tab has a stripe in the container's color at its top, and the
toolbar shows the container's name. Links and pop-ups opened from a container
tab stay in that container.

### Always open a site in a container

Right-click a container tab and choose **Always open example.com in ▸**,
then a container. From then on, the site opens in that container when you
type it in the address bar or open it in a new tab from a page.

### Manage containers

![Containers settings](images/containers-settings.png)

Open **Settings › Privacy and security › Containers** (or **Manage
containers…** in the container menus):

- Rename a container or change its color, then click **Save**.
- **Clear data** deletes the container's cookies, site data, cache and
  permissions.
- **Remove** deletes the container and its data, and closes its tabs.
- **Add container** creates a new one (up to 32).
- **Sites that always open in a container** lists the assignments, each with
  a **Remove** button. You can add one here too.

Clearing cookies in **Clear browsing data** also clears them in every
container.

## Private windows or containers?

Open a **private window** with **Ctrl+Shift+N** (**⇧⌘N** on macOS) or
☰ › **New private window**. The toolbar says "Private window".

| | Private window | Container tab |
|---|---|---|
| Purpose | Leave no trace | Keep identities apart |
| History, cookies, cache, site data | Kept in memory, deleted when the last private window closes | Kept on disk, per container |
| Open tabs restored at the next start | No | Yes |
| Bookmarks | Your regular bookmarks; new ones are saved | Shared |
| Saved passwords | Filled from your regular profile; a password you choose to save goes to your regular profile | Shared |
| Permission decisions, JavaScript choices | Forgotten when the window closes | Kept |
| Downloaded files | Stay on disk (the download list doesn't) | Stay on disk |
| Containers | Not available | |

All private windows of one run share the same temporary profile. Their
settings are your regular ones: Settings opened in a private window shows
and changes your regular settings, and private windows follow the changes at
once. Permissions and site choices made while browsing privately are
forgotten. A passkey you create in a private window is saved with your
regular passwords, and the AI assistant is off in private windows unless you
allow it. With `-private` there is no regular profile: settings changes last
until the browser closes.

A private window hides your browsing from other people who use your
computer. It doesn't hide it from the sites you visit, your network, or your
employer.

On Android, Ombrine uses a single window, so private browsing opens as
**private tabs** alongside regular tabs (choose **New private tab** in the
☰ menu or the tab switcher). All open private tabs share one in-memory
private session that is dropped when the last private tab closes, and
Android blocks screenshots while a private tab is on screen.

### Always open private windows

Tick **Always open private windows** in **Settings › Privacy and security ›
Private browsing** (off by default). Ombrine then starts in a private window,
and new windows (Ctrl+N) and links from other apps open private too.
☰ › **New regular window** still opens your regular profile.

### Run with no profile at all

`ombrine -private` starts a run where every window is private and nothing is
written to disk. Such a run has no access to your regular profile: no
bookmarks and no saved passwords.

## Back up and restore a profile

![Back up and restore settings](images/profile-backup.png)

A backup is one file, encrypted with a passphrase, that holds your data. Use
it to move to another computer or to keep a copy. Nothing is uploaded.

### Make a backup

1. Open **Settings › You and your data › Back up and restore**.
2. Tick what to include:
   - **Bookmarks**
   - **History** (off by default; it makes the file larger)
   - **Passwords, passkeys and addresses** (unlock your passwords first if
     you use a primary password)
   - **Settings and site settings** (including remembered JavaScript
     choices, site permissions and the chosen filter lists)
   - **My filters and site styles**
   - **Containers** (their names, colors and site assignments, but not their
     cookies or data)
3. Type a **Passphrase** of at least 8 characters, twice.
4. Click **Export to the download folder**.

The file is named like `ombrine-profile_2026_12_23.bgprofile`. Cookies, site
storage, the cache and open tabs are never included.

The file is encrypted with AES-256-GCM, with a key derived from your
passphrase (PBKDF2-HMAC-SHA256). Without the passphrase it can't be read, and
the passphrase can't be recovered.

### Restore a backup

1. In **Back up and restore**, under **Import a backup**, type the path of
   the **Backup file** and its **Passphrase**.
2. Click **Open backup…**. Ombrine shows what the file holds.
3. Tick what to import, then choose how:
   - **Add to this profile** keeps what you have. Bookmarks, history,
     passwords and filters are added; for a password saved in both, the
     newer one is kept.
   - **Replace the chosen parts of this profile.**
4. Click **Import**.

In both cases, the backup's settings replace your current ones (your
download folder is kept).

To bring bookmarks from another browser, export them as an HTML file there
and import it on the Bookmarks page (`about:bookmarks`). For passwords, use
the CSV import on the Passwords page: see [Passwords](passwords.md).

### Back up the folder directly

You can also copy the whole profile folder while Ombrine is closed. Keep such
a copy safe: unlike a backup file, it isn't encrypted as a whole, and it
contains your cookies.
