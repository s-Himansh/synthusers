package autoflow

import (
	"net/url"
	"strings"
)

// inferFlows groups discovered forms into logical user flows, capped at maxFlows.
func inferFlows(forms []Form, maxFlows int, creds map[string]map[string]string) []Flow {
	var flows []Flow
	for _, f := range forms {
		kind := classifyKind(f)
		flows = append(flows, Flow{
			Name:  flowName(kind, f),
			Kind:  kind,
			Forms: []Form{f},
			Creds: creds[kind],
		})
	}
	if len(flows) > maxFlows {
		flows = flows[:maxFlows]
	}
	return flows
}

// classifyKind guesses the kind of user flow a form represents.
func classifyKind(f Form) string {
	var path string
	if u, err := url.Parse(f.Action); err == nil {
		path = strings.ToLower(u.Path)
	}

	switch {
	case strings.Contains(path, "login") || strings.Contains(path, "signin") ||
		strings.Contains(path, "sign-in") || strings.Contains(path, "auth") ||
		strings.Contains(path, "sign_in"):
		return "login"
	case strings.Contains(path, "signup") || strings.Contains(path, "register") ||
		strings.Contains(path, "create-account") || strings.Contains(path, "create_account"):
		return "signup"
	case strings.Contains(path, "contact") || strings.Contains(path, "support") ||
		strings.Contains(path, "feedback"):
		return "contact"
	case strings.Contains(path, "search") || strings.Contains(path, "find") ||
		strings.Contains(path, "query"):
		return "search"
	case strings.Contains(path, "cart") || strings.Contains(path, "checkout") ||
		strings.Contains(path, "buy") || strings.Contains(path, "purchase"):
		return "checkout"
	}

	hasPassword := false
	hasEmail := false
	hasText := false
	hasTextarea := false
	for _, in := range f.Inputs {
		switch in.Type {
		case "password":
			hasPassword = true
		case "email":
			hasEmail = true
		case "text":
			hasText = true
		case "select", "textarea":
			hasTextarea = true
		}
	}

	if hasPassword && hasEmail {
		return "signup"
	}
	if hasPassword {
		return "login"
	}
	if hasTextarea || (hasText && hasEmail) {
		return "contact"
	}
	if hasText || hasEmail {
		return "search"
	}
	return "other"
}

func flowName(kind string, f Form) string {
	// Do not include query values (such as transient tokens) in issue labels.
	action, _, _ := strings.Cut(f.Action, "?")
	return "autoflow:" + kind + ":" + slug(action)
}

func slug(s string) string {
	var b strings.Builder
	for _, r := range s {
		if (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') || (r >= '0' && r <= '9') {
			b.WriteRune(r)
		} else {
			b.WriteRune('-')
		}
	}
	return strings.Trim(b.String(), "-")
}
