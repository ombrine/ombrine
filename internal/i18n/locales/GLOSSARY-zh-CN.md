# Ombrine UI glossary (zh-CN)

Key terms of the interface for Simplified Chinese (mainland China), so every string uses the same word. The references are Chrome's and Firefox's `zh-CN` localisations; where they differ, the choice is marked. Change a term here first, then in the catalogs (`zh-CN/*.json`).

## Style

| | Simplified Chinese (`zh-CN`) |
|---|---|
| Address | polite **您** in explanatory text and prompts（“您当前处于隐私窗口”、“重启 Ombrine…”）；direct concise verbs without subject in buttons and menus（“重新加载”、“清除数据”） |
| Punctuation | full-width punctuation in Chinese sentences：`，` `。` `：` `；` `？` `！` `、` `（` `）`（file filter globs keep ASCII `(*.*)`） |
| Quotes | Chinese curly double quotes `“…”`（e.g. `删除文件夹“{name}”？`） |
| Spacing | no spaces between Chinese characters and numbers or numeric placeholders（`15分钟`、`过去24小时`、`#个标签页`）；spaces between Chinese and Latin words or non-numeric placeholders unless adjacent to full-width punctuation |
| Ellipsis | `…`（single character）after a label that opens a dialog or submenu action |
| Numbers | `1,234.5` · `50%` · `1.5 MB`（formatted by the formatter; byte units stay in English: `B`、`kB`、`MB`、`GB`） |
| Keys | `Ctrl`、`Shift`、`Alt`、`Delete`、`Enter`、`Esc`（English key names kept per mainland China convention; shortcut letters unchanged） |

## Terms

| English | Simplified Chinese (`zh-CN`) | Notes |
|---|---|---|
| tab / new tab | 标签页 / 新标签页 | |
| tab group | 标签页组 | Chrome zh-CN（“将标签页添加到组”、“取消分组”） |
| window / new window | 窗口 / 新窗口 | |
| private window / regular window | 隐私窗口 / 普通窗口 | Firefox zh-CN（matches "Private" rather than Chrome's "无痕"） |
| private browsing | 隐私浏览 | |
| bookmark(s) | 书签 | Chrome & Firefox zh-CN |
| bookmarks bar | 书签栏 | |
| history | 历史记录 | |
| downloads | 下载内容 | Chrome zh-CN（menu/page title; verb/count uses 下载） |
| settings | 设置 | |
| address bar | 地址栏 | |
| toolbar | 工具栏 | |
| back / forward | 后退 / 前进 | Dialog Back = 返回 |
| reload | 重新加载 | |
| stop | 停止 | |
| home page | 主页 | |
| search engine | 搜索引擎 | |
| site / website | 网站 | |
| page / web page | 页面 / 网页 | |
| cookies and site data | Cookie 和网站数据 | Keep `Cookie` in English, singular form in Chinese |
| third-party cookies | 第三方 Cookie | |
| permission | 权限 | |
| allow / block / ask | 允许 / 阻止 / 询问 | Ads/trackers/content blocking uses 拦截 |
| pop-ups | 弹出式窗口 | |
| password(s) / primary password | 密码 / 主密码 | Firefox zh-CN for Primary password |
| passkey | 通行密钥 | Chrome & Firefox zh-CN |
| passphrase | 密码短语 | |
| find in page | 在页面中查找 | |
| zoom | 缩放 | |
| print / print preview | 打印 / 打印预览 | |
| save page as | 网页另存为 | |
| full screen | 全屏 | |
| reader view | 阅读模式 | |
| translate | 翻译 | |
| spell check | 拼写检查 | |
| content blocking | 内容拦截 | |
| ad / tracker | 广告 / 跟踪器 | |
| first-party only | 仅限第一方 | |
| secure connection / not secure | 安全连接 / 不安全 | |
| certificate / certificate authority | 证书 / 证书颁发机构 | |
| HTTPS-Only mode | 纯 HTTPS 模式 | Firefox zh-CN |
| Secure DNS | 安全 DNS | Chrome zh-CN |
| clear browsing data | 清除浏览数据 | |
| cache | 缓存 | |
| notification | 通知 | |
| camera / microphone | 摄像头 / 麦克风 | |
| screen sharing | 屏幕共享 | |
| AI assistant / AI agent | AI 助手 / AI 智能体 | 智能体 avoids ambiguity with network 代理（proxy） |
| container | 容器 | Firefox zh-CN（容器标签页） |
| Memory Saver | 内存节省程序 | Chrome zh-CN |
| caret browsing | 光标浏览 | |
| developer tools / inspect | 开发者工具 / 检查 | |
| profile | 配置文件 | |
| restart / quit (exit) | 重启 / 退出 | |
| OK / Cancel | 确定 / 取消 | |
| Save / Delete / Remove | 保存 / 删除 / 移除 | Remove = 移除（take out of a list）; Delete = 删除（destroy data） |
| Undo / Redo | 撤销 / 重做 | |
| Cut / Copy / Paste | 剪切 / 复制 / 粘贴 | |
| Select all | 全选 | |
| Open link in new tab | 在新标签页中打开链接 | |
| Copy link address | 复制链接地址 | |
| Show in folder | 在文件夹中显示 | |
| Learn more | 了解详情 | |
| Try again | 重试 | |
| token (auth / LLM) | 令牌 / token | 令牌 for access/Bearer tokens; `token` for LLM token counts |
