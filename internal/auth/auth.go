// Package auth implements the local accounts, login sessions and API tokens
// of the Web UI and API (design ch.18, F-19).
//
// Accounts are kept in <data_dir>/users.json; passwords and API tokens are
// stored as argon2id hashes. Checking a password is behind the
// Authenticator interface so that an external directory (LDAP, RADIUS...)
// can be added later; account state (role, expiry, sessions) stays local.
package auth

import (
	"context"
	"errors"
	"regexp"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/kt-yamaguchi/routevolley/internal/i18n"
)

// Limits.
const (
	MinPasswordLen = 12
	maxPasswordLen = 1024 // bytes
	maxDisplayName = 64   // characters
	MaxFailures    = 5    // consecutive failed logins before the account is locked
	LockDuration   = 15 * time.Minute
	maxTokens      = 50 // per account
	maxTokenName   = 64 // characters
)

var nameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,31}$`)

// Errors.
var (
	// ErrBadCredentials is the only login error shown to the client besides
	// ErrLocked: it does not say whether the user exists, is disabled or
	// has expired (that is written to the audit log).
	ErrBadCredentials = i18n.New("err.auth.bad_credentials")
	ErrNoAccounts     = i18n.New("err.auth.no_accounts")
	ErrNoSession      = i18n.New("err.auth.required")
	ErrLastAdmin      = i18n.New("err.auth.last_admin")
	ErrWrongPassword  = i18n.New("err.auth.wrong_password")
)

// LockedError is returned by Login while an account is locked.
type LockedError struct {
	msg   *i18n.Error
	Until time.Time
}

func (e *LockedError) Error() string         { return e.msg.Error() }
func (e *LockedError) Message() i18n.Message { return e.msg.Message() }

func lockedError(until, now time.Time) *LockedError {
	mins := int((until.Sub(now) + time.Minute - 1) / time.Minute)
	return &LockedError{msg: i18n.New("err.auth.locked", "minutes", max(mins, 1)), Until: until}
}

// LoginFailure says why a login failed, for the audit log only.
type LoginFailure string

const (
	FailUnknownUser LoginFailure = "unknown_user"
	FailBadPassword LoginFailure = "bad_password"
	FailDisabled    LoginFailure = "disabled"
	FailExpired     LoginFailure = "expired"
	FailLocked      LoginFailure = "locked"
	FailNoAccounts  LoginFailure = "no_accounts"
)

// Authenticator checks a user's password. It returns ErrBadCredentials when
// the password does not match or the user is unknown.
type Authenticator interface {
	Authenticate(ctx context.Context, name, password string) error
}

// Local checks passwords against the hashes in users.json.
type Local struct{ Users *Users }

// dummyHash is verified for unknown users so that a login takes as long
// whether the user exists or not.
var (
	dummyOnce sync.Once
	dummyHash string
)

func (l Local) Authenticate(ctx context.Context, name, password string) error {
	a, ok, err := l.Users.Get(name)
	if err != nil {
		return err
	}
	if !ok {
		dummyOnce.Do(func() { dummyHash, _ = Hash("routevolley-dummy-password", PasswordParams) })
		Verify(password, dummyHash)
		return ErrBadCredentials
	}
	match, err := Verify(password, a.PasswordHash)
	if err != nil {
		return err
	}
	if !match {
		return ErrBadCredentials
	}
	return nil
}

// Identity is the authenticated user of a request.
type Identity struct {
	Name        string     `json:"name"`
	DisplayName string     `json:"display_name"`
	Role        Role       `json:"role"`
	MustChange  bool       `json:"must_change"`
	ExpiresAt   *time.Time `json:"expires_at,omitempty"`
}

// IsAdmin reports whether the identity has the admin role.
func (id *Identity) IsAdmin() bool { return id != nil && id.Role == RoleAdmin }

func identity(a *Account) *Identity {
	return &Identity{Name: a.Name, DisplayName: a.DisplayName, Role: a.Role, MustChange: a.MustChange, ExpiresAt: a.ExpiresAt}
}

// Service is the authentication service of the server and the CLI.
type Service struct {
	Users *Users
	Authn Authenticator
	now   func() time.Time

	sessions *sessions
	locks    *lockout
	tokens   tokenCache
}

// NewService creates the service. idle is the session idle timeout.
func NewService(u *Users, idle time.Duration) *Service {
	s := &Service{Users: u, Authn: Local{u}, now: time.Now}
	s.sessions = newSessions(idle, s.clock)
	s.locks = &lockout{m: map[string]*lockState{}}
	s.tokens.m = map[[32]byte]string{}
	return s
}

func (s *Service) clock() time.Time { return s.now() }

// SetClock replaces the clock (for tests).
func (s *Service) SetClock(now func() time.Time) { s.now = now }

// Login checks a user's password and starts a session. On failure the
// LoginFailure says why (for the audit log); the error is ErrBadCredentials,
// a *LockedError or ErrNoAccounts.
func (s *Service) Login(ctx context.Context, name, password, ip string) (*Session, *Identity, LoginFailure, error) {
	now := s.now()
	n, err := s.Users.Count()
	if err != nil {
		return nil, nil, "", err
	}
	if n == 0 {
		return nil, nil, FailNoAccounts, ErrNoAccounts
	}
	a, exists, err := s.Users.Get(name)
	if err != nil {
		return nil, nil, "", err
	}
	var epoch uint64
	if exists {
		epoch = a.Epoch
	}
	if until, locked := s.locks.check(name, epoch, now); locked {
		return nil, nil, FailLocked, lockedError(until, now)
	}
	fail := func(why LoginFailure) (*Session, *Identity, LoginFailure, error) {
		if until, locked := s.locks.fail(name, epoch, now); locked {
			return nil, nil, why, lockedError(until, now)
		}
		return nil, nil, why, ErrBadCredentials
	}
	if err := s.Authn.Authenticate(ctx, name, password); err != nil {
		if !errors.Is(err, ErrBadCredentials) {
			return nil, nil, "", err
		}
		if !exists {
			return fail(FailUnknownUser)
		}
		return fail(FailBadPassword)
	}
	if !exists {
		return fail(FailUnknownUser)
	}
	if a.Disabled {
		return fail(FailDisabled)
	}
	if a.Expired(now) {
		return fail(FailExpired)
	}
	s.locks.reset(name)
	err = s.Users.Update(func(m map[string]*Account) error {
		if x := m[name]; x != nil {
			t := now
			x.LastLogin = &t
			a = x.clone()
		}
		return nil
	})
	if err != nil {
		return nil, nil, "", err
	}
	return s.sessions.add(name, a.Epoch, ip), identity(a), "", nil
}

// Logout ends a session.
func (s *Service) Logout(id string) { s.sessions.remove(id) }

// Session returns the identity of a valid session and, when touch is set,
// counts the request as activity. A session ends when it has been idle for
// too long, or when its account is disabled, expires, is deleted or has its
// password changed.
func (s *Service) Session(id string, touch bool) (*Session, *Identity, error) {
	ss, epoch := s.sessions.get(id, touch)
	if ss == nil {
		return nil, nil, ErrNoSession
	}
	a, ok, err := s.Users.Get(ss.User)
	if err != nil {
		return nil, nil, err
	}
	if !ok || !a.Usable(s.now()) || a.Epoch != epoch {
		s.sessions.remove(id)
		return nil, nil, ErrNoSession
	}
	return ss, identity(a), nil
}

// LockedUntil returns when a locked account is unlocked (zero if it is not
// locked).
func (s *Service) LockedUntil(name string) time.Time {
	a, ok, _ := s.Users.Get(name)
	var epoch uint64
	if ok {
		epoch = a.Epoch
	}
	until, _ := s.locks.check(name, epoch, s.now())
	return until
}

// ---- account management --------------------------------------------------------

// NewAccount describes an account to create.
type NewAccount struct {
	Name        string
	DisplayName string
	Role        Role
	Password    string
	ExpiresAt   *time.Time
	MustChange  bool
}

// CheckPassword checks the password rules.
func CheckPassword(p string) error {
	if utf8.RuneCountInString(p) < MinPasswordLen {
		return i18n.New("err.auth.password_short", "min", MinPasswordLen)
	}
	if len(p) > maxPasswordLen {
		return i18n.New("err.auth.password_long")
	}
	return nil
}

func checkDisplayName(n string) error {
	if utf8.RuneCountInString(n) > maxDisplayName {
		return i18n.New("err.auth.display_name_long", "max", maxDisplayName)
	}
	return nil
}

func checkRole(r Role) error {
	if r != RoleAdmin && r != RoleUser {
		return i18n.New("err.auth.bad_role", "role", string(r))
	}
	return nil
}

func (s *Service) checkExpiry(t *time.Time) error {
	if t != nil && !t.After(s.now()) {
		return i18n.New("err.auth.expiry_past")
	}
	return nil
}

// ValidName reports whether name can be a user name: 1 to 32 characters of
// a-z, 0-9, ".", "_" and "-", starting with a letter or digit.
func ValidName(name string) bool { return nameRe.MatchString(name) }

// AddUser creates an account.
func (s *Service) AddUser(n NewAccount) error {
	if !ValidName(n.Name) {
		return i18n.New("err.auth.bad_name", "name", n.Name)
	}
	if n.DisplayName == "" {
		n.DisplayName = n.Name
	}
	if err := checkDisplayName(n.DisplayName); err != nil {
		return err
	}
	if err := checkRole(n.Role); err != nil {
		return err
	}
	if err := CheckPassword(n.Password); err != nil {
		return err
	}
	if err := s.checkExpiry(n.ExpiresAt); err != nil {
		return err
	}
	h, err := Hash(n.Password, PasswordParams)
	if err != nil {
		return err
	}
	return s.Users.Update(func(m map[string]*Account) error {
		if _, ok := m[n.Name]; ok {
			return i18n.New("err.auth.exists", "name", n.Name)
		}
		before := s.permanentAdmins(m)
		m[n.Name] = &Account{Name: n.Name, DisplayName: n.DisplayName, Role: n.Role, PasswordHash: h,
			MustChange: n.MustChange, ExpiresAt: n.ExpiresAt, CreatedAt: s.now(), Epoch: 1}
		return s.checkAdmins(before, m, n.Role == RoleAdmin)
	})
}

// UserChange is a change of an account by an admin. Nil fields are left as
// they are.
type UserChange struct {
	DisplayName *string
	Role        *Role
	Disabled    *bool
	SetExpiry   bool       // change ExpiresAt (nil: no expiry)
	ExpiresAt   *time.Time // with SetExpiry
	Password    *string    // reset the password
	MustChange  *bool
}

// UpdateUser changes an account. Disabling it or resetting its password
// ends its sessions; a reset also unlocks it.
func (s *Service) UpdateUser(name string, c UserChange) error {
	if c.DisplayName != nil {
		if *c.DisplayName == "" {
			c.DisplayName = &name
		}
		if err := checkDisplayName(*c.DisplayName); err != nil {
			return err
		}
	}
	if c.Role != nil {
		if err := checkRole(*c.Role); err != nil {
			return err
		}
	}
	if c.SetExpiry {
		if err := s.checkExpiry(c.ExpiresAt); err != nil {
			return err
		}
	}
	var hash string
	if c.Password != nil {
		if err := CheckPassword(*c.Password); err != nil {
			return err
		}
		var err error
		if hash, err = Hash(*c.Password, PasswordParams); err != nil {
			return err
		}
	}
	endSessions := false
	err := s.Users.Update(func(m map[string]*Account) error {
		a, ok := m[name]
		if !ok {
			return i18n.New("err.auth.no_user", "name", name)
		}
		before := s.permanentAdmins(m)
		wasAdmin := a.Role == RoleAdmin
		if c.DisplayName != nil {
			a.DisplayName = *c.DisplayName
		}
		if c.Role != nil {
			a.Role = *c.Role
		}
		if c.SetExpiry {
			a.ExpiresAt = c.ExpiresAt
		}
		if c.Disabled != nil && *c.Disabled != a.Disabled {
			a.Disabled = *c.Disabled
			if a.Disabled {
				a.Epoch++
				endSessions = true
			}
		}
		if c.Password != nil {
			a.PasswordHash = hash
			a.Epoch++
			endSessions = true
		}
		if c.MustChange != nil {
			a.MustChange = *c.MustChange
		}
		return s.checkAdmins(before, m, wasAdmin || a.Role == RoleAdmin)
	})
	if err != nil {
		return err
	}
	if endSessions {
		s.sessions.removeUser(name, "")
	}
	if c.Password != nil {
		s.locks.reset(name)
	}
	return nil
}

// DeleteUser deletes an account with its API tokens and ends its sessions.
func (s *Service) DeleteUser(name string) error {
	err := s.Users.Update(func(m map[string]*Account) error {
		a, ok := m[name]
		if !ok {
			return i18n.New("err.auth.no_user", "name", name)
		}
		before := s.permanentAdmins(m)
		delete(m, name)
		return s.checkAdmins(before, m, a.Role == RoleAdmin)
	})
	if err == nil {
		s.sessions.removeUser(name, "")
		s.locks.reset(name)
	}
	return err
}

// ChangePassword changes a user's own password after checking the current
// one. The user's other sessions end; keep (the session making the change,
// may be empty) stays valid. API tokens stay valid.
func (s *Service) ChangePassword(name, current, newPassword, keep string) error {
	if err := CheckPassword(newPassword); err != nil {
		return err
	}
	if err := s.Authn.Authenticate(context.Background(), name, current); err != nil {
		if errors.Is(err, ErrBadCredentials) {
			return ErrWrongPassword
		}
		return err
	}
	if current == newPassword {
		return i18n.New("err.auth.same_password")
	}
	h, err := Hash(newPassword, PasswordParams)
	if err != nil {
		return err
	}
	var epoch uint64
	err = s.Users.Update(func(m map[string]*Account) error {
		a, ok := m[name]
		if !ok {
			return i18n.New("err.auth.no_user", "name", name)
		}
		a.PasswordHash, a.MustChange = h, false
		a.Epoch++
		epoch = a.Epoch
		return nil
	})
	if err != nil {
		return err
	}
	s.sessions.removeUser(name, keep)
	s.sessions.setEpoch(keep, epoch)
	return nil
}

// permanentAdmins counts the enabled admins without an expiry date.
func (s *Service) permanentAdmins(m map[string]*Account) int {
	n := 0
	for _, a := range m {
		if a.Role == RoleAdmin && !a.Disabled && a.ExpiresAt == nil {
			n++
		}
	}
	return n
}

// checkAdmins refuses a change that leaves no enabled admin without an
// expiry date, when there was one before or the change concerns an admin
// (the last admin cannot be disabled, deleted, demoted or given an expiry
// date, and the first admin cannot be created disabled or expiring).
func (s *Service) checkAdmins(before int, after map[string]*Account, touchesAdmin bool) error {
	if s.permanentAdmins(after) == 0 && (before > 0 || touchesAdmin) {
		return ErrLastAdmin
	}
	return nil
}

// UserInfo is an account as shown to admins (without secrets).
type UserInfo struct {
	Name        string     `json:"name"`
	DisplayName string     `json:"display_name"`
	Role        Role       `json:"role"`
	Disabled    bool       `json:"disabled"`
	Expired     bool       `json:"expired"`
	ExpiresAt   *time.Time `json:"expires_at,omitempty"`
	MustChange  bool       `json:"must_change"`
	LastLogin   *time.Time `json:"last_login,omitempty"`
	CreatedAt   time.Time  `json:"created_at"`
	LockedUntil *time.Time `json:"locked_until,omitempty"`
	Tokens      int        `json:"tokens"`
}

// ListUsers returns all accounts.
func (s *Service) ListUsers() ([]UserInfo, error) {
	l, err := s.Users.List()
	if err != nil {
		return nil, err
	}
	now := s.now()
	out := make([]UserInfo, 0, len(l))
	for _, a := range l {
		ui := UserInfo{Name: a.Name, DisplayName: a.DisplayName, Role: a.Role, Disabled: a.Disabled, Expired: a.Expired(now),
			ExpiresAt: a.ExpiresAt, MustChange: a.MustChange, LastLogin: a.LastLogin, CreatedAt: a.CreatedAt, Tokens: len(a.Tokens)}
		if until, locked := s.locks.check(a.Name, a.Epoch, now); locked {
			ui.LockedUntil = &until
		}
		out = append(out, ui)
	}
	return out, nil
}

// ---- failed login lockout -------------------------------------------------------

type lockState struct {
	fails int
	until time.Time
	epoch uint64 // a password reset (new epoch) clears the lock
}

// lockout counts consecutive failed logins per user name (existing or not,
// so that the lock does not tell which names exist). It is kept in memory.
type lockout struct {
	mu sync.Mutex
	m  map[string]*lockState
}

func (l *lockout) entry(name string, epoch uint64, now time.Time) *lockState {
	e := l.m[name]
	if e != nil && (e.epoch != epoch || (!e.until.IsZero() && !now.Before(e.until))) {
		delete(l.m, name)
		e = nil
	}
	return e
}

func (l *lockout) check(name string, epoch uint64, now time.Time) (time.Time, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if e := l.entry(name, epoch, now); e != nil && !e.until.IsZero() {
		return e.until, true
	}
	return time.Time{}, false
}

func (l *lockout) fail(name string, epoch uint64, now time.Time) (time.Time, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	e := l.entry(name, epoch, now)
	if e == nil {
		if len(l.m) >= 10000 { // bound the memory used by guessed names
			for k, v := range l.m {
				if v.until.IsZero() {
					delete(l.m, k)
				}
			}
		}
		e = &lockState{epoch: epoch}
		l.m[name] = e
	}
	e.fails++
	if e.fails >= MaxFailures {
		e.until = now.Add(LockDuration)
		return e.until, true
	}
	return time.Time{}, false
}

func (l *lockout) reset(name string) {
	l.mu.Lock()
	delete(l.m, name)
	l.mu.Unlock()
}
