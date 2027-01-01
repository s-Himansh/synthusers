package autoflow

import (
	"strings"
	"testing"
)

func TestClassifyKindURLHeuristics(t *testing.T) {
	tests := []struct {
		action string
		want   string
	}{
		{"/login", "login"},
		{"/signin", "login"},
		{"/sign-in", "login"},
		{"/auth", "login"},
		{"/sign_in", "login"},
		{"/signup", "signup"},
		{"/register", "signup"},
		{"/create-account", "signup"},
		{"/contact", "contact"},
		{"/support", "contact"},
		{"/feedback", "contact"},
		{"/search", "search"},
		{"/find", "search"},
		{"/checkout", "checkout"},
		{"/cart", "checkout"},
		{"/about", "other"},
	}
	for _, tt := range tests {
		f := Form{Action: tt.action}
		if got := classifyKind(f); got != tt.want {
			t.Errorf("classifyKind(%q) = %q, want %q", tt.action, got, tt.want)
		}
	}
}

func TestClassifyKindFormContent(t *testing.T) {
	f := Form{Action: "/account", Inputs: []Input{{Name: "pass", Type: "password"}}}
	if got := classifyKind(f); got != "login" {
		t.Errorf("password-only form: got %q, want login", got)
	}
	f = Form{Action: "/join", Inputs: []Input{
		{Name: "email", Type: "email"},
		{Name: "pass", Type: "password"},
	}}
	if got := classifyKind(f); got != "signup" {
		t.Errorf("email+password form: got %q, want signup", got)
	}
	f = Form{Action: "/contact-us", Inputs: []Input{
		{Name: "name", Type: "text"},
		{Name: "email", Type: "email"},
		{Name: "msg", Type: "textarea"},
	}}
	if got := classifyKind(f); got != "contact" {
		t.Errorf("contact form: got %q, want contact", got)
	}
	f = Form{Action: "/find", Inputs: []Input{{Name: "q", Type: "text"}}}
	if got := classifyKind(f); got != "search" {
		t.Errorf("search form: got %q, want search", got)
	}
}

func TestValueFor(t *testing.T) {
	tests := []struct {
		in   Input
		kind string
		want string
	}{
		{Input{Name: "email", Type: "email"}, "login", "autoflow-test@example.com"},
		{Input{Name: "pass", Type: "password"}, "login", "AutoFlowTest123!"},
		{Input{Name: "username", Type: "text"}, "login", "autoflow_user"},
		{Input{Name: "full_name", Type: "text"}, "contact", "Auto Flow Tester"},
		{Input{Name: "phone", Type: "tel"}, "contact", "555-0100"},
		{Input{Name: "q", Type: "text"}, "search", "autoflow"},
		{Input{Name: "message", Type: "textarea"}, "contact", "This is an automated test message from synthusers AutoFlow."},
		{Input{Name: "foo", Type: "text"}, "other", "autoflow-test"},
	}
	for _, tt := range tests {
		if got := valueFor(tt.in, tt.kind, nil); got != tt.want {
			t.Errorf("valueFor(%+v, %q) = %q, want %q", tt.in, tt.kind, got, tt.want)
		}
	}
}

func TestValueForCredentials(t *testing.T) {
	creds := map[string]string{"username": "bob", "password": "s3cr3t"}
	if got := valueFor(Input{Name: "username", Type: "text"}, "login", creds); got != "bob" {
		t.Errorf("creds username: got %q, want bob", got)
	}
	if got := valueFor(Input{Name: "pass", Type: "password"}, "login", creds); got != "s3cr3t" {
		t.Errorf("creds password: got %q, want s3cr3t", got)
	}
}

func TestInferFlowsCap(t *testing.T) {
	forms := []Form{
		{Action: "/login"},
		{Action: "/signup"},
		{Action: "/contact"},
		{Action: "/search"},
		{Action: "/checkout"},
		{Action: "/about"},
	}
	flows := inferFlows(forms, 3, nil)
	if len(flows) != 3 {
		t.Errorf("inferFlows cap: got %d flows, want 3", len(flows))
	}
	all := inferFlows(forms, 100, nil)
	if len(all) != 6 {
		t.Errorf("inferFlows no cap: got %d flows, want 6", len(all))
	}
}

func TestFlowName(t *testing.T) {
	name := flowName("login", Form{Action: "/account/login"})
	if !strings.HasPrefix(name, "autoflow:login:") {
		t.Errorf("flowName: %q does not start with autoflow:login:", name)
	}
}

func TestSlug(t *testing.T) {
	if got := slug("/account/login"); got != "account-login" {
		t.Errorf("slug(/account/login) = %q, want account-login", got)
	}
	if got := slug("/"); got != "" {
		t.Errorf("slug(/) = %q, want empty", got)
	}
}

func TestInputSelector(t *testing.T) {
	if got := inputSelector(Input{Name: "username"}); got != "[name=username]" {
		t.Errorf("inputSelector = %q, want [name=username]", got)
	}
}

func TestFormSelector(t *testing.T) {
	forms := extractForms([]byte(`<form method="post" action="/account/login"><input name="User"></form>`), "https://example.com/")
	if len(forms) != 1 || forms[0].Selector != `form[action="/account/login"][method="post"]` || forms[0].Inputs[0].Name != "User" {
		t.Fatalf("unexpected form: %+v", forms)
	}
}

func TestIgnorePath(t *testing.T) {
	r := &Runner{}
	if !r.ignorePath("/logout") {
		t.Error("ignorePath(/logout) should be true")
	}
	if !r.ignorePath("/delete/123") {
		t.Error("ignorePath(/delete/123) should be true")
	}
	if r.ignorePath("/login") {
		t.Error("ignorePath(/login) should be false")
	}
	if r.ignorePath("/signup") {
		t.Error("ignorePath(/signup) should be false")
	}
}

func TestUnsafeOrAmbiguousFormsAreSkipped(t *testing.T) {
	for _, body := range []string{
		`<form action="/login" method="get"><input type="password" name="pw"></form>`,
		`<form action="/a"><input name="q"></form><form action="/a"><input name="other"></form>`,
		`<form action="/%ZZ"><input name="q"></form>`,
		`<base href="https://other.test/"><form action="/login"><input name="q"></form>`,
		`<form action="/ok"><input name="x"><button formaction="/delete"></button></form>`,
	} {
		if forms := extractForms([]byte(body), "https://shop.test/"); len(forms) != 0 {
			t.Errorf("unexpected forms %+v for %s", forms, body)
		}
	}
}
