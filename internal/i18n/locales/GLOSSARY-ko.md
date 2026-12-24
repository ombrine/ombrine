# Ombrine UI glossary (ko)

Key terms of the Korean interface, so every string uses the same word. The
references are Chrome's and Firefox's Korean (`ko`) localisations; where they
differ, the choice is marked. Change a term here first, then in the catalogs
(`ko/*.json`).

## Style

| | Korean (`ko`) |
|---|---|
| Address & formality | Polite formal style **합쇼체 / 해요체 (합니다 / 하세요)**, following Chrome `ko` ("다시 시작하세요", "저장했습니다", "계속하시겠습니까?"). Concise noun or verb-stem forms for buttons, menus, tabs, and headings ("새 탭", "새로고침", "저장", "닫기"). |
| Capitals | N/A for Hangul. Keep standard casing for untranslated product and technical names (`Ombrine`, `JavaScript`, `HTTPS`, `URL`, `PDF`, `AI`, `MCP`, `GPU`, `VA-API`, `HTML`, `CSV`, `HSTS`, `DNS`, `WebGL`, `Wi-Fi`, `YOLO`). |
| Quotes | Double curly quotes `“…”` matching the English source (straight `"…"` only when quoting literal syntax or matching straight quotes in source). |
| Punctuation | Standard Korean spacing; no space before `:`, `?`, `!`, or `,`; single space on both sides of `·`, `—`, and `–` when used as separators (no spaces for numeric ranges like `1-5` or `{from}–{to}`). |
| Ellipsis | `…` (single character, U+2026) after a label that opens a dialog or further step, matching English. |
| Particles (조사) | Avoid awkward `(을)를` / `(이)가` after dynamic placeholders (`{site}`, `{name}`, `{path}`, …) by restructuring with invariant particles (`에서`, `에`, `의`, `만`), colons, or following Korean classifiers (`{site} 사이트`, `{folder} 폴더`, `{path} 경로`). |
| Numbers & units | `1,234.5` · `50%` · `1.5 MB` (done by the formatter). Explicit unit strings use `B`, `kB`, `MB`, `GB` and `{n}초`, `{n}분`, `{n}시간`. |
| Plurals | CLDR cardinal category `other` only (`{n, plural, other {...}}`). Preserve explicit `=0` / `=1` branches when present in the English source; always include `#` and `other`. |
| Keys | Keep standard English key names used on Korean systems: `Ctrl`, `Shift`, `Alt`, `Esc`, `Enter`, `Delete`, `F7`. |

## Terms

| English | Korean | Notes |
|---|---|---|
| tab / new tab | 탭 / 새 탭 | Chrome & Firefox `ko` |
| window / new window | 창 / 새 창 | Chrome & Firefox `ko` |
| private window | 비공개 창 | Neutral equivalent of Firefox `사생활 보호 창` (Chrome uses `시크릿 창`); fits tight badges (`비공개`) |
| private browsing | 비공개 브라우징 | Matches `비공개 창` |
| regular window | 일반 창 | Contrasts with `비공개 창` |
| bookmark(s) | 북마크 | Chrome & Firefox `ko` |
| bookmarks bar | 북마크 바 | Chrome & Firefox `ko` |
| history | 방문 기록 | Chrome & Firefox `ko` (`다운로드 기록` for download history) |
| downloads | 다운로드 | Chrome & Firefox `ko` |
| settings | 설정 | Chrome & Firefox `ko` |
| address bar | 주소 표시줄 | Chrome & Firefox `ko` |
| toolbar | 도구 모음 | Standard across Korean browser & OS UIs |
| back / forward | 뒤로 / 앞으로 | Chrome & Firefox `ko` |
| reload | 새로고침 | Chrome `ko` |
| stop | 중지 | Chrome & Firefox `ko` |
| home page | 홈페이지 | Chrome `ko` |
| search engine | 검색 엔진 | |
| site / website | 사이트 / 웹사이트 | |
| page | 페이지 | |
| cookies and site data | 쿠키 및 사이트 데이터 | Chrome & Firefox `ko` |
| third-party cookies | 제3자 쿠키 | Contrasts cleanly with `해당 사이트만` (first-party only) |
| first-party only | 해당 사이트만 | Consistent across site settings, JS button, and welcome page |
| permission | 권한 | Chrome & Firefox `ko` |
| allow / block / ask | 허용 / 차단 / 묻기 | |
| pop-ups | 팝업 | Chrome & Firefox `ko` |
| password(s) | 비밀번호 | Chrome & Firefox `ko` |
| primary password | 기본 비밀번호 | Firefox `ko` |
| passphrase | 암호 문구 | Distinct from `비밀번호` (password) |
| passkey | 패스키 | Chrome `ko` |
| autofill | 자동 완성 | Chrome & Firefox `ko` |
| find in page | 페이지에서 찾기 | Chrome & Firefox `ko` |
| zoom | 확대/축소 | `확대` (zoom in), `축소` (zoom out), `실제 크기` (actual size) |
| print / print preview | 인쇄 / 인쇄 미리보기 | Chrome & Firefox `ko` |
| save page as | 페이지를 다른 이름으로 저장 | Chrome `ko` |
| full screen | 전체 화면 | Chrome & Firefox `ko` |
| reader view | 읽기 모드 | Chrome & Firefox `ko` |
| translate | 번역 | Chrome & Firefox `ko` |
| spell check | 맞춤법 검사 | Chrome & Firefox `ko` |
| content blocking | 콘텐츠 차단 | `콘텐츠 차단기` for content blocker |
| ad / tracker | 광고 / 추적기 | |
| secure connection / not secure | 보안 연결 / 안전하지 않음 | Chrome `ko` |
| certificate / CA | 인증서 / 인증 기관 | |
| HTTPS-Only mode | HTTPS 전용 모드 | Firefox `ko` |
| clear browsing data | 인터넷 사용 기록 삭제 | Chrome `ko` |
| cache | 캐시 | |
| notification | 알림 | |
| camera / microphone | 카메라 / 마이크 | |
| location | 위치 | |
| screen sharing | 화면 공유 | |
| assistant (AI) | AI 어시스턴트 | `어시스턴트` when shortened |
| AI agent | AI 에이전트 | `에이전트` when shortened |
| developer tools / inspect | 개발자 도구 / 검사 | Chrome & Firefox `ko` |
| extension | 확장 프로그램 | Chrome `ko` |
| profile | 프로필 | Chrome & Firefox `ko` |
| container | 컨테이너 | Firefox `ko` |
| Memory Saver | 메모리 절약 모드 | Chrome `ko` |
| caret browsing | 캐럿 브라우징 | Chrome & Firefox `ko` |
| telemetry | 원격 측정 | Firefox `ko` |
| phishing / malware | 피싱 / 멀웨어 | |
| system keyring | 시스템 키링 | Cross-platform neutral |
| pin / unpin | 고정 / 고정 해제 | Chrome & Firefox `ko` |
| zap (elements) | 지우기 | Concise for 64 px picker button ("지우기: 이 페이지에서만 숨깁니다.") |
| restart / quit (exit) | 다시 시작 / 종료 | |
| update | 업데이트 | |
| OK / Cancel | 확인 / 취소 | |
| Save / Delete / Remove | 저장 / 삭제 / 제거 | `제거` = take out of a list; `삭제` = destroy data |
| Undo / Redo | 실행 취소 / 다시 실행 | |
| Cut / Copy / Paste | 잘라내기 / 복사 / 붙여넣기 | |
| Select all | 모두 선택 | |
| Open link in new tab | 새 탭에서 링크 열기 | Chrome & Firefox `ko` |
| Copy link address | 링크 주소 복사 | Chrome & Firefox `ko` |
| Show in folder | 폴더에서 보기 | Firefox `ko`; clear and concise |
| Learn more | 자세히 알아보기 | Chrome & Firefox `ko` |
| Try again | 다시 시도 | Chrome & Firefox `ko` |
