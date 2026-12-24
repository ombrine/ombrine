package assistant

import (
	"sort"
	"strconv"
	"strings"
)

// Text is a user-facing text of an Action (its title, lead, lines,
// warning, detail) as a message key and arguments, so that a UI can show
// it in its own language. The English form is always in the matching
// string field (Action.Title for Action.TitleText, ...): the log, MCP
// clients and the model only ever see English. A zero Text (no Key)
// means the string field has no structured form: show it as it is.
type Text struct {
	Key  string
	Args []TextArg
}

// TextArg is a named argument of a Text: plain text (page text, an
// address, a key name), a count, a nested Text, or a list of Texts
// joined with ", ".
type TextArg struct {
	Name  string
	Value string // plain text, or the decimal form of a count
	Num   bool   // Value is a count (N)
	N     int
	Sub   *Text
	List  []Text
}

// IsZero reports whether t has no structured form.
func (t Text) IsZero() bool { return t.Key == "" }

func txt(key string, args ...TextArg) Text { return Text{Key: key, Args: args} }

func tv(name, v string) TextArg { return TextArg{Name: name, Value: v} }

func tn(name string, n int) TextArg {
	return TextArg{Name: name, Value: strconv.Itoa(n), Num: true, N: n}
}

func ts(name string, t Text) TextArg { return TextArg{Name: name, Sub: &t} }

func tl(name string, l []Text) TextArg { return TextArg{Name: name, List: l} }

// TextTemplate is the English template of a Text key ("" if unknown):
// {name} stands for the argument name.
func TextTemplate(key string) string { return textTemplates[key] }

// TextKeys lists the keys of the Texts the assistant makes, sorted.
func TextKeys() []string {
	out := make([]string, 0, len(textTemplates))
	for k := range textTemplates {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// English renders t in English (the form stored in the Action's string
// fields).
func (t Text) English() string {
	return t.render(0)
}

func (t Text) render(depth int) string {
	tmpl, ok := textTemplates[t.Key]
	if !ok || depth > 8 {
		return ""
	}
	if strings.IndexByte(tmpl, '{') < 0 {
		return tmpl
	}
	var b strings.Builder
	for {
		i := strings.IndexByte(tmpl, '{')
		if i < 0 {
			b.WriteString(tmpl)
			break
		}
		j := strings.IndexByte(tmpl[i:], '}')
		if j < 0 {
			b.WriteString(tmpl)
			break
		}
		b.WriteString(tmpl[:i])
		b.WriteString(t.arg(tmpl[i+1:i+j], depth))
		tmpl = tmpl[i+j+1:]
	}
	return b.String()
}

// arg renders the argument name of t in English.
func (t Text) arg(name string, depth int) string {
	for _, a := range t.Args {
		if a.Name != name {
			continue
		}
		switch {
		case a.Sub != nil:
			return a.Sub.render(depth + 1)
		case a.List != nil:
			parts := make([]string, len(a.List))
			for i, s := range a.List {
				parts[i] = s.render(depth + 1)
			}
			return strings.Join(parts, ", ")
		}
		return a.Value
	}
	return ""
}

// setTitle sets the action's title (English and structured).
func (a *Action) setTitle(t Text) { a.Title, a.TitleText = t.English(), t }

// setLead sets the action's lead.
func (a *Action) setLead(t Text) { a.Lead, a.LeadText = t.English(), t }

// setWarning sets the action's warning.
func (a *Action) setWarning(t Text) { a.Warning, a.WarningText = t.English(), t }

// setDetail sets the action's detail line.
func (a *Action) setDetail(t Text) { a.Detail, a.DetailText = t.English(), t }

// addLine appends a prompt line.
func (a *Action) addLine(t Text) {
	for len(a.LineTexts) < len(a.Lines) {
		a.LineTexts = append(a.LineTexts, Text{})
	}
	a.Lines = append(a.Lines, t.English())
	a.LineTexts = append(a.LineTexts, t)
}

// textTemplates are the English templates of the Texts. A UI that
// translates them keeps these as its source strings (ui tests check
// that they match).
var textTemplates = map[string]string{
	// the value lines and the page element names inside them
	"elem_unknown": "element {ref}",
	"elem_named":   "“{name}” ({role})",
	"elem_role":    "{role} {ref}",
	"role":         "{role}",
	"val_secret1":  "•••• (1 character)",
	"val_secret":   "•••• ({n} characters)",
	"val_on":       "on",
	"val_off":      "off",
	"val_quoted":   "“{value}”",
	"plain":        "{text}",

	// titles of browser tool calls
	"read_snapshot":    "Read the page structure",
	"read_text":        "Read the page text",
	"read_article":     "Read the article",
	"read_query":       "Find elements",
	"read_screenshot":  "Take a screenshot",
	"read_wait":        "Wait for the page",
	"read_history":     "Search history",
	"read_bookmarks":   "Search bookmarks",
	"read_downloads":   "List downloads",
	"hover":            "Hover",
	"scroll":           "Scroll the page",
	"tabs_list":        "List tabs",
	"tabs_new":         "Open a new tab",
	"tabs_new_url":     "Open a new tab with {url}",
	"tabs_new_lead":    "Open a new tab with",
	"tabs_select":      "Switch to tab {id}",
	"tabs_close":       "Close tab {id}",
	"tabs_other":       "Tabs: {action}",
	"open":             "Open {url}",
	"open_lead":        "Open",
	"back":             "Go back",
	"forward":          "Go forward",
	"reload":           "Reload the page",
	"history_other":    "History: {action}",
	"click":            "Click {target}",
	"drag":             "Drag {from} to {to}",
	"goes_to":          "{title}, which goes to",
	"type":             "Type {n} characters",
	"type_enter":       "Type {n} characters and press Enter",
	"type_keys":        "Type {n} characters (the text presses Enter or Tab)",
	"type_into":        "Type {n} characters into {target}",
	"type_into_enter":  "Type {n} characters into {target} and press Enter",
	"type_into_keys":   "Type {n} characters into {target} (the text presses Enter or Tab)",
	"fill":             "Fill {n} form fields",
	"fill1":            "Fill 1 form field",
	"choose":           "Choose {values} in {target}",
	"press":            "Press {key}",
	"press_on":         "Press {key} on {target}",
	"upload":           "Upload {n} file(s): {paths}",
	"eval":             "Run JavaScript: {src}",
	"read_cookies":     "Read cookies",
	"read_storage":     "Read storage",
	"change_cookies":   "Change cookies",
	"change_storage":   "Change storage",
	"dialog_dismiss":   "Dismiss the page's {kind}",
	"dialog_accept":    "Accept the page's {kind}",
	"dlg":              "dialog",
	"dlg_alert":        "alert dialog",
	"dlg_confirm":      "confirm dialog",
	"dlg_prompt":       "prompt dialog",
	"dlg_beforeunload": "beforeunload dialog",
	"dlg_other":        "{kind} dialog",
	"detail_tab":       "tab {id}",

	// prompt lines
	"line_more_fields":  "… and {n} more fields",
	"line_field":        "{name}: {value}",
	"line_field_ref":    "field {ref}",
	"line_dialog_from":  "From {src}: “{message}”",
	"line_answer":       "Answer: {value}",
	"line_post":         "Method: POST (the form's data is sent)",
	"line_mcp_readonly": "The server says this tool only reads; that is its own claim, not checked.",

	// actions of the page the browser stops for (effect gate)
	"effect_title":      "{lead} {url}",
	"effect_submit":     "The page is submitting a form to",
	"effect_download":   "The page is downloading",
	"effect_open":       "The page is opening",
	"effect_newtab":     "The page is opening a new tab with",
	"warn_submit":       "This action is submitting a form, which you did not allow.",
	"warn_download":     "This action is starting a download, which you did not allow.",
	"warn_destination":  "You allowed going to {url}, but the page now goes to another address.",
	"warn_changed":      "The page changed this action while you were deciding: check it again.",
	"warn_changed_more": "The page changed this action while you were deciding: check it again. {warning}",

	// data-flow confirmations (flow.go)
	"src_page":          "web page content",
	"src_mcp":           "the MCP server {name}",
	"src_on_page":       "a page on {origin}",
	"src_this_page":     "this page",
	"flow_opaque":       "The assistant looked at a screenshot or image (from {sources}) in this chat, and the browser cannot check what it showed.",
	"flow_typed_data":   "The text contains titles or addresses from your tab list or browsing data, which the assistant read in this chat.",
	"flow_typed_code":   "The text contains a code or number the assistant read on {src}, and it goes into {where}.",
	"flow_typed_opaque": "{opaque} Check that this text does not carry what it showed.",
	"flow_svc_data":     "The request to {to} contains titles or addresses from your tab list or browsing data, which the assistant read in this chat.",
	"flow_svc_read":     "The assistant read your tab list or browsing data in this chat. Check what this request sends to {to}.",
	"flow_svc_opaque":   "{opaque} Check what this request sends to {to}.",
	"flow_svc_code":     "The request to {to} contains a code or number the assistant read on {src}.",
	"flow_svc_phrase":   "The request to {to} repeats text the assistant read on {src}.",
	"flow_url_unclear":  "The assistant could not check where this address goes.",
	"flow_url_data":     "This address contains titles or addresses of your tabs or browsing data, which the assistant read in this chat. Check where it goes.",
	"flow_url_template": "This address was taken from {src} and the assistant added to it: it may carry what the assistant read. Check the full address.",
	"flow_url_page":     "This address came from {src}, not from you.",
	"flow_url_opaque":   "{opaque} This address goes to {host} with data the assistant composed.",
	"flow_url_composed": "The assistant read {what} in this chat; this address goes to {host} with data the assistant composed.",
	"flow_read_all":     "your tab list, browsing data or pages of several sites",
	"flow_read_from":    "content from {sources}",
}
