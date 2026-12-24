package engine

// internalDarkCSS makes the internal pages (about:history, about:bookmarks,
// about:settings, about:downloads, about:passwords, about:search, error and
// interstitial pages) follow the browser theme: they declare
// color-scheme: light dark, so the UA gives them dark defaults (canvas,
// form controls, scrollbars) when prefers-color-scheme is dark, and these
// rules recolor their own styling. The selectors are prefixed with :root
// so they win over each page's light rules wherever those appear.
// Colors: Material dark surfaces as in Chromium's dark WebUI (text
// contrast >= 7:1, links and status colours >= 4.5:1 on the surfaces).
//
// It also gives every control of these pages a visible keyboard focus
// ring in both themes (the UA's outline:auto is near-black, invisible on
// the dark surfaces).
const internalDarkCSS = `
:root{color-scheme:light dark}
a:focus-visible,button:focus-visible,input:focus-visible,select:focus-visible,textarea:focus-visible,summary:focus-visible{outline:2px solid #1a73e8;outline-offset:2px}
@media (prefers-color-scheme: dark){
:root body{background:#202124;color:#e8eaed}
:root header{background:#292a2d;border-color:#3c4043}
:root a,:root header nav a,:root .row a.t,:root .r a.t,:root .dl .nm,:root .site,:root .dl .acts a,:root a.back{color:#8ab4f8}
:root header nav a[aria-current=page]{color:#e8eaed}
:root .side a{color:#e8eaed}
:root .side a:hover{background:#394457}
:root a:focus-visible,:root button:focus-visible,:root input:focus-visible,:root select:focus-visible,:root textarea:focus-visible,:root summary:focus-visible{outline-color:#8ab4f8}
:root .row,:root .opt,:root table.sites td,:root table.pw td,:root .dl{border-color:#3c4043}
:root table.sites th,:root table.pw th{color:#9aa0a6;border-color:#5f6368}
:root .row .time,:root .note,:root .small,:root .opt .desc,:root h2.group,:root .placeholder,:root footer,:root .tools,:root .dl .st,:root code,:root .day{color:#9aa0a6}
:root .day{color:#bdc1c6}
:root .row .u,:root .r .u,:root .dl .src{color:#81c995}
:root .r .s{color:#bdc1c6}
:root .row a.x,:root .danger,:root .dl .acts a.danger,:root .err,:root .dl .st.err{color:#f28b82}
:root .msg{background:#1e3a2a;border-color:#2e6b45}
:root .warn,:root .dl .wn{background:#3d3120;border-color:#8a6d2b}
:root fieldset,:root section.card,:root .card,:root .box{background:#292a2d;border-color:#3c4043}
:root .box{box-shadow:0 1px 4px rgba(0,0,0,.6)}
:root tr.hl td{background:#3d3a1f}
:root .dl .ic{background:#35363a;border-color:#5f6368;color:#bdc1c6}
:root .bar{background:#3c4043}
:root .bar div{background:#8ab4f8}
:root a.btn{background:#8ab4f8;color:#202124}
:root .dl .nm.off{color:#9aa0a6}
:root .card h2{color:#e8eaed;border-color:#3c4043}
:root .hrow,:root .brow{border-color:#3c4043}
:root .hrow:hover,:root .brow:hover,:root .tree a:hover{background:#35363a}
:root .hrow .time,:root .u,:root .path,:root .path a,:root .crumbs .sep{color:#9aa0a6}
:root a.t,:root .acts a{color:#8ab4f8}
:root a.danger,:root .acts a.danger{color:#f28b82}
:root .filter{background:#1f2a3c;border-color:#394457}
:root .tree a,:root .crumbs a{color:#e8eaed}
:root .tree a.cur{background:#394457;color:#d3e3fd}
:root .ico.fold{background:#9aa0a6}
:root .ico.page{border-color:#9aa0a6}
:root .brow.editing{background:#1f2a3c}
}
`
