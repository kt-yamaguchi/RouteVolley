package api

import (
	"errors"
	"net/http"
	"strings"

	"github.com/kt-yamaguchi/routevolley/internal/config"
	"github.com/kt-yamaguchi/routevolley/internal/engine"
	"github.com/kt-yamaguchi/routevolley/internal/i18n"
)

// injectValidation reports whether route injection settings can be
// started, with the address ranges of the routes and the AS_PATH to send.
type injectValidation struct {
	OK      bool                 `json:"ok"`
	Error   string               `json:"error,omitempty"`    // in the language of the request
	ErrorID string               `json:"error_id,omitempty"` // message ID of Error
	Config  *config.InjectConfig `json:"config,omitempty"`
	Routes  int                  `json:"routes,omitempty"`
	ASPath  string               `json:"as_path,omitempty"`
	Plans   []engine.FamilyPlan  `json:"plans,omitempty"`
	// Warnings are problems that do not prevent starting.
	Warnings []i18n.Message `json:"warnings,omitempty"`
}

func (s *Server) checkInject(r *http.Request, c *config.InjectConfig) injectValidation {
	addrs, err := s.eng.PortAddrs()
	var p *engine.InjectPlan
	if err == nil {
		p, err = engine.PlanInject(*c, addrs)
	}
	if err != nil {
		e := newAPIError(r, err)
		return injectValidation{Error: e.Error, ErrorID: e.ErrorID, Config: c}
	}
	v := injectValidation{OK: true, Config: c, ASPath: config.FormatASPath(p.ASPath), Plans: p.Plans, Warnings: p.Resolved.Warnings}
	for _, fp := range p.Plans {
		v.Routes += fp.Count
	}
	return v
}

func (s *Server) getInjectConfig(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.st.LoadInject())
}

// putInjectConfig saves the current injection settings (even when they do
// not validate, as the test settings do) and returns the validation.
func (s *Server) putInjectConfig(w http.ResponseWriter, r *http.Request) {
	b, err := readBody(r)
	if err != nil {
		writeErr(w, r, http.StatusBadRequest, err)
		return
	}
	c, err := config.ParseInject(b)
	if err != nil {
		writeErr(w, r, http.StatusBadRequest, err)
		return
	}
	if err := s.st.SaveInject(c); err != nil {
		writeErr(w, r, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, s.checkInject(r, c))
}

func (s *Server) validateInject(w http.ResponseWriter, r *http.Request) {
	b, err := readBody(r)
	if err != nil {
		writeErr(w, r, http.StatusBadRequest, err)
		return
	}
	c, err := config.ParseInject(b)
	if err != nil {
		e := newAPIError(r, err)
		writeJSON(w, http.StatusOK, injectValidation{Error: e.Error, ErrorID: e.ErrorID})
		return
	}
	writeJSON(w, http.StatusOK, s.checkInject(r, c))
}

// startInject starts route injection with the body's settings, or the
// current settings when the body is empty. Settings given in the body are
// saved as the current ones once the injection has started.
func (s *Server) startInject(w http.ResponseWriter, r *http.Request) {
	b, err := readBody(r)
	if err != nil {
		writeErr(w, r, http.StatusBadRequest, err)
		return
	}
	c := s.st.LoadInject()
	explicit := false
	switch strings.TrimSpace(string(b)) {
	case "", "{}", "null":
	default:
		if c, err = config.ParseInject(b); err != nil {
			writeErr(w, r, http.StatusBadRequest, err)
			return
		}
		explicit = true
	}
	// Route injection is shown with who started it, but is not written to
	// the operation log (design ch.18).
	if err := s.eng.InjectStart(*c, from(r).actor()); err != nil {
		var code int
		if errors.Is(err, engine.ErrTestRunning) || errors.Is(err, engine.ErrInjectBusy) {
			code = http.StatusConflict
		} else {
			code = portErrStatus(err) // 409 when the ports are held, 500 when applying failed
		}
		writeErr(w, r, code, err)
		return
	}
	if explicit {
		_ = s.st.SaveInject(c)
	}
	writeJSON(w, http.StatusAccepted, s.eng.InjectStatus())
}

// stopInject stops route injection; one started by another user only with
// ?force=1, as for tests.
func (s *Server) stopInject(w http.ResponseWriter, r *http.Request) {
	if by := s.eng.InjectStatus().StartedBy; by != nil && s.eng.InjectStatus().State != engine.InjStopped && !s.mayStop(r, by) {
		writeJSON(w, http.StatusConflict, otherStarter(r, "err.api.inject_started_by_other", by))
		return
	}
	if err := s.eng.InjectStop(); err != nil {
		writeErr(w, r, http.StatusConflict, err)
		return
	}
	writeJSON(w, http.StatusAccepted, s.eng.InjectStatus())
}

func (s *Server) injectStatus(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.eng.InjectStatus())
}
