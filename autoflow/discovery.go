package autoflow

import (
	"bytes"
	"fmt"
	"net/url"
	"regexp"
	"strings"

	"golang.org/x/net/html"
)

// Form describes an HTML form and its exact replay selector.
type Form struct {
	Action   string
	Method   string
	URL      string
	Inputs   []Input
	Selector string
}

// Input describes a named form field.
type Input struct {
	Name        string
	Type        string
	Value       string
	Placeholder string
	Required    bool
}

// Flow is an inferred user flow.
type Flow struct {
	Name  string
	Kind  string
	Forms []Form
	Creds map[string]string
}

// Both the HTTP selector parser and Chrome must interpret the same literal.
var selectorValue = regexp.MustCompile(`^[a-zA-Z0-9_./?&=%:+~-]+$`)

func extractForms(body []byte, pageURL string) []Form {
	doc, err := html.Parse(bytes.NewReader(body))
	if err != nil {
		return nil
	}
	base, err := url.Parse(pageURL)
	if err != nil {
		return nil
	}
	// Count selector candidates once, including forms we won't replay. A
	// skipped form must never be selected instead of an eligible sibling.
	var nodes []*html.Node
	actions, ids := map[string]int{}, map[string]int{}
	for n := range doc.Descendants() {
		if n.Type != html.ElementNode {
			continue
		}
		// A browser may resolve relative actions differently on these pages.
		if n.Data == "base" && hasAttr(n, "href") {
			return nil
		}
		if n.Data == "form" {
			nodes = append(nodes, n)
			actions[attrOf(n, "action")]++
			ids[attrOf(n, "id")]++
		}
	}
	var forms []Form
	for _, n := range nodes {
		raw := attrOf(n, "action")
		action, err := base.Parse(raw)
		if err != nil || strings.Contains(raw, "\\") {
			continue
		}
		method := attrOf(n, "method")
		f := Form{URL: pageURL, Action: action.String(), Method: strings.ToUpper(method), Selector: "form"}
		if f.Method == "" {
			f.Method = "GET"
		}
		if f.Method != "GET" && f.Method != "POST" {
			continue
		}
		if raw != "" {
			if !selectorValue.MatchString(raw) {
				continue
			}
			f.Selector += fmt.Sprintf(`[action="%s"]`, raw)
		}
		if method != "" {
			f.Selector += fmt.Sprintf(`[method="%s"]`, method)
		}
		if id := attrOf(n, "id"); selectorValue.MatchString(id) && ids[id] == 1 {
			f.Selector += fmt.Sprintf(`[id="%s"]`, id)
		} else if actions[raw] != 1 || (raw == "" && len(nodes) > 1) {
			continue
		}
		if !readInputs(n, &f) || len(f.Inputs) == 0 {
			continue
		}
		forms = append(forms, f)
	}
	return forms
}

func readInputs(form *html.Node, f *Form) bool {
	for n := range form.Descendants() {
		if n.Type != html.ElementNode {
			continue
		}
		// Submit controls can override the enclosing form's destination.
		if hasAttr(n, "formaction") || hasAttr(n, "formmethod") {
			return false
		}
		if hasAttr(n, "disabled") || hasAttr(n, "readonly") {
			continue
		}
		name := attrOf(n, "name")
		if name == "" {
			continue
		}
		typ := n.Data
		switch n.Data {
		case "input":
			typ = strings.ToLower(attrOf(n, "type"))
			if typ == "" {
				typ = "text"
			}
			switch typ {
			case "submit", "button", "image", "file", "reset", "hidden", "checkbox", "radio":
				continue
			case "password":
				if f.Method != "POST" {
					return false
				}
			}
		case "textarea", "select":
		default:
			continue
		}
		if !selectorValue.MatchString(name) {
			return false
		}
		f.Inputs = append(f.Inputs, Input{Name: name, Type: typ, Value: attrOf(n, "value"), Placeholder: attrOf(n, "placeholder"), Required: hasAttr(n, "required")})
	}
	return true
}

func hasAttr(n *html.Node, key string) bool {
	for _, a := range n.Attr {
		if a.Key == key {
			return true
		}
	}
	return false
}

func attrOf(n *html.Node, key string) string {
	for _, a := range n.Attr {
		if a.Key == key {
			return a.Val
		}
	}
	return ""
}
