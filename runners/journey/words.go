package journey

import (
	"fmt"
	"strings"

	"golang.org/x/net/html"

	"github.com/s-Himansh/synthusers"
)

// This file finds fields, buttons and links by the words people see on them.
// runners/browserjourney/words.js applies the same rules in Chrome; keep the
// two in step (test/e2e/words_test.go runs every case through both).

// findByWords returns the one element of kind "field" or "button or link"
// called words, or the reason there is none.
func findByWords(doc *html.Node, kind, words string) (*html.Node, string) {
	isKind := isClickable
	if kind == "field" {
		isKind = isField
	}
	var found []*html.Node
	var offered []string
	var walk func(*html.Node, bool)
	walk = func(n *html.Node, inMatch bool) {
		if hidden(n) {
			return
		}
		if isKind(n) {
			names := namesOf(doc, n, kind)
			if len(names) > 0 {
				offered = append(offered, names[0])
			}
			for _, name := range names {
				if sameWords(name, words) && !inMatch {
					found = append(found, n)
					inMatch = true
				}
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c, inMatch)
		}
	}
	walk(doc, false)

	// Several links to one place are one choice.
	same := len(found) > 1
	for _, n := range found {
		same = same && n.Data == "a" && attrOf(n, "href") == attrOf(found[0], "href")
	}
	switch {
	case len(found) == 1 || same:
		return found[0], ""
	case len(found) == 0:
		return nil, fmt.Sprintf("no %s called %q. This page has: %s", kind, words, listWords(offered))
	default:
		many := "fields"
		if kind != "field" {
			many = "buttons or links"
		}
		return nil, fmt.Sprintf("%d %s are called %q, use a selector to pick one", len(found), many, words)
	}
}

// fillByWords resolves a fill step that names its field by words to the form
// field's name and the value to send.
func fillByWords(doc *html.Node, f *synthusers.FillStep) (name, value, why string) {
	n, why := findByWords(doc, "field", f.Label)
	if n == nil {
		return "", "", why
	}
	name = strings.ToLower(attrOf(n, "name"))
	if name == "" {
		return "", "", fmt.Sprintf("%q has no name attribute, so only a real browser can send it (set browser_journey.enabled)", f.Label)
	}
	if n.Data == "select" {
		value, why = pickOption(n, f.Label, f.Value)
		return name, value, why
	}
	return name, f.Value, ""
}

// pickOption returns the value of a dropdown's option with the given visible
// text or value.
func pickOption(sel *html.Node, label, want string) (value, why string) {
	var texts []string
	for _, o := range QueryAll(sel, "option") {
		text := visibleText(o, false)
		v, ok := attrLookup(o, "value")
		if !ok {
			v = text
		}
		if v == want || sameWords(text, want) {
			return v, ""
		}
		texts = append(texts, text)
	}
	return "", fmt.Sprintf("%q has no option like that. It has: %s", label, listWords(texts)) // the value may be secret
}

func isField(n *html.Node) bool {
	if n.Type != html.ElementNode {
		return false
	}
	switch n.Data {
	case "select", "textarea":
		return true
	case "input":
		switch strings.ToLower(attrOf(n, "type")) {
		case "hidden", "submit", "button", "image", "reset", "checkbox", "radio", "file":
			return false
		}
		return true
	}
	return false
}

func isClickable(n *html.Node) bool {
	if n.Type != html.ElementNode {
		return false
	}
	switch n.Data {
	case "button":
		return true
	case "a":
		return hasAttr(n, "href")
	case "input":
		switch strings.ToLower(attrOf(n, "type")) {
		case "submit", "button", "image", "reset":
			return true
		}
	}
	switch attrOf(n, "role") {
	case "button", "link", "tab", "menuitem":
		return true
	}
	return false
}

// namesOf lists what an element is called, most visible name first.
func namesOf(doc, n *html.Node, kind string) []string {
	var names []string
	add := func(s string) {
		if s = tidyWords(s); s != "" {
			names = append(names, s)
		}
	}
	if kind == "field" {
		id := attrOf(n, "id")
		for _, l := range QueryAll(doc, "label") {
			if target, ok := attrLookup(l, "for"); (ok && id != "" && target == id) || (!ok && contains(l, n)) {
				add(visibleText(l, true))
			}
		}
	} else {
		add(visibleText(n, false))
	}
	var by []string
	for _, id := range strings.Fields(attrOf(n, "aria-labelledby")) {
		for _, e := range QueryAll(doc, "[id]") {
			if attrOf(e, "id") == id {
				by = append(by, visibleText(e, true))
				break
			}
		}
	}
	add(strings.Join(by, " "))
	add(attrOf(n, "aria-label"))
	if kind == "field" {
		add(attrOf(n, "placeholder"))
		return names
	}
	if n.Data == "input" {
		value, ok := attrLookup(n, "value")
		if !ok && strings.EqualFold(attrOf(n, "type"), "submit") {
			value = "Submit" // what browsers show
		}
		add(value)
		add(attrOf(n, "alt"))
	}
	for _, img := range QueryAll(n, "img") {
		add(attrOf(img, "alt"))
	}
	return names
}

func contains(parent, n *html.Node) bool {
	for p := n.Parent; p != nil; p = p.Parent {
		if p == parent {
			return true
		}
	}
	return false
}

// hidden reports whether the markup itself hides n. Stylesheets are not read.
func hidden(n *html.Node) bool {
	if n.Type != html.ElementNode {
		return false
	}
	style := strings.ToLower(strings.Join(strings.Fields(attrOf(n, "style")), ""))
	return hasAttr(n, "hidden") || strings.Contains(style, "display:none") || strings.Contains(style, "visibility:hidden")
}

var inline = map[string]bool{"a": true, "abbr": true, "b": true, "code": true, "em": true, "font": true, "i": true,
	"label": true, "mark": true, "small": true, "span": true, "strong": true, "sub": true, "sup": true, "u": true}

// visibleText joins the text in n the way it reads on the page. Inside a
// label, buttons (such as a "?" for help) are not part of the name.
func visibleText(n *html.Node, label bool) string {
	var b strings.Builder
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.TextNode {
			b.WriteString(n.Data)
			return
		}
		if hidden(n) {
			return
		}
		switch n.Data {
		case "select", "textarea", "script", "style", "template", "noscript", "head":
			return
		case "button":
			if label {
				return
			}
		}
		space := n.Type == html.ElementNode && !inline[n.Data]
		if space {
			b.WriteByte(' ')
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
		if space {
			b.WriteByte(' ')
		}
	}
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		walk(c)
	}
	return strings.Join(strings.Fields(b.String()), " ")
}

// tidyWords drops extra spaces and the markers forms put around a label.
func tidyWords(s string) string {
	return strings.Trim(strings.Join(strings.Fields(s), " "), " :*")
}

func sameWords(a, b string) bool {
	return strings.EqualFold(tidyWords(a), tidyWords(b))
}

// listWords renders names for an error message, without repeats.
func listWords(names []string) string {
	const most = 15
	var out []string
	seen := map[string]bool{}
	for _, n := range names {
		if seen[n] {
			continue
		}
		seen[n] = true
		if len(out) == most {
			out = append(out, "…")
			break
		}
		if r := []rune(n); len(r) > 40 {
			n = string(r[:40]) + "…"
		}
		out = append(out, n)
	}
	if len(out) == 0 {
		return "none"
	}
	return strings.Join(out, ", ")
}
