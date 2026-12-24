package engine

// Phone-width styles of the internal pages (about:history,
// about:bookmarks, about:downloads, about:settings and the other pages
// built on internalCSS): at most 600 CSS px wide (a phone; the pages ask
// for width=device-width with internalViewportMeta) the header wraps,
// links and buttons become touch targets of at least 48 px and the
// bookmarks folder tree turns into a row of chips above the list. Wider
// windows are unchanged.
//
// The rules are appended to internalCSS, before the page-specific styles
// (browseCSS, the downloads page's own rules), so they use ":root body"
// selectors to win over those.

// internalViewportMeta makes an internal page lay out at the device's
// width on a mobile viewport (no effect on desktop windows).
const internalViewportMeta = `<meta name="viewport" content="width=device-width,initial-scale=1">`

const internalMobileCSS = `
@media (max-width:600px){
:root body header{flex-wrap:wrap;gap:4px 12px;padding:8px 12px}
:root body header h1{flex-basis:100%;font-size:20px;line-height:40px}
:root body header nav{display:flex;flex-wrap:wrap}
:root body header nav a{display:block;padding:12px 10px;margin:0;min-height:24px;line-height:24px}
:root body header form{flex:1 1 100%;max-width:none}
:root body header input[type=text],:root body header input[type=search]{font-size:16px;padding:10px 12px;min-height:28px}
:root body header input[type=submit]{min-height:48px;padding:0 14px;font-size:15px}
:root body main{padding:4px 12px 24px}
:root body .row{padding:12px 0;min-height:24px;flex-wrap:wrap}
:root body .row a.t,:root body a.t,:root body span.t{font-size:16px;line-height:24px}
:root body .row .time{width:auto}
:root body .row a.x{padding:12px 8px}
:root body .hrow,:root body .brow{padding:6px 12px;min-height:48px;flex-wrap:wrap}
:root body .hrow .time{width:auto}
:root body .acts{display:flex;flex-wrap:wrap}
:root body .hrow .main,:root body .brow .main{flex:1 1 0;min-width:0;overflow-wrap:anywhere}
:root body .hrow .acts,:root body .brow .acts{flex:1 1 100%;justify-content:flex-end;margin-top:-6px}
:root body main button:not(.link){min-height:44px;padding:0 14px}
:root body .acts a,:root body .acts button.link{display:block;font-size:14px;padding:12px 8px;margin:0;min-height:24px;line-height:24px}
:root body .card h2{flex-wrap:wrap;gap:4px 12px;padding:12px}
:root body .card h2 a{padding:12px 4px}
:root body .bmwrap{display:block}
:root body .tree{width:auto;display:flex;flex-wrap:wrap;gap:6px;padding:8px 12px 0}
:root body .tree a{display:inline-block;padding:12px 14px;border:1px solid #dadce0;border-radius:20px;max-width:100%;box-sizing:border-box;line-height:22px}
:root body .bmmain{padding:4px 12px 24px}
:root body .brow.editing input[name=url]{width:100%;box-sizing:border-box}
:root body .tools,:root body .tools form,:root body .io .line,:root body .filter{flex-wrap:wrap}
:root body .tools input[type=text],:root body .io .line input[type=text]{flex:1 1 100%;max-width:none;font-size:16px;padding:10px 12px}
:root body .tools input[type=submit],:root body .io input[type=submit],:root body .tools button.link{min-height:48px;padding:0 14px}
:root body .pager a{display:block;padding:12px 8px}
:root body .dl{gap:10px;padding:12px 0}
:root body .dl .ic{width:32px;height:40px;line-height:40px}
:root body .dl .nm,:root body .dl button.nm{font-size:16px;line-height:24px}
:root body .dl .acts{display:flex;flex-wrap:wrap;margin-top:2px}
:root body .dl .acts button.link,:root body .dl .acts a{padding:12px 14px 12px 0;margin:0;min-height:24px;line-height:24px}
}
`
