package autoflow

import (
	"net/url"
	"strings"

	"golang.org/x/net/html"
)

// Form describes one HTML <form> found during discovery.
type Form struct {
	Action  string
	Method  string
	URL     string // page where the form was found
	Inputs  []Input
}

// Input describes one form field.
type Input struct {
	Name        string
	Type        string // text, email, password, select, textarea, ...
	Value       string // default value
	Placeholder string
	Required    bool
}

// Flow is an inferred user flow built from one or more forms.
type Flow struct {
	Name   string
	Kind   string // login | signup | contact | search | checkout | other
	Forms  []Form
	Creds  map[string]string
}

func extractForms(body []byte, pageURL string) []Form {
	doc, err := html.Parse(strings.NewReader(string(body)))
	if err != nil {
		return nil
	}

	var out []Form
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.ElementNode && n.Data == "form" {
			f := Form{
				Action: attrOf(n, "action"),
				Method: strings.ToUpper(attrOf(n, "method")),
				URL:    pageURL,
			}
			if f.Method == "" {
				f.Method = "GET"
			}
			if f.Action == "" {
				f.Action = pageURL
			}
			// Resolve relative action against page URL.
			if u, err := url.Parse(f.Action); err == nil && !u.IsAbs() {
				if base, perr := url.Parse(pageURL); perr == nil {
					f.Action = base.ResolveReference(u).String()
				}
			}
			walkInputs(n, &f.Inputs)
			out = append(out, f)
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(doc)
	return out
}

func walkInputs(n *html.Node, inputs *[]Input) {
	if n.Type == html.ElementNode {
		switch n.Data {
		case "input":
			typ := strings.ToLower(attrOf(n, "type"))
			if typ == "submit" || typ == "button" || typ == "image" || typ == "file" || typ == "reset" {
				return
			}
			name := strings.ToLower(attrOf(n, "name"))
			if name == "" {
				return
			}
			*inputs = append(*inputs, Input{
				Name:        name,
				Type:        typ,
				Value:       attrOf(n, "value"),
				Placeholder: attrOf(n, "placeholder"),
				Required:    hasAttr(n, "required"),
			})
		case "select":
			name := strings.ToLower(attrOf(n, "name"))
			if name == "" {
				return
			}
			*inputs = append(*inputs, Input{
				Name:     name,
				Type:     "select",
				Value:    firstOptionValue(n),
				Required: hasAttr(n, "required"),
			})
		case "textarea":
			name := strings.ToLower(attrOf(n, "name"))
			if name == "" {
				return
			}
			*inputs = append(*inputs, Input{
				Name:     name,
				Type:     "textarea",
				Value:    textContent(n),
				Required: hasAttr(n, "required"),
			})
		}
	}
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		walkInputs(c, inputs)
	}
}

func firstOptionValue(sel *html.Node) string {
	var first string
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.ElementNode && n.Data == "option" {
			v := attrOf(n, "value")
			if v == "" {
				v = textContent(n)
			}
			if first == "" {
				first = v
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(sel)
	return first
}

func textContent(n *html.Node) string {
	var b strings.Builder
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.TextNode {
			b.WriteString(n.Data)
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(n)
	return strings.TrimSpace(b.String())
}

func hasAttr(n *html.Node, key string) bool {
	for _, a := range n.Attr {
		if strings.EqualFold(a.Key, key) {
			return true
		}
	}
	return false
}

func attrOf(n *html.Node, key string) string {
	for _, a := range n.Attr {
		if strings.EqualFold(a.Key, key) {
			return a.Val
		}
	}
	return ""
}

func sameHost(a, b string) bool {
	return strings.EqualFold(a, b)
}

// extractLinks returns absolute URLs of all a[href] links in an HTML body
// (deduplicated, fragments stripped), resolved against baseURL.
func extractLinks(body []byte, baseURL *url.URL) []string {
	doc, err := html.Parse(strings.NewReader(string(body)))
	if err != nil {
		return nil
	}
	var out []string
	seen := map[string]bool{}
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n.Type == html.ElementNode && n.Data == "a" {
			if v := attrOf(n, "href"); v != "" && !strings.HasPrefix(v, "#") {
				u, err := url.Parse(strings.TrimSpace(v))
				if err == nil {
					abs := baseURL.ResolveReference(u)
					abs.Fragment = ""
					if (abs.Scheme == "http" || abs.Scheme == "https") && !seen[abs.String()] {
						seen[abs.String()] = true
						out = append(out, abs.String())
					}
				}
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(doc)
	return out
}