# Ombrine UI glossary (de)

Key terms of the German interface, so every string uses the same word. The
references are Firefox's `de` and Chrome's `de` localisations; where they
differ, the choice is marked. Change a term here first, then in the catalogs
(`de/*.json`).

## Style

| | German (`de`) |
|---|---|
| Address | formal **Sie** ("Starten Sie Ombrine neu…", "Möchten Sie…?") only where a sentence addresses the user; prefer concise impersonal/infinitive UI style for labels, buttons, menus and short instructions ("Neuer Tab", "Seite speichern unter…", "Für diese Website erlauben"), as Firefox `de` does |
| Capitals | standard German orthography: nouns and sentence beginnings capitalised, no English Title Case ("Neuer Tab", "Website-Einstellungen") |
| Compounds | closed or hyphenated per Duden/Firefox `de` ("Browserdaten", "Website-Einstellungen", "Nur-HTTPS-Modus", "KI-Assistent", "API-Schlüssel") |
| Quotes | German typographic double quotes **„…“** (U+201E / U+201C), e.g. `„{q}“` |
| : ; ! ? | no space before punctuation |
| Ellipsis | **…** (U+2026, one character, no leading space) after labels that open a dialog |
| Numbers | `1.234,5` · `50 %` · `1,5 MB` (done by the formatter; explicit unit strings use `B`, `kB`, `MB`, `GB`) |
| Keys | `Strg` (Ctrl), `Umschalt` (Shift), `Alt`, `Entf` (Delete), `Eingabetaste` (Enter), `Esc`; shortcut letters unchanged (`Strg+Umschalt+D`, `Strg+Umschalt+S`, `Strg+Umschalt+I`, `Alt+F`) |
| Plurals | CLDR German cardinal categories `one` and `other`, plus any explicit `=0` / `=1` branch present in the English source |

## Terms

| English | German | Notes |
|---|---|---|
| tab / new tab | Tab / Neuer Tab | Firefox & Chrome |
| window / new window | Fenster / Neues Fenster | |
| private window | Privates Fenster | Firefox (`de`); Chrome uses "Inkognitofenster" |
| private browsing | Privater Modus | Firefox (`de`) |
| regular window | Normales Fenster | |
| bookmark(s) | Lesezeichen | Firefox & Chrome (invariant singular/plural) |
| bookmarks bar | Lesezeichenleiste | Chrome (`de`); Firefox uses "Lesezeichen-Symbolleiste" |
| history | Verlauf | Chrome/Safari/Edge (`de`); Firefox uses "Chronik" |
| downloads | Downloads | |
| settings | Einstellungen | Firefox & Chrome |
| address bar | Adressleiste | |
| toolbar | Symbolleiste | |
| tab strip | Tab-Leiste | |
| back / forward | Zurück / Vorwärts | |
| reload | Neu laden | |
| stop | Stopp / Stoppen | "Stopp" for loading button; "Stoppen" for active process/agent |
| home page | Startseite | |
| search engine | Suchmaschine | |
| site / website | Website | "Webseite" for web page, "Seite" for page |
| site settings | Website-Einstellungen | |
| cookies and site data | Cookies und Website-Daten | |
| third-party cookies | Drittanbieter-Cookies | |
| first-party only | Nur Erstanbieter | counterpart to "Drittanbieter" |
| permission | Berechtigung | |
| allow / block / ask | Erlauben / Blockieren / Fragen | Firefox (`de`); Chrome uses "Zulassen" |
| pop-ups | Pop-ups | |
| password(s) / primary password | Passwort / Passwörter / Hauptpasswort | Firefox (`de`) |
| passkey(s) | Passkey / Passkeys | Firefox & Chrome (`de`) |
| find in page | Auf Seite suchen | |
| zoom | Zoom | |
| print / print preview | Drucken / Druckvorschau | |
| save page as | Seite speichern unter | |
| full screen | Vollbild / Vollbildmodus | |
| reader view | Leseansicht | Firefox (`de`) |
| translate | Übersetzen | |
| spell check | Rechtschreibprüfung | |
| content blocking / content blocker | Inhaltsblockierung / Inhaltsblocker | |
| ad / tracker | Werbung / Tracker | |
| zap / zap elements | Ausblenden / Elemente ausblenden | temporary per-page hide, contrasted with permanent "Blockieren" |
| secure connection / not secure | Sichere Verbindung / Nicht sicher | |
| certificate / certificate authority | Zertifikat / Zertifizierungsstelle | |
| HTTPS-Only mode | Nur-HTTPS-Modus | Firefox (`de`) |
| secure DNS | Sicheres DNS | |
| clear browsing data | Browserdaten löschen | |
| cache | Cache | |
| notification | Benachrichtigung | |
| camera / microphone | Kamera / Mikrofon | |
| screen sharing | Bildschirm teilen / Freigabe | |
| AI assistant / AI agent | KI-Assistent / KI-Agent | |
| developer tools / inspect | Entwicklerwerkzeuge / Untersuchen | |
| container | Container | Firefox Multi-Account Containers (`de`) |
| Memory Saver | Arbeitsspeicher-Sparmodus | Chrome (`de`) |
| caret browsing | Caret-Browsing | Firefox (`de`) |
| keyring | Schlüsselbund | |
| profile | Profil | |
| restart / quit (exit) | Neu starten / Beenden | |
| update | Update / Aktualisieren | "Update" for browser release; "Aktualisieren" for action |
| OK / Cancel | OK / Abbrechen | |
| Save / Delete / Remove | Speichern / Löschen / Entfernen | Entfernen = take out of a list; Löschen = destroy data |
| Discard | Verwerfen | |
| Pin / Unpin (tab) | Tab anheften / Tab ablösen | Firefox (`de`) |
| Undo / Redo | Rückgängig / Wiederholen | |
| Cut / Copy / Paste | Ausschneiden / Kopieren / Einfügen | |
| Select all | Alles auswählen | |
| Open link in new tab | Link in neuem Tab öffnen | |
| Copy link address | Link-Adresse kopieren | |
| Show in folder | Im Ordner anzeigen | |
| Learn more | Weitere Informationen | |
| Try again | Erneut versuchen | |
