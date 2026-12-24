package ui

import (
	"strings"

	"browser/assistant"
	"browser/internal/i18n"
)

// The assistant's confirmation cards and tool log in the UI language.
// Package assistant describes each action in English (what the log, MCP
// clients and the model see) and as an assistant.Text (a key and
// arguments: actiontext.go); assistText shows the Text in the UI
// language, with the English template as each message's source (a test
// keeps the two in step).

// assistTextMsgs maps assistant.Text keys to their messages.
var assistTextMsgs = map[string]i18n.Msg{
	"elem_unknown":      i18n.M("assistant_text.elem_unknown", "element {ref}"),
	"elem_named":        i18n.M("assistant_text.elem_named", "“{name}” ({role})"),
	"elem_role":         i18n.M("assistant_text.elem_role", "{role} {ref}"),
	"val_secret1":       i18n.M("assistant_text.val_secret1", "•••• (1 character)"),
	"val_secret":        i18n.M("assistant_text.val_secret", "•••• ({n} characters)"),
	"val_on":            i18n.M("assistant_text.val_on", "on"),
	"val_off":           i18n.M("assistant_text.val_off", "off"),
	"val_quoted":        i18n.M("assistant_text.val_quoted", "“{value}”"),
	"read_snapshot":     i18n.M("assistant_text.read_snapshot", "Read the page structure"),
	"read_text":         i18n.M("assistant_text.read_text", "Read the page text"),
	"read_article":      i18n.M("assistant_text.read_article", "Read the article"),
	"read_query":        i18n.M("assistant_text.read_query", "Find elements"),
	"read_screenshot":   i18n.M("assistant_text.read_screenshot", "Take a screenshot"),
	"read_wait":         i18n.M("assistant_text.read_wait", "Wait for the page"),
	"read_history":      i18n.M("assistant_text.read_history", "Search history"),
	"read_bookmarks":    i18n.M("assistant_text.read_bookmarks", "Search bookmarks"),
	"read_downloads":    i18n.M("assistant_text.read_downloads", "List downloads"),
	"hover":             i18n.M("assistant_text.hover", "Hover"),
	"scroll":            i18n.M("assistant_text.scroll", "Scroll the page"),
	"tabs_list":         i18n.M("assistant_text.tabs_list", "List tabs"),
	"tabs_new":          i18n.M("assistant_text.tabs_new", "Open a new tab"),
	"tabs_new_url":      i18n.M("assistant_text.tabs_new_url", "Open a new tab with {url}"),
	"tabs_new_lead":     i18n.M("assistant_text.tabs_new_lead", "Open a new tab with"),
	"tabs_select":       i18n.M("assistant_text.tabs_select", "Switch to tab {id}"),
	"tabs_close":        i18n.M("assistant_text.tabs_close", "Close tab {id}"),
	"tabs_other":        i18n.M("assistant_text.tabs_other", "Tabs: {action}"),
	"open":              i18n.M("assistant_text.open", "Open {url}"),
	"open_lead":         i18n.M("assistant_text.open_lead", "Open"),
	"back":              i18n.M("assistant_text.back", "Go back"),
	"forward":           i18n.M("assistant_text.forward", "Go forward"),
	"reload":            i18n.M("assistant_text.reload", "Reload the page"),
	"history_other":     i18n.M("assistant_text.history_other", "History: {action}"),
	"click":             i18n.M("assistant_text.click", "Click {target}"),
	"drag":              i18n.M("assistant_text.drag", "Drag {from} to {to}"),
	"goes_to":           i18n.M("assistant_text.goes_to", "{title}, which goes to"),
	"type":              i18n.M("assistant_text.type", "Type {n} characters"),
	"type_enter":        i18n.M("assistant_text.type_enter", "Type {n} characters and press Enter"),
	"type_keys":         i18n.M("assistant_text.type_keys", "Type {n} characters (the text presses Enter or Tab)"),
	"type_into":         i18n.M("assistant_text.type_into", "Type {n} characters into {target}"),
	"type_into_enter":   i18n.M("assistant_text.type_into_enter", "Type {n} characters into {target} and press Enter"),
	"type_into_keys":    i18n.M("assistant_text.type_into_keys", "Type {n} characters into {target} (the text presses Enter or Tab)"),
	"fill":              i18n.M("assistant_text.fill", "Fill {n} form fields"),
	"fill1":             i18n.M("assistant_text.fill1", "Fill 1 form field"),
	"choose":            i18n.M("assistant_text.choose", "Choose {values} in {target}"),
	"press":             i18n.M("assistant_text.press", "Press {key}"),
	"press_on":          i18n.M("assistant_text.press_on", "Press {key} on {target}"),
	"upload":            i18n.M("assistant_text.upload", "Upload {n} file(s): {paths}"),
	"eval":              i18n.M("assistant_text.eval", "Run JavaScript: {src}"),
	"read_cookies":      i18n.M("assistant_text.read_cookies", "Read cookies"),
	"read_storage":      i18n.M("assistant_text.read_storage", "Read storage"),
	"change_cookies":    i18n.M("assistant_text.change_cookies", "Change cookies"),
	"change_storage":    i18n.M("assistant_text.change_storage", "Change storage"),
	"dialog_dismiss":    i18n.M("assistant_text.dialog_dismiss", "Dismiss the page's {kind}"),
	"dialog_accept":     i18n.M("assistant_text.dialog_accept", "Accept the page's {kind}"),
	"dlg":               i18n.M("assistant_text.dlg", "dialog"),
	"dlg_alert":         i18n.M("assistant_text.dlg_alert", "alert dialog"),
	"dlg_confirm":       i18n.M("assistant_text.dlg_confirm", "confirm dialog"),
	"dlg_prompt":        i18n.M("assistant_text.dlg_prompt", "prompt dialog"),
	"dlg_beforeunload":  i18n.M("assistant_text.dlg_beforeunload", "beforeunload dialog"),
	"dlg_other":         i18n.M("assistant_text.dlg_other", "{kind} dialog"),
	"detail_tab":        i18n.M("assistant_text.detail_tab", "tab {id}"),
	"line_more_fields":  i18n.M("assistant_text.line_more_fields", "… and {n} more fields"),
	"line_field":        i18n.M("assistant_text.line_field", "{name}: {value}"),
	"line_field_ref":    i18n.M("assistant_text.line_field_ref", "field {ref}"),
	"line_dialog_from":  i18n.M("assistant_text.line_dialog_from", "From {src}: “{message}”"),
	"line_answer":       i18n.M("assistant_text.line_answer", "Answer: {value}"),
	"line_post":         i18n.M("assistant_text.line_post", "Method: POST (the form's data is sent)"),
	"line_mcp_readonly": i18n.M("assistant_text.line_mcp_readonly", "The server says this tool only reads; that is its own claim, not checked."),
	"effect_title":      i18n.M("assistant_text.effect_title", "{lead} {url}"),
	"effect_submit":     i18n.M("assistant_text.effect_submit", "The page is submitting a form to"),
	"effect_download":   i18n.M("assistant_text.effect_download", "The page is downloading"),
	"effect_open":       i18n.M("assistant_text.effect_open", "The page is opening"),
	"effect_newtab":     i18n.M("assistant_text.effect_newtab", "The page is opening a new tab with"),
	"warn_submit":       i18n.M("assistant_text.warn_submit", "This action is submitting a form, which you did not allow."),
	"warn_download":     i18n.M("assistant_text.warn_download", "This action is starting a download, which you did not allow."),
	"warn_destination":  i18n.M("assistant_text.warn_destination", "You allowed going to {url}, but the page now goes to another address."),
	"warn_changed":      i18n.M("assistant_text.warn_changed", "The page changed this action while you were deciding: check it again."),
	"warn_changed_more": i18n.M("assistant_text.warn_changed_more", "The page changed this action while you were deciding: check it again. {warning}"),
	"src_page":          i18n.M("assistant_text.src_page", "web page content"),
	"src_mcp":           i18n.M("assistant_text.src_mcp", "the MCP server {name}"),
	"src_on_page":       i18n.M("assistant_text.src_on_page", "a page on {origin}"),
	"src_this_page":     i18n.M("assistant_text.src_this_page", "this page"),
	"flow_opaque":       i18n.M("assistant_text.flow_opaque", "The assistant looked at a screenshot or image (from {sources}) in this chat, and the browser cannot check what it showed."),
	"flow_typed_data":   i18n.M("assistant_text.flow_typed_data", "The text contains titles or addresses from your tab list or browsing data, which the assistant read in this chat."),
	"flow_typed_code":   i18n.M("assistant_text.flow_typed_code", "The text contains a code or number the assistant read on {src}, and it goes into {where}."),
	"flow_typed_opaque": i18n.M("assistant_text.flow_typed_opaque", "{opaque} Check that this text does not carry what it showed."),
	"flow_svc_data":     i18n.M("assistant_text.flow_svc_data", "The request to {to} contains titles or addresses from your tab list or browsing data, which the assistant read in this chat."),
	"flow_svc_read":     i18n.M("assistant_text.flow_svc_read", "The assistant read your tab list or browsing data in this chat. Check what this request sends to {to}."),
	"flow_svc_opaque":   i18n.M("assistant_text.flow_svc_opaque", "{opaque} Check what this request sends to {to}."),
	"flow_svc_code":     i18n.M("assistant_text.flow_svc_code", "The request to {to} contains a code or number the assistant read on {src}."),
	"flow_svc_phrase":   i18n.M("assistant_text.flow_svc_phrase", "The request to {to} repeats text the assistant read on {src}."),
	"flow_url_unclear":  i18n.M("assistant_text.flow_url_unclear", "The assistant could not check where this address goes."),
	"flow_url_data":     i18n.M("assistant_text.flow_url_data", "This address contains titles or addresses of your tabs or browsing data, which the assistant read in this chat. Check where it goes."),
	"flow_url_template": i18n.M("assistant_text.flow_url_template", "This address was taken from {src} and the assistant added to it: it may carry what the assistant read. Check the full address."),
	"flow_url_page":     i18n.M("assistant_text.flow_url_page", "This address came from {src}, not from you."),
	"flow_url_opaque":   i18n.M("assistant_text.flow_url_opaque", "{opaque} This address goes to {host} with data the assistant composed."),
	"flow_url_composed": i18n.M("assistant_text.flow_url_composed", "The assistant read {what} in this chat; this address goes to {host} with data the assistant composed."),
	"flow_read_all":     i18n.M("assistant_text.flow_read_all", "your tab list, browsing data or pages of several sites"),
	"flow_read_from":    i18n.M("assistant_text.flow_read_from", "content from {sources}"),
}

// assistText renders t in the UI language; en (the English string the
// action carries) in English, or if t is zero or has a key this table
// lacks.
func assistText(t assistant.Text, en string) string {
	if t.IsZero() || i18n.Current() == i18n.English {
		return en
	}
	if s, ok := assistTextRender(t, 0); ok {
		return s
	}
	return en
}

func assistTextRender(t assistant.Text, depth int) (string, bool) {
	if depth > 8 {
		return "", false
	}
	switch t.Key {
	case "plain":
		for _, a := range t.Args {
			if a.Name == "text" {
				return a.Value, true
			}
		}
		return "", true
	case "role":
		for _, a := range t.Args {
			if a.Name == "role" {
				return assistRoleName(a.Value), true
			}
		}
		return "", true
	}
	m, ok := assistTextMsgs[t.Key]
	if !ok {
		return "", false
	}
	args := make([]any, 0, 2*len(t.Args))
	for _, a := range t.Args {
		var v any = a.Value
		switch {
		case a.Sub != nil:
			s, ok := assistTextRender(*a.Sub, depth+1)
			if !ok {
				return "", false
			}
			v = s
		case a.List != nil:
			parts := make([]string, len(a.List))
			for i, x := range a.List {
				s, ok := assistTextRender(x, depth+1)
				if !ok {
					return "", false
				}
				parts[i] = s
			}
			v = strings.Join(parts, ", ")
		case a.Num:
			v = a.N
		}
		args = append(args, a.Name, v)
	}
	return m.T(args...), true
}

// assistRoleName names an element role (ARIA) in a confirmation
// ("“Place order” (button)"); a role without a translation as it is.
func assistRoleName(role string) string {
	switch role {
	case "button":
		return i18n.T("assistant_text.role_button", "button")
	case "link":
		return i18n.T("assistant_text.role_link", "link")
	case "textbox":
		return i18n.T("assistant_text.role_textbox", "text field")
	case "searchbox":
		return i18n.T("assistant_text.role_searchbox", "search field")
	case "checkbox":
		return i18n.T("assistant_text.role_checkbox", "checkbox")
	case "radio":
		return i18n.T("assistant_text.role_radio", "radio button")
	case "switch":
		return i18n.T("assistant_text.role_switch", "switch")
	case "combobox":
		return i18n.T("assistant_text.role_combobox", "drop-down list")
	case "listbox":
		return i18n.T("assistant_text.role_listbox", "list")
	case "option":
		return i18n.T("assistant_text.role_option", "option")
	case "menuitem":
		return i18n.T("assistant_text.role_menuitem", "menu item")
	case "tab":
		return i18n.T("assistant_text.role_tab", "tab")
	case "slider":
		return i18n.T("assistant_text.role_slider", "slider")
	case "spinbutton":
		return i18n.T("assistant_text.role_spinbutton", "number field")
	case "img", "image":
		return i18n.T("assistant_text.role_img", "image")
	case "heading":
		return i18n.T("assistant_text.role_heading", "heading")
	}
	return role
}

// assistTranslateAction replaces the English strings of a, a copy the
// confirmation card shows, with their forms in the UI language. (The
// approval itself is bound to the assistant's own English description.)
func assistTranslateAction(a *assistant.Action) {
	a.Title = assistText(a.TitleText, a.Title)
	a.Lead = assistText(a.LeadText, a.Lead)
	a.Warning = assistText(a.WarningText, a.Warning)
	a.Detail = assistText(a.DetailText, a.Detail)
	if len(a.LineTexts) > 0 {
		lines := make([]string, len(a.Lines))
		for i, l := range a.Lines {
			if i < len(a.LineTexts) {
				l = assistText(a.LineTexts[i], l)
			}
			lines[i] = l
		}
		a.Lines = lines
	}
}

// assistSummary is the result line of a tool call in the tool log: the
// assistant loop's own ones in the UI language, a tool's own summary
// ("3 matches") as it is.
func assistSummary(s string) string {
	switch s {
	case "stopped":
		return i18n.T("assistant_run.tool_stopped", "stopped")
	case "declined by you":
		return i18n.T("assistant_text.sum_declined", "declined by you")
	case "unknown tool":
		return i18n.T("assistant_text.sum_unknown_tool", "unknown tool")
	case "invalid arguments":
		return i18n.T("assistant_text.sum_invalid_args", "invalid arguments")
	case "not run: the page kept changing it":
		return i18n.T("assistant_text.sum_page_changing", "not run: the page kept changing it")
	case "failed: stopped by the user":
		return i18n.T("assistant_text.sum_stopped_by_user", "failed: stopped by the user")
	}
	if rest, ok := strings.CutPrefix(s, "failed: "); ok {
		return i18n.T("assistant_text.sum_failed", "failed: {err}", "err", rest)
	}
	return s
}
