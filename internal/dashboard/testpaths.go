package dashboard

import (
	"encoding/json"
	"errors"
	"net/http"
	"slices"

	"github.com/s-Himansh/synthusers"
)

const maxPathBytes = 64 << 10

// testPath is one journey as the API shows it.
type testPath struct {
	synthusers.Journey
	Source string `json:"source"`           // config | dashboard
	Paused string `json:"paused,omitempty"` // why visits skip it: same_name | needs_secret
}

// testPathRoutes lets people list, save, delete and try journeys.
func testPathRoutes(mux *http.ServeMux, e *synthusers.Engine) {
	mux.HandleFunc("GET /api/targets/{id}/journeys", func(w http.ResponseWriter, r *http.Request) {
		own, saved, err := e.Journeys(r.Context(), r.PathValue("id"))
		if err != nil {
			pathError(w, err)
			return
		}
		out := []testPath{}
		for _, j := range own {
			out = append(out, testPath{Journey: hideValues(j, false), Source: "config"})
		}
		for _, j := range saved {
			p := testPath{Journey: hideValues(j, true), Source: "dashboard"}
			if slices.ContainsFunc(own, func(o synthusers.Journey) bool { return o.Name == j.Name }) {
				p.Paused = "same_name"
			} else if j.NeedsSecret() {
				p.Paused = "needs_secret"
			}
			out = append(out, p)
		}
		writeJSON(w, out, nil)
	})

	mux.HandleFunc("PUT /api/targets/{id}/journeys/{name}", func(w http.ResponseWriter, r *http.Request) {
		j, ok := readPath(w, r)
		if !ok {
			return
		}
		j.Name = r.PathValue("name")
		if err := e.SaveJourney(r.Context(), r.PathValue("id"), j); err != nil {
			pathError(w, err)
			return
		}
		writeJSON(w, map[string]string{"saved": j.Name}, nil)
	})

	mux.HandleFunc("DELETE /api/targets/{id}/journeys/{name}", func(w http.ResponseWriter, r *http.Request) {
		if err := e.DeleteJourney(r.Context(), r.PathValue("id"), r.PathValue("name")); err != nil {
			pathError(w, err)
			return
		}
		writeJSON(w, map[string]string{"deleted": r.PathValue("name")}, nil)
	})

	mux.HandleFunc("POST /api/targets/{id}/journeys/try", func(w http.ResponseWriter, r *http.Request) {
		j, ok := readPath(w, r)
		if !ok {
			return
		}
		res, err := e.TryJourney(r.Context(), r.PathValue("id"), j)
		if err != nil {
			pathError(w, err)
			return
		}
		writeJSON(w, res, nil)
	})
}

func readPath(w http.ResponseWriter, r *http.Request) (synthusers.Journey, bool) {
	var j synthusers.Journey
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxPathBytes))
	dec.DisallowUnknownFields() // a misspelt key must not silently drop part of a step
	err := dec.Decode(&j)
	var tooBig *http.MaxBytesError
	switch {
	case errors.As(err, &tooBig):
		httpError(w, http.StatusRequestEntityTooLarge, "the test path is larger than 64 KB")
	case err != nil:
		httpError(w, http.StatusBadRequest, "invalid JSON: "+err.Error())
	}
	return j, err == nil
}

func pathError(w http.ResponseWriter, err error) {
	code := http.StatusInternalServerError
	switch {
	case errors.Is(err, synthusers.ErrInvalidJourney):
		code = http.StatusBadRequest
	case errors.Is(err, synthusers.ErrTargetNotFound), errors.Is(err, synthusers.ErrJourneyNotFound):
		code = http.StatusNotFound
	case errors.Is(err, synthusers.ErrTryRunning):
		code = http.StatusConflict
	case errors.Is(err, synthusers.ErrNoJourneyStore):
		code = http.StatusNotImplemented
	}
	httpError(w, code, err.Error())
}

// hideValues blanks what a journey types into forms: everything, or only the
// secrets. It copies what it blanks, because stores may share j's steps.
func hideValues(j synthusers.Journey, onlySecrets bool) synthusers.Journey {
	j.Steps = slices.Clone(j.Steps)
	for i, s := range j.Steps {
		if s.Fill != nil && (s.Fill.Secret || !onlySecrets) {
			fill := *s.Fill
			fill.Value = ""
			j.Steps[i].Fill = &fill
		}
	}
	return j
}
