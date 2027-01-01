package autoflow

import "strings"

// valueFor guesses a plausible test value for an input field based on its
// type, name and placeholder hints. Known credentials take precedence.
func valueFor(in Input, kind string, creds map[string]string) string {
	name := strings.ToLower(in.Name)
	ph := strings.ToLower(in.Placeholder)
	typ := strings.ToLower(in.Type)

	if creds != nil {
		switch {
		case typ == "password":
			if v, ok := creds["password"]; ok && v != "" {
				return v
			}
		case typ == "email", strings.Contains(name, "email"):
			if v := creds["email"]; v != "" {
				return v
			}
			if v := creds["username"]; v != "" {
				return v
			}
		case typ == "text" && (strings.Contains(name, "user") || strings.Contains(name, "login") || kind == "login"):
			if v, ok := creds["username"]; ok && v != "" {
				return v
			}
			if v, ok := creds["email"]; ok && v != "" {
				return v
			}
		}
	}

	switch {
	case typ == "email" ||
		strings.Contains(name, "email") || strings.Contains(ph, "email") ||
		strings.Contains(name, "e-mail") || strings.Contains(ph, "e-mail"):
		return "autoflow-test@example.com"
	case typ == "password":
		return "AutoFlowTest123!"
	case strings.Contains(name, "user") || strings.Contains(ph, "user") ||
		strings.Contains(name, "login") || strings.Contains(ph, "login") ||
		strings.Contains(name, "email") || strings.Contains(ph, "email"):
		return "autoflow_user"
	case strings.Contains(name, "name") || strings.Contains(ph, "name") ||
		strings.Contains(ph, "full name") || strings.Contains(ph, "firstname") ||
		strings.Contains(ph, "lastname"):
		return "Auto Flow Tester"
	case strings.Contains(name, "phone") || strings.Contains(ph, "phone") ||
		strings.Contains(name, "tel") || strings.Contains(ph, "tel"):
		return "555-0100"
	case typ == "search" || strings.Contains(name, "search") || strings.Contains(name, "query") ||
		name == "q" || strings.Contains(ph, "search") ||
		strings.Contains(ph, "query"):
		return "autoflow"
	case typ == "textarea":
		return "This is an automated test message from synthusers AutoFlow."
	case typ == "text" || typ == "":
		return "autoflow-test"
	default:
		return "autoflow-test"
	}
}
