# Ombrine UI glossary (ja)

Key terms of the interface, so every string uses the same word. The
references are Chrome's and Firefox's Japanese (`ja`) localisations; where
they differ, the choice is marked.

## Style

| | Japanese (`ja`) |
|---|---|
| Tone / Politeness | Polite form (**です・ます調**) for full sentences, descriptions, notices and prompts; concise noun phrases or plain verb phrases for buttons, menu items and labels (as Chrome `ja`) |
| Punctuation | Full-width Japanese punctuation: `。` `、` `：` `？` `（…）` `「…」`. No space around full-width punctuation |
| Spacing | Half-width space between Japanese text and ASCII words, numbers or placeholders (except adjacent to full-width punctuation), following Google's Japanese UI style (e.g. `サードパーティ Cookie`, `{site} の設定`, `15 分間`) |
| Quotes | Corner brackets `「…」` |
| Parentheses | Full-width `（…）` for Japanese parentheticals; half-width `(...)` kept for pure ASCII technical tokens and shortcuts such as `(MCP)`, `(GPU)`, `(*.*)`, `(.mhtml)`, `({key})` |
| Ellipsis | `…` (U+2026, one character) after labels that open a dialog |
| Plurals | CLDR Japanese cardinal category `other` only (keeping any explicit `=0` or `=1` branch present in English) |
| Keys | Keep standard English key names as used in Japanese Chrome/Firefox: `Ctrl`, `Shift`, `Alt`, `Esc`, `Enter` |
| Product / Protocol names | Keep untranslated: `Ombrine`, `Chrome`, `Firefox`, `Safari`, `Edge`, `JavaScript`, `WebGL`, `WebRTC`, `VA-API`, `MCP`, `HTTP`, `HTTPS`, `HSTS`, `DNS`, `PDF`, `CSS`, `HTML`, `CSV`, `PEM`, `SHA-256`, `Cookie`, `YOLO` |
| Katakana long vowels | Consistent modern Chrome `ja` forms: `ブラウザ`, `フォルダ`, `サーバー`, `プロバイダ`, `コンピュータ`, `ユーザー`, `フィルター`, `トラッカー`, `ブロッカー`, `コンテナ`, `プリンタ`, `ヘッダー`, `フッター` |

## Terms

| English | Japanese | Notes |
|---|---|---|
| tab / new tab | タブ / 新しいタブ | Chrome / Firefox |
| window / new window | ウィンドウ / 新しいウィンドウ | Chrome / Firefox |
| private window | プライベートウィンドウ | Firefox (`ja`); Ombrine uses "private" rather than Chrome's "シークレット" |
| private browsing | プライベートブラウジング | Firefox |
| regular window / regular profile | 通常ウィンドウ / 通常プロファイル | |
| bookmark(s) | ブックマーク | Chrome / Firefox |
| bookmarks bar | ブックマークバー | Chrome |
| history | 履歴 | Chrome / Firefox |
| downloads | ダウンロード | Chrome / Firefox |
| settings | 設定 | Chrome / Firefox |
| address bar | アドレスバー | Chrome / Firefox |
| toolbar | ツールバー | Chrome / Firefox |
| back / forward | 戻る / 進む | Chrome / Firefox |
| reload | 再読み込み | Chrome / Firefox |
| stop | 中止 / 停止 | 中止 for page loading; 停止 for AI agent / screen sharing |
| home page | ホームページ | Chrome / Firefox |
| search engine | 検索エンジン | Chrome / Firefox |
| site / website | サイト / ウェブサイト | Chrome / Firefox |
| page / web page | ページ / ウェブページ | Chrome / Firefox |
| cookies and site data | Cookie とサイトデータ | Chrome / Firefox keep `Cookie` in Latin script |
| third-party cookies | サードパーティ Cookie | Chrome / Firefox |
| permission | 権限 | Chrome (`権限`; Firefox uses `許可設定`) |
| allow / block / ask | 許可 / ブロック / 確認 | Chrome |
| pop-ups | ポップアップ | Chrome / Firefox |
| password(s) | パスワード | Chrome / Firefox |
| primary password | プライマリパスワード | Firefox |
| passkey | パスキー | Chrome / Firefox |
| autofill | 自動入力 | Chrome / Firefox |
| find in page | ページ内検索 | Chrome / Firefox |
| zoom / zoom in / zoom out | ズーム / 拡大 / 縮小 | Chrome / Firefox |
| print / print preview | 印刷 / 印刷プレビュー | Chrome / Firefox |
| save page as | 名前を付けてページを保存 | Chrome / Firefox |
| full screen | 全画面表示 | Chrome / Firefox |
| reader view | リーダービュー | Firefox |
| translate | 翻訳 | Chrome / Firefox |
| spell check | スペルチェック | Chrome / Firefox |
| content blocking / blocker | コンテンツブロック / コンテンツブロッカー | Firefox |
| ad / tracker | 広告 / トラッカー | Chrome / Firefox |
| secure connection / not secure | 保護された通信 / 保護されていない通信 | Chrome |
| certificate / certificate authority | 証明書 / 認証局 | Chrome / Firefox |
| HTTPS-Only mode | HTTPS-Only モード | Firefox |
| secure DNS | セキュア DNS | Chrome |
| phishing and malware | フィッシングおよびマルウェア | Chrome |
| clear browsing data | 閲覧履歴データを削除 | Chrome |
| cache | キャッシュ | Chrome / Firefox |
| notification | 通知 | Chrome / Firefox |
| camera / microphone | カメラ / マイク | Chrome / Firefox |
| location | 位置情報 | Chrome / Firefox |
| screen sharing | 画面共有 | Chrome / Firefox |
| AI assistant / AI agent | AI アシスタント / AI エージェント | |
| developer tools / inspect | デベロッパーツール / 検証 | Chrome |
| extension | 拡張機能 | Chrome / Firefox |
| profile | プロファイル | Chrome / Firefox |
| container / container tab | コンテナ / コンテナタブ | Firefox |
| first-party only | ファーストパーティのみ | Standard Japanese web terminology |
| Memory Saver | メモリセーバー | Chrome |
| caret browsing | キャレットブラウジング | Chrome / Firefox |
| restart / quit (exit) | 再起動 / 終了 | Chrome / Firefox |
| update | 更新 / アップデート | 更新 for data/passwords; アップデート for browser versions |
| OK / Cancel | OK / キャンセル | Chrome / Firefox |
| Save / Delete / Remove | 保存 / 削除 / 削除 | Chrome `ja` uses 削除 for both Delete and Remove (解除 / リストから削除 where disambiguation helps) |
| Undo / Redo | 元に戻す / やり直し | Chrome / Firefox |
| Cut / Copy / Paste | 切り取り / コピー / 貼り付け | Chrome / Firefox |
| Select all | すべて選択 | Chrome / Firefox |
| Open link in new tab | 新しいタブでリンクを開く | Chrome |
| Copy link address | リンクのアドレスをコピー | Chrome |
| Show in folder | フォルダで表示 | Chrome |
| Learn more | 詳細 | Chrome |
| Try again | 再試行 | Chrome |
