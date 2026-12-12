package auth

import (
	"encoding/json"
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

// Role is the permission level of an account. There are only two: a user
// runs tests and route injection; an admin also manages accounts and reads
// the audit log.
type Role string

const (
	RoleAdmin Role = "admin"
	RoleUser  Role = "user"
)

// Token is an API token of an account. Only the hash of its secret is kept.
type Token struct {
	ID        string     `json:"id"`
	Name      string     `json:"name"`
	Hash      string     `json:"hash"`
	CreatedAt time.Time  `json:"created_at"`
	ExpiresAt *time.Time `json:"expires_at,omitempty"`
}

// Expired reports whether the token has expired at now.
func (t *Token) Expired(now time.Time) bool { return t.ExpiresAt != nil && !now.Before(*t.ExpiresAt) }

// Account is a local account as saved in <data_dir>/users.json.
type Account struct {
	Name         string     `json:"name"`
	DisplayName  string     `json:"display_name"`
	Role         Role       `json:"role"`
	PasswordHash string     `json:"password_hash"`
	MustChange   bool       `json:"must_change,omitempty"` // change the password at the next login
	Disabled     bool       `json:"disabled,omitempty"`
	ExpiresAt    *time.Time `json:"expires_at,omitempty"`
	LastLogin    *time.Time `json:"last_login,omitempty"`
	CreatedAt    time.Time  `json:"created_at"`
	// Epoch changes whenever the account's sessions must end (password
	// changed, account disabled); a session remembers the epoch it began in.
	Epoch  uint64  `json:"epoch"`
	Tokens []Token `json:"tokens,omitempty"`
}

// Expired reports whether the account has expired at now.
func (a *Account) Expired(now time.Time) bool { return a.ExpiresAt != nil && !now.Before(*a.ExpiresAt) }

// Usable reports whether the account may log in and use sessions and tokens.
func (a *Account) Usable(now time.Time) bool { return !a.Disabled && !a.Expired(now) }

func (a *Account) clone() *Account {
	c := *a
	c.Tokens = slices.Clone(a.Tokens)
	return &c
}

type usersFile struct {
	Users []*Account `json:"users"`
}

// Users is the account file <data_dir>/users.json (mode 0600). Every
// change is made under a file lock, on the current content of the file, and
// written to a temporary file that is renamed over the old one, so the
// running server and the `routevolley user` commands can both change it.
// The server reloads the file when it changes on disk.
type Users struct {
	path string
	mu   sync.Mutex
	mod  time.Time
	size int64
	m    map[string]*Account
}

// OpenUsers opens the account file in dir (the data directory). A missing
// file means no accounts.
func OpenUsers(dir string) (*Users, error) {
	u := &Users{path: filepath.Join(dir, "users.json")}
	u.mu.Lock()
	defer u.mu.Unlock()
	if err := u.reload(true); err != nil {
		return nil, err
	}
	return u, nil
}

// Path returns the path of the account file.
func (u *Users) Path() string { return u.path }

// reload reads the file if it changed since it was last read (or always
// when force is set). u.mu must be held.
func (u *Users) reload(force bool) error {
	fi, err := os.Stat(u.path)
	if errors.Is(err, fs.ErrNotExist) {
		u.m, u.mod, u.size = map[string]*Account{}, time.Time{}, 0
		return nil
	}
	if err != nil {
		return err
	}
	if !force && u.m != nil && fi.ModTime().Equal(u.mod) && fi.Size() == u.size {
		return nil
	}
	b, err := os.ReadFile(u.path)
	if err != nil {
		return err
	}
	var f usersFile
	if err := json.Unmarshal(b, &f); err != nil {
		return err
	}
	m := make(map[string]*Account, len(f.Users))
	for _, a := range f.Users {
		if a != nil && a.Name != "" {
			m[a.Name] = a
		}
	}
	u.m, u.mod, u.size = m, fi.ModTime(), fi.Size()
	return nil
}

func (u *Users) current() (map[string]*Account, error) {
	if err := u.reload(false); err != nil {
		return nil, err
	}
	return u.m, nil
}

// Get returns a copy of an account.
func (u *Users) Get(name string) (*Account, bool, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	m, err := u.current()
	if err != nil {
		return nil, false, err
	}
	a, ok := m[name]
	if !ok {
		return nil, false, nil
	}
	return a.clone(), true, nil
}

// List returns copies of all accounts sorted by name.
func (u *Users) List() ([]*Account, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	m, err := u.current()
	if err != nil {
		return nil, err
	}
	out := make([]*Account, 0, len(m))
	for _, a := range m {
		out = append(out, a.clone())
	}
	slices.SortFunc(out, func(a, b *Account) int { return strings.Compare(a.Name, b.Name) })
	return out, nil
}

// Count returns the number of accounts.
func (u *Users) Count() (int, error) {
	u.mu.Lock()
	defer u.mu.Unlock()
	m, err := u.current()
	return len(m), err
}

// Update applies fn to a copy of the current accounts and saves the result.
// Nothing is saved when fn returns an error.
func (u *Users) Update(fn func(m map[string]*Account) error) error {
	u.mu.Lock()
	defer u.mu.Unlock()
	unlock, err := LockFile(u.path + ".lock")
	if err != nil {
		return err
	}
	defer unlock()
	if err := u.reload(true); err != nil {
		return err
	}
	m := make(map[string]*Account, len(u.m))
	for k, a := range u.m {
		m[k] = a.clone()
	}
	if err := fn(m); err != nil {
		return err
	}
	if err := u.write(m); err != nil {
		return err
	}
	return u.reload(true)
}

func (u *Users) write(m map[string]*Account) error {
	f := usersFile{Users: make([]*Account, 0, len(m))}
	for _, k := range slices.Sorted(maps.Keys(m)) {
		f.Users = append(f.Users, m[k])
	}
	b, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(u.path), ".users-*.json")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(append(b, '\n')); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), u.path)
}
