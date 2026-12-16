package api

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"github.com/kt-yamaguchi/routevolley/internal/audit"
	"github.com/kt-yamaguchi/routevolley/internal/i18n"
	"github.com/kt-yamaguchi/routevolley/internal/netcfg"
)

// portsReply is the reply of PUT /api/ports/{port}: what was changed and the
// new state of both ports.
type portsReply struct {
	Changes []i18n.Message `json:"changes"`
	Status  netcfg.Status  `json:"status"`
}

// getPorts returns the port settings and the kernel state of ports A and B.
func (s *Server) getPorts(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.ports.Status())
}

// putPort changes and applies the settings of port "a" or "b". Only these
// two names are accepted: the interfaces come from the system configuration.
func (s *Server) putPort(w http.ResponseWriter, r *http.Request) {
	port := r.PathValue("port")
	if !netcfg.ValidPort(port) {
		writeErr(w, r, http.StatusNotFound, i18n.New("err.ports.port", "value", port))
		return
	}
	b, err := readBody(r)
	if err != nil {
		writeErr(w, r, http.StatusBadRequest, err)
		return
	}
	var ps netcfg.PortSettings
	dec := json.NewDecoder(strings.NewReader(string(b)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&ps); err != nil {
		writeErr(w, r, http.StatusBadRequest, i18n.New("err.ports.json", "err", err))
		return
	}
	target := netcfg.PortLabel(port)
	old := netcfg.PortSettings{}
	if f, _, err := s.ports.Store().Load(); err == nil {
		old = f.Get(port)
	}
	detail := i18n.M("ui.audit.detail.port_set", "old", netcfg.DescribeSettings(old), "new", netcfg.DescribeSettings(ps))
	if s.eng.Busy() {
		s.recordDetail(r, audit.OpPortSet, target, &detail, netcfg.ErrBusy)
		writeErr(w, r, http.StatusConflict, netcfg.ErrBusy)
		return
	}
	changes, err := s.ports.Set(port, ps)
	s.recordDetail(r, audit.OpPortSet, target, &detail, err)
	if err != nil {
		writeErr(w, r, portErrStatus(err), err)
		return
	}
	if changes == nil {
		changes = []i18n.Message{}
	}
	writeJSON(w, http.StatusOK, portsReply{Changes: changes, Status: s.ports.Status()})
}

// portErrStatus is the HTTP status of a port settings error: 409 while the
// ports are in use, 500 when reading, writing or applying failed, 400 for
// settings that do not pass the checks.
func portErrStatus(err error) int {
	switch {
	case errors.Is(err, netcfg.ErrBusy):
		return http.StatusConflict
	}
	switch i18n.ID(err) {
	case "err.ports.apply", "err.ports.read", "err.ports.write", "err.ports.read_kernel":
		return http.StatusInternalServerError
	}
	return http.StatusBadRequest
}
