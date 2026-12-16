package netcfg

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/kt-yamaguchi/routevolley/internal/i18n"
)

// FileName is the name of the port settings file in the data directory.
const FileName = "ports.json"

// ErrBusy is returned when the ports are in use by a test or route injection
// (of this or another process) and their settings cannot be changed.
var ErrBusy = i18n.New("err.ports.busy")

// Store reads and writes <data_dir>/ports.json. Writers hold the port lock
// (<data_dir>/ports.lock) exclusively; tests and route injection hold it
// shared while they use the ports, so that neither `routevolley serve` nor
// `routevolley port set` changes the ports under them.
type Store struct {
	dir string
}

// NewStore returns the store of a data directory.
func NewStore(dataDir string) *Store { return &Store{dir: dataDir} }

// Path returns the path of ports.json.
func (s *Store) Path() string { return filepath.Join(s.dir, FileName) }

// Load reads ports.json. exists is false when there is no file yet.
func (s *Store) Load() (f *File, exists bool, err error) {
	b, err := os.ReadFile(s.Path())
	if errors.Is(err, fs.ErrNotExist) {
		return &File{}, false, nil
	}
	if err != nil {
		return nil, false, i18n.New("err.ports.read", "path", s.Path(), "err", err)
	}
	f = &File{}
	dec := json.NewDecoder(strings.NewReader(string(b)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(f); err != nil {
		return nil, true, i18n.New("err.ports.read", "path", s.Path(), "err", err)
	}
	return f, true, nil
}

// save writes ports.json (mode 0600) through a temporary file and a rename.
// The caller holds the port lock exclusively.
func (s *Store) save(f *File) error {
	if f.Created == nil {
		f.Created = []CreatedVLAN{}
	}
	b, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(s.dir, 0o755); err != nil {
		return i18n.New("err.ports.write", "path", s.Path(), "err", err)
	}
	tmp, err := os.CreateTemp(s.dir, ".ports-*.json")
	if err != nil {
		return i18n.New("err.ports.write", "path", s.Path(), "err", err)
	}
	defer os.Remove(tmp.Name())
	err = tmp.Chmod(0o600)
	if err == nil {
		_, err = tmp.Write(append(b, '\n'))
	}
	if err == nil {
		err = tmp.Sync()
	}
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp.Name(), s.Path())
	}
	if err != nil {
		return i18n.New("err.ports.write", "path", s.Path(), "err", err)
	}
	return nil
}

// Lease is a hold of the port lock.
type Lease struct {
	f *os.File
}

// lockExclusive takes the port lock exclusively without waiting. It fails
// with ErrBusy while a test or route injection holds it.
func (s *Store) lockExclusive() (*Lease, error) {
	if err := os.MkdirAll(s.dir, 0o755); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(s.dir, "ports.lock"), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, err
	}
	ok, err := flockTry(f, true)
	if err != nil {
		f.Close()
		return nil, err
	}
	if !ok {
		f.Close()
		return nil, ErrBusy
	}
	return &Lease{f: f}, nil
}

// downgrade turns an exclusive hold into a shared one.
func (l *Lease) downgrade() error { return flockShared(l.f) }

// Release releases the lock. It may be called on a nil lease.
func (l *Lease) Release() {
	if l == nil || l.f == nil {
		return
	}
	flockUnlock(l.f)
	l.f.Close()
	l.f = nil
}
