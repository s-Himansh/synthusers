package synthusers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http/cookiejar"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"
)

// Test paths are journeys people add while the daemon runs. They are stored
// apart from their target, because adding a target again (the daemon does so
// for every config target at startup) replaces the whole target.

// JourneyStore is implemented by stores that can keep test paths (both
// built-in stores do). Optional, so other Store implementations keep working.
// Deleting a target must delete its test paths.
type JourneyStore interface {
	// ListJourneys returns a target's test paths, oldest first.
	ListJourneys(ctx context.Context, targetID string) ([]Journey, error)
	// SaveJourney adds the test path or replaces the one with its name.
	SaveJourney(ctx context.Context, targetID string, j Journey) error
	DeleteJourney(ctx context.Context, targetID, name string) error
}

var (
	ErrNoJourneyStore  = errors.New("this store cannot keep test paths")
	ErrJourneyNotFound = errors.New("test path not found")
	ErrInvalidJourney  = errors.New("invalid test path")
	ErrTryRunning      = errors.New("another try is running for this site")
)

const (
	maxTestPaths  = 20 // per target
	maxPathSteps  = 50
	maxPathName   = 80
	tryTimeLimit  = 2 * time.Minute
	StepPassed    = "passed"
	StepFailed    = "failed"
	StepUnreached = "not_reached"
)

// StepResult is what happened to one step of a tried test path.
type StepResult struct {
	Status  string `json:"status"` // passed | failed | not_reached
	Problem string `json:"problem,omitempty"`
}

// TryResult is the outcome of TryJourney. Error says why the path could not
// run to its end when no step is to blame.
type TryResult struct {
	Passed bool         `json:"passed"`
	Steps  []StepResult `json:"steps"`
	Error  string       `json:"error,omitempty"`
}

// Journeys returns a target's own journeys (from the config) and its saved
// test paths.
func (e *Engine) Journeys(ctx context.Context, targetID string) (own, saved []Journey, err error) {
	js, ok := e.store.(JourneyStore)
	if !ok {
		return nil, nil, ErrNoJourneyStore
	}
	t, err := e.getTarget(ctx, targetID)
	if err != nil {
		return nil, nil, err
	}
	saved, err = js.ListJourneys(ctx, targetID)
	return t.Journeys, saved, err
}

// SaveJourney validates and stores a test path. A secret step without a value
// keeps the value saved for the same field of the same path.
func (e *Engine) SaveJourney(ctx context.Context, targetID string, j Journey) error {
	e.pathsMu.Lock()
	defer e.pathsMu.Unlock()
	t, j, saved, err := e.preparePath(ctx, targetID, j)
	if err != nil {
		return err
	}
	named := func(o Journey) bool { return o.Name == j.Name }
	if slices.ContainsFunc(t.Journeys, named) {
		return fmt.Errorf("%w: the config already has a path called %q", ErrInvalidJourney, j.Name)
	}
	if len(saved) >= maxTestPaths && !slices.ContainsFunc(saved, named) {
		return fmt.Errorf("%w: a site can have at most %d", ErrInvalidJourney, maxTestPaths)
	}
	return e.store.(JourneyStore).SaveJourney(ctx, targetID, j)
}

// DeleteJourney removes a test path and resolves the issue it opened.
func (e *Engine) DeleteJourney(ctx context.Context, targetID, name string) error {
	e.pathsMu.Lock()
	defer e.pathsMu.Unlock()
	own, saved, err := e.Journeys(ctx, targetID)
	if err != nil {
		return err
	}
	named := func(o Journey) bool { return o.Name == name }
	if !slices.ContainsFunc(saved, named) {
		return ErrJourneyNotFound
	}
	if err := e.store.(JourneyStore).DeleteJourney(ctx, targetID, name); err != nil {
		return err
	}
	if slices.ContainsFunc(own, named) {
		return nil // the issue belongs to the config's path
	}
	_, err = e.store.ResolveIssues(ctx, []string{
		Fingerprint(targetID, TypeJourneyFail, "journey:"+name),
		Fingerprint(targetID, TypeJourneyFail, "browserjourney:"+name),
	})
	return err
}

// resolveDeletedPaths resolves the issues a visit just reported for journeys
// that were deleted while it ran. DeleteJourney removes the path before it
// resolves, so whichever side finishes last resolves the issue.
func (e *Engine) resolveDeletedPaths(ctx context.Context, t *Target, findings []Finding) {
	var failed []Finding
	for _, f := range findings {
		if f.Type == TypeJourneyFail && !f.Pass {
			failed = append(failed, f)
		}
	}
	if len(failed) == 0 {
		return
	}
	own, saved, err := e.Journeys(ctx, t.ID)
	if err != nil {
		return // no test paths to check, or the site itself is gone
	}
	var gone []string
	for _, f := range failed {
		_, name, _ := strings.Cut(f.URLKey, ":")
		named := func(j Journey) bool { return j.Name == name }
		// AutoFlow's journeys are in neither list, so they must not count as deleted.
		if slices.ContainsFunc(t.Journeys, named) && !slices.ContainsFunc(own, named) && !slices.ContainsFunc(saved, named) {
			gone = append(gone, FingerprintOf(t.ID, f))
		}
	}
	if len(gone) == 0 {
		return
	}
	if _, err := e.store.ResolveIssues(ctx, gone); err != nil {
		e.logger.Error("resolving issues of deleted test paths", "err", err)
	}
}

// TryJourney runs a test path once without saving it. It sends real requests
// and submits real forms, but records no run, issue, alert or live event.
func (e *Engine) TryJourney(ctx context.Context, targetID string, j Journey) (TryResult, error) {
	t, j, _, err := e.preparePath(ctx, targetID, j)
	if err != nil {
		return TryResult{}, err
	}
	if e.journeyRunner == nil {
		return TryResult{}, errors.New("no journey runner is set up")
	}
	e.mu.Lock()
	if e.trying[targetID] {
		e.mu.Unlock()
		return TryResult{}, ErrTryRunning
	}
	e.trying[targetID] = true
	e.mu.Unlock()
	defer func() {
		e.mu.Lock()
		delete(e.trying, targetID)
		e.mu.Unlock()
	}()
	ctx, cancel := context.WithTimeout(ctx, tryTimeLimit)
	defer cancel()

	target := *t
	target.Journeys = []Journey{onSite(t, j)}
	persona := e.personas.pickN(&target, 1, func(string) {})[0]
	persona.ThinkMin = 0
	fetcher := e.fetcherFor(&target, persona)
	fetcher.init()
	// Visits keep a persona's cookies; a try must not start logged in.
	fetcher.client.Jar, _ = cookiejar.New(nil)

	res := TryResult{Steps: make([]StepResult, len(j.Steps))}
	for i := range res.Steps {
		res.Steps[i].Status = StepUnreached
	}
	findings, summary, err := e.journeyRunner.Run(ctx, &RunRequest{
		Target:    &target,
		Persona:   persona,
		Fetch:     fetcher,
		NoDelays:  e.cfg.DisableDelays,
		Logger:    e.logger,
		CheckPage: func(context.Context, *Target, *FetchedPage, Fetcher) []Finding { return nil },
		OnStep: func(step int, problem string) {
			res.Steps[step] = StepResult{Status: StepPassed}
			if problem != "" {
				res.Steps[step] = StepResult{Status: StepFailed, Problem: problem}
			}
		},
	})
	for _, f := range findings {
		res.Passed = res.Passed || (f.Type == TypeJourneyFail && f.Pass)
	}
	switch {
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		res.Passed, res.Error = false, fmt.Sprintf("stopped after %s", tryTimeLimit)
	case err != nil:
		res.Error = err.Error()
	default:
		res.Error = summary.Error
	}
	return res, nil
}

// preparePath loads what a test path needs, fills in its saved secrets and
// validates it.
func (e *Engine) preparePath(ctx context.Context, targetID string, j Journey) (*Target, Journey, []Journey, error) {
	js, ok := e.store.(JourneyStore)
	if !ok {
		return nil, j, nil, ErrNoJourneyStore
	}
	t, err := e.getTarget(ctx, targetID)
	if err != nil {
		return nil, j, nil, err
	}
	saved, err := js.ListJourneys(ctx, targetID)
	if err != nil {
		return nil, j, nil, err
	}
	j = cloneJourney(j)
	j.Name = strings.TrimSpace(j.Name)
	// Saved secrets by field, in step order: a path can fill a field twice.
	secrets := map[FillStep][]string{}
	for _, old := range saved {
		if old.Name != j.Name {
			continue
		}
		for _, s := range old.Steps {
			if s.Fill != nil && s.Fill.Secret {
				key := FillStep{Selector: s.Fill.Selector, Label: s.Fill.Label}
				secrets[key] = append(secrets[key], s.Fill.Value)
			}
		}
	}
	for _, s := range j.Steps {
		if s.Fill == nil {
			continue
		}
		s.Fill.Secret = s.Fill.Secret || passwordWords.MatchString(s.Fill.Label+" "+s.Fill.Selector)
		key := FillStep{Selector: s.Fill.Selector, Label: s.Fill.Label}
		if old := secrets[key]; s.Fill.Secret && len(old) > 0 {
			if s.Fill.Value == "" {
				s.Fill.Value = old[0]
			}
			secrets[key] = old[1:]
		}
	}
	if err := validatePath(t, j); err != nil {
		return nil, j, nil, fmt.Errorf("%w: %w", ErrInvalidJourney, err)
	}
	return t, j, saved, nil
}

var passwordWords = regexp.MustCompile(`(?i)passw|passcode|passphrase`)

func validatePath(t *Target, j Journey) error {
	switch {
	case j.Name == "" || j.Name == "." || j.Name == "..": // dots cannot be part of a URL
		return errors.New("it needs a name")
	case len([]rune(j.Name)) > maxPathName:
		return fmt.Errorf("the name is longer than %d characters", maxPathName)
	case len(j.Steps) == 0 || j.Steps[0].Goto == "":
		return errors.New("the first step must open a page")
	case len(j.Steps) > maxPathSteps:
		return fmt.Errorf("it has more than %d steps", maxPathSteps)
	}
	if b, err := json.Marshal(j); err != nil || strings.Contains(string(b), `\u0000`) { // Postgres refuses it
		return errors.New("it contains a character that cannot be saved")
	}
	base, err := url.Parse(t.StartURL)
	if err != nil {
		return err
	}
	for i, s := range j.Steps {
		if why := validateStep(base, s); why != "" {
			return fmt.Errorf("step %d %s", i+1, why)
		}
	}
	return nil
}

func validateStep(base *url.URL, s Step) string {
	actions := 0
	for _, set := range []bool{s.Goto != "", s.Fill != nil, s.Submit != "", s.Click != "", s.ClickText != "", s.Expect != nil, s.Think > 0} {
		if set {
			actions++
		}
	}
	switch {
	case actions == 0:
		return "is empty"
	case actions > 1:
		return "does more than one thing"
	case s.Goto != "":
		// A saved password must never be typed into another site.
		if u, err := base.Parse(s.Goto); err != nil || origin(u) != origin(base) {
			return "opens a page outside " + origin(base)
		}
	case s.Fill != nil:
		if (s.Fill.Label == "") == (s.Fill.Selector == "") {
			return "needs the name of a field"
		}
		if s.Fill.Secret && s.Fill.Value == "" {
			return fmt.Sprintf("needs the value of %q again", s.Fill.Label+s.Fill.Selector)
		}
	case s.Expect != nil:
		e := s.Expect
		if e.Status == 0 && e.Contains == "" && e.NotContains == "" && e.Regex == "" && len(e.Headers) == 0 && e.MaxMS == 0 {
			return "needs something to look for"
		}
		if _, err := regexp.Compile(e.Regex); err != nil {
			return "has an invalid regex"
		}
	}
	return ""
}

// onSite makes the pages a path opens absolute. Runners resolve them against
// the current page, which may be on another site after following a link.
func onSite(t *Target, j Journey) Journey {
	j = cloneJourney(j)
	base, err := url.Parse(t.StartURL)
	for i, s := range j.Steps {
		if s.Goto == "" || err != nil {
			continue
		}
		if u, err := base.Parse(s.Goto); err == nil {
			j.Steps[i].Goto = u.String()
		}
	}
	return j
}

func origin(u *url.URL) string { return strings.ToLower(u.Scheme + "://" + u.Host) }

// NeedsSecret reports whether a saved value is missing, which happens when
// the site moved to another address. Such a path waits until it is typed again.
func (j Journey) NeedsSecret() bool {
	return slices.ContainsFunc(j.Steps, func(s Step) bool { return s.Fill != nil && s.Fill.Secret && s.Fill.Value == "" })
}

func cloneJourney(j Journey) Journey {
	j.Steps = slices.Clone(j.Steps)
	for i, s := range j.Steps {
		if s.Fill != nil {
			fill := *s.Fill
			j.Steps[i].Fill = &fill
		}
	}
	return j
}

// forgetSecrets drops the saved secrets of a target that moves to another
// address, so they are never sent there.
func (e *Engine) forgetSecrets(ctx context.Context, t Target) error {
	js, ok := e.store.(JourneyStore)
	if !ok {
		return nil
	}
	old, err := e.getTarget(ctx, t.ID)
	if errors.Is(err, ErrTargetNotFound) {
		return nil
	}
	if err != nil {
		return err
	}
	from, err1 := url.Parse(old.StartURL)
	to, err2 := url.Parse(t.StartURL)
	if err1 == nil && err2 == nil && origin(from) == origin(to) {
		return nil
	}
	saved, err := js.ListJourneys(ctx, t.ID)
	if err != nil {
		return err
	}
	for _, j := range saved {
		j = cloneJourney(j)
		for _, s := range j.Steps {
			if s.Fill != nil && s.Fill.Secret {
				s.Fill.Value = ""
			}
		}
		if err := js.SaveJourney(ctx, t.ID, j); err != nil {
			return err
		}
	}
	return nil
}

// withTestPaths returns t with its saved test paths after its own journeys.
func (e *Engine) withTestPaths(ctx context.Context, t *Target) *Target {
	js, ok := e.store.(JourneyStore)
	if !ok {
		return t
	}
	saved, err := js.ListJourneys(ctx, t.ID)
	if err != nil {
		e.logger.Error("loading test paths", "target", t.ID, "err", err)
		return t
	}
	all := *t
	all.Journeys = slices.Clone(t.Journeys)
	base, err := url.Parse(t.StartURL)
	for _, j := range saved {
		switch {
		case slices.ContainsFunc(t.Journeys, func(o Journey) bool { return o.Name == j.Name }):
			e.logger.Warn("test path skipped: the config has one with the same name", "target", t.ID, "path", j.Name)
		case j.NeedsSecret():
			e.logger.Warn("test path skipped: a secret must be typed again", "target", t.ID, "path", j.Name)
		// The site may have moved since the path was saved.
		case err != nil || slices.ContainsFunc(j.Steps, func(s Step) bool { return validateStep(base, s) != "" }):
			e.logger.Warn("test path skipped: it no longer fits the site", "target", t.ID, "path", j.Name)
		default:
			all.Journeys = append(all.Journeys, onSite(t, j))
		}
	}
	return &all
}
