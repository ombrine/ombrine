# Passwords and passkeys

Ombrine has a built-in password manager. It offers to save the passwords you
type, fills them when you ask, and keeps passkeys. Everything stays on your
computer: there is no sync. To move your passwords to another computer, use
an
[encrypted profile backup](profiles-containers.md#back-up-and-restore-a-profile)
or the CSV export below.

Saving is on by default. Turn it off in **Settings › You and your data ›
Autofill and passwords** with **Offer to save passwords**.

## Open the Passwords page

Type `about:passwords` in the address bar, or use one of these links:

- **Manage passwords** in **Settings › You and your data › Autofill and
  passwords**;
- **Manage passwords…** at the bottom of the suggestions under a sign-in
  field;
- **Manage…** in the key bubble of the address bar.

The page links to **Passkeys** (`about:passkeys`) and **Addresses**
(`about:addresses`).

![The Passwords page](images/passwords-page.png)

## Choose how passwords are protected

Saved passwords, passkeys and addresses are kept in one encrypted file in
your profile, `passwords.vault`. The file is encrypted with AES-256-GCM. Its
key is protected in one of three ways:

- **The system keyring** (the default when there is one): the Secret Service
  on Linux (for example GNOME Keyring, KWallet or KeePassXC), DPAPI on
  Windows, or the Keychain on macOS. You don't need to set anything up.
  The keyring protects the file against other users and against copies of
  your profile, but any program running as you can ask the keyring for the
  key.
- **A primary password.** You type it once per session to unlock your
  passwords. Its key is derived with PBKDF2-HMAC-SHA256 (600,000 rounds).
  This also protects against other programs running as you, as long as the
  vault is locked.
- **No encryption.** Offered only when there is no keyring, after you
  confirm. The file is then protected only by its file permissions.

The Passwords page says which one is in use ("protected by …").

### Set a primary password

Without a keyring, the Passwords page shows **Protect your saved
passwords**. Choose **Use a primary password** (recommended), type it twice
(at least 8 characters) and click **Set primary password**. Or choose
**Store without encryption**, tick **I understand that my passwords will not
be encrypted** and confirm.

With a keyring, you can still set a primary password: use the **Primary
password** card on the Passwords page.

The primary password can't be recovered. If you forget it, **Reset saved
passwords…** (under "Forgot the primary password or lost the keyring?")
deletes all saved passwords, never-save sites and addresses. The old file is
kept as `passwords.vault.bad`.

### Change or remove the primary password

On the Passwords page, type the new password in the **Primary password**
card and click **Change…**. Leave it empty to remove the primary password
(this needs a system keyring). Ombrine then asks for your current primary
password in its own prompt.

### Unlock and lock

With a primary password, your passwords stay locked until you unlock them
once per session. Ombrine asks when you need them: from the suggestions
under a sign-in field ("Saved passwords are locked"), from the save bubble,
from the Passwords page (**Unlock…**), or when a site wants a passkey.

Click **Lock saved passwords now** on the Passwords page to lock them again.
There is no automatic lock after a delay. After 5 wrong passwords in a row
the prompt stops asking.

### Why prompts hang from the toolbar

![The save bubble under the address bar](images/passwords-save-bubble.png)

A web page can draw anything inside its own area, including a perfect copy
of a password prompt. So Ombrine never asks for your primary password inside
a page, not even on `about:passwords`. Every prompt that handles a password
(unlock, save, passkeys and HTTP sign-in) hangs from the address bar and
overlaps the toolbar, where pages can never draw. It points at the site
icon, shows the site in an address-bar style box, and dims and freezes the
page underneath, so an animation can't imitate or move it.

If something inside a page asks for your primary password, it is fake.

## Save a password

When you sign in to a site, a bubble under the address bar asks **Save
password?** for that site. You can correct the **Username**, show the
**Password** with the eye button, then:

- **Save** saves it;
- **Never** never offers to save on this site again;
- **Esc** (or a click elsewhere) means "not now": the offer stays behind the
  key icon in the address bar until you leave the site.

If the site already has a saved password for that username, the bubble asks
**Update password?** with **Update** and **Not now**.

Ombrine only offers passwords that you typed (or that it filled), never
values written by a script. If the sign-in fails and the site shows the
password field again, no offer appears.

The bubble doesn't take your keyboard when it opens, so you can keep typing
in the page. Its buttons ignore clicks for half a second after it appears.

Sites you chose **Never** for are listed under **Never saved** on the
Passwords page, each with a **Remove** link.

## Fill a password

Nothing is filled when a page loads. To fill:

1. Click a sign-in field (or press the Down arrow in it).
2. Choose an account from the list. Each row shows the username, or "(no
   username)".

Ombrine fills only the visible username and password fields. The rules
protect you from pages that try to collect passwords:

- Passwords fill only on the exact site they were saved for. Logins from
  other subdomains of the same site, and HTTP logins on the HTTPS version of
  the site, are listed with their site name but never picked automatically.
  An HTTPS password is never offered to an HTTP page.
- Filling works only in the main page, never in frames, and never on
  `file:` pages.
- Hidden, transparent, tiny or covered fields are never filled.
- The list must have been shown, uncovered, for half a second before you
  can pick from it.
- One-time code fields are never filled or saved.

### Generate a strong password

On a field for a new password, the suggestion list offers **Use a strong
password** with a generated password: 15 letters and digits by default,
following the site's rules when it states them. A generated password is
saved as a new login. It never replaces a saved one without the **Update
password?** bubble.

## Manage saved passwords

On the Passwords page you can:

- **Search passwords** by site or username.
- **Edit** a login: change its username or password.
- **Delete** a login, after confirming.
- **Add a password** by hand.
- **Show passwords**: tick **Show my saved passwords on this screen** and
  click **Show passwords**. With a primary password, you are asked for it
  first. The page has no copy button; select the text to copy it.

## Import passwords from a CSV file

You can import the CSV file that Chrome, Firefox and most password managers
export.

1. Export your passwords from the other browser or manager as CSV.
2. On the Passwords page, find **Import passwords** and type the full path
   of the file in **File** (there is no file picker).
3. Tick **Replace saved passwords that differ** if the file should win over
   your saved passwords.
4. Click **Import**.

The file must have a header line. Ombrine reads Chrome's format
(`name,url,username,password,note`) and recognizes the usual column names of
other managers (`login_uri`, `website`, `login_username`, `login_password`,
and more). The URL and password columns are required. Only `http` and
`https` addresses are imported, and the file can hold up to 10,000 rows
(8 MiB).

The message lists how many logins were imported, replaced or already saved,
and why any line was skipped.

**Delete the CSV file after importing**: it holds your passwords in plain
text.

## Export passwords to a CSV file

1. On the Passwords page, find **Export passwords**.
2. In **Save as**, keep the suggested path (`ombrine-passwords.csv` in your
   Downloads folder) or type another one ending in `.csv`.
3. Tick **I understand that the file is not protected** and click
   **Export**. With a primary password, you are asked for it first.

The file uses Chrome's format, `name,url,username,password,note`, and is
readable only by you. Ombrine never overwrites an existing file. Delete the
file when you no longer need it: anyone who can read it sees your passwords.

## Passwords from 1Password and other apps on an iPhone or iPad

On iOS, Ombrine works with the system's AutoFill. Tap a user name or
password field, then **Passwords** above the keyboard, and pick a login:
Ombrine fills both fields. The logins come from the apps you turned on in
iOS Settings › General › AutoFill & Passwords.

iOS shows a login directly above the keyboard only for browsers that Apple
approved, so here you always pick it from the list.

## Use passkeys

A passkey lets you sign in to a site without a password. Ombrine has a
built-in software authenticator: passkeys are kept in the same encrypted
file as your passwords, on this computer only.

- **Create a passkey:** when a site offers one, Ombrine asks **Create a
  passkey** for the account. Click **Create**.
- **Sign in:** when a site asks for a passkey, choose the account in **Sign
  in with a passkey** and click **Sign in**. Passkeys also appear in the
  suggestions under a sign-in field, as "Passkey · site".

Your primary password is the only way Ombrine can confirm it's you. Sites
that require that check work only if you set a primary password; sites that
merely prefer it get a passkey without one. Windows Hello and Touch ID are
not used.

The **Passkeys** page (`about:passkeys`) lists your passkeys by site, with
their creation and last-use dates. You can **Rename** or **Delete** them.
Deleting a passkey here doesn't remove it from the site's account settings:
remove it there too.

Passkeys are separate in each [container](profiles-containers.md). A private
window opened from a regular window uses your regular profile's vault (a
passkey you create there is saved in your regular profile); a run started
with `-private` has no vault, so passkeys aren't available there.

Limits:

- USB and NFC security keys aren't supported yet. Neither is signing in with
  a passkey on your phone (the QR code flow).
- Passkeys can't be exported or imported on their own; an encrypted profile
  backup includes them.
- Sites must use HTTPS and a domain name (not an IP address); `localhost`
  works over HTTP.

## Sign in to a site that asks with a browser dialog

Some sites and proxies ask for a username and password with a browser
dialog (HTTP authentication) instead of a form. Ombrine shows **Sign in** (or
**Sign in to the proxy**) under the address bar:

- The site's address is shown at the top, in an address-bar style box.
- The site's own message, if any, is quoted as "Message from the site".
- On an unencrypted connection, a warning says your password may be sent
  unencrypted.

Type your **Username** and **Password** and click **Sign in**. If a login is
saved for the site, it is filled in. After the site accepts it, Ombrine offers
to save or update it. Proxy passwords are never saved.

The login is kept in memory for the session. A site that keeps asking gets
at most a few prompts a minute; after you click **Cancel**, it can't ask
again for 20 seconds.

## Private windows

A private window opened from a regular window uses your regular profile's
vault: saved passwords and passkeys fill there, and a password or passkey
you choose to save there goes to your regular profile. A run started with
`-private` has no password or passkey store at all.
