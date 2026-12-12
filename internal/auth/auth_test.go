package auth

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestMain(m *testing.M) {
	// Small parameters keep the tests fast; the format is the same.
	PasswordParams = Params{Memory: 64, Time: 1, Threads: 1, KeyLen: 32, SaltLen: 16}
	TokenParams = PasswordParams
	os.Exit(m.Run())
}

const pw = "correct horse battery"

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) now() time.Time      { c.mu.Lock(); defer c.mu.Unlock(); return c.t }
func (c *clock) add(d time.Duration) { c.mu.Lock(); c.t = c.t.Add(d); c.mu.Unlock() }

func newService(t *testing.T) (*Service, *clock, string) {
	t.Helper()
	dir := t.TempDir()
	u, err := OpenUsers(dir)
	if err != nil {
		t.Fatal(err)
	}
	s := NewService(u, 480*time.Minute)
	c := &clock{t: time.Date(2026, 12, 12, 10, 0, 0, 0, time.Local)}
	s.SetClock(c.now)
	return s, c, dir
}

func mustAdd(t *testing.T, s *Service, name string, role Role) {
	t.Helper()
	if err := s.AddUser(NewAccount{Name: name, Role: role, Password: pw}); err != nil {
		t.Fatal(err)
	}
}

func TestHashVerify(t *testing.T) {
	h, err := Hash("secret password", PasswordParams)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(h, "$argon2id$v=19$m=64,t=1,p=1$") {
		t.Fatalf("format %q", h)
	}
	h2, _ := Hash("secret password", PasswordParams)
	if h == h2 {
		t.Fatal("same salt twice")
	}
	if ok, err := Verify("secret password", h); !ok || err != nil {
		t.Fatal("password not verified", err)
	}
	if ok, _ := Verify("secret passwore", h); ok {
		t.Fatal("wrong password verified")
	}
	for _, bad := range []string{"", "$argon2i$v=19$m=64,t=1,p=1$AAAA$AAAA", "$argon2id$v=19$m=64,t=1,p=1$!!$AAAA", "plain"} {
		if _, err := Verify("x", bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
	// Hashes made with the production parameters verify with them.
	h, _ = Hash("pw", Params{Memory: 19 * 1024, Time: 2, Threads: 1, KeyLen: 32, SaltLen: 16})
	if ok, _ := Verify("pw", h); !ok {
		t.Fatal("token params")
	}
}

func TestUsersFile(t *testing.T) {
	s, _, dir := newService(t)
	mustAdd(t, s, "alice", RoleAdmin)
	fi, err := os.Stat(filepath.Join(dir, "users.json"))
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v", fi.Mode())
	}
	b, _ := os.ReadFile(filepath.Join(dir, "users.json"))
	if strings.Contains(string(b), pw) || !strings.Contains(string(b), "$argon2id$") {
		t.Fatal("password not hashed")
	}
	// A second instance (the CLI) sees and changes the same file, and the
	// first one notices.
	u2, _ := OpenUsers(dir)
	s2 := NewService(u2, time.Hour)
	if a, ok, _ := u2.Get("alice"); !ok || a.Role != RoleAdmin || a.DisplayName != "alice" {
		t.Fatalf("second instance %+v", a)
	}
	mustAdd(t, s2, "bob", RoleUser)
	time.Sleep(10 * time.Millisecond)
	if _, ok, _ := s.Users.Get("bob"); !ok {
		t.Fatal("change by another instance not seen")
	}
	if err := s.AddUser(NewAccount{Name: "bob", Role: RoleUser, Password: pw}); err == nil {
		t.Fatal("duplicate accepted")
	}
	for _, n := range []string{"", "Bob", "-x", "a b", strings.Repeat("a", 33), "日本"} {
		if err := s.AddUser(NewAccount{Name: n, Role: RoleUser, Password: pw}); err == nil {
			t.Errorf("name %q accepted", n)
		}
	}
	if err := s.AddUser(NewAccount{Name: "carol", Role: RoleUser, Password: "short pass"}); err == nil || !strings.Contains(err.Error(), "12") {
		t.Fatalf("short password: %v", err)
	}
	if err := s.AddUser(NewAccount{Name: "carol", Role: "root", Password: pw}); err == nil {
		t.Fatal("bad role accepted")
	}
	if n, _ := s.Users.Count(); n != 2 {
		t.Fatalf("count %d", n)
	}
}

func TestLoginAndLockout(t *testing.T) {
	s, c, _ := newService(t)
	ctx := context.Background()
	if _, _, why, err := s.Login(ctx, "alice", pw, "10.0.0.1"); !errors.Is(err, ErrNoAccounts) || why != FailNoAccounts {
		t.Fatalf("no accounts: %v %v", why, err)
	}
	mustAdd(t, s, "alice", RoleAdmin)
	sess, id, _, err := s.Login(ctx, "alice", pw, "10.0.0.1")
	if err != nil || id.Name != "alice" || !id.IsAdmin() || sess.IP != "10.0.0.1" {
		t.Fatalf("login: %+v %v", id, err)
	}
	if a, _, _ := s.Users.Get("alice"); a.LastLogin == nil || !a.LastLogin.Equal(c.now()) {
		t.Fatal("last login not recorded")
	}
	if _, _, why, err := s.Login(ctx, "nobody", pw, ""); !errors.Is(err, ErrBadCredentials) || why != FailUnknownUser {
		t.Fatalf("unknown user: %v %v", why, err)
	}
	// Four failures, then a success resets the count.
	for range 4 {
		if _, _, why, err := s.Login(ctx, "alice", "wrong password!", ""); !errors.Is(err, ErrBadCredentials) || why != FailBadPassword {
			t.Fatal(why, err)
		}
	}
	if _, _, _, err := s.Login(ctx, "alice", pw, ""); err != nil {
		t.Fatal("reset failed", err)
	}
	// Five consecutive failures lock the account for 15 minutes, even with
	// the right password.
	for i := range 5 {
		_, _, _, err := s.Login(ctx, "alice", "wrong password!", "")
		var le *LockedError
		if (i == 4) != errors.As(err, &le) {
			t.Fatalf("attempt %d: %v", i+1, err)
		}
		if i == 4 && (!le.Until.Equal(c.now().Add(15*time.Minute)) || !strings.Contains(le.Error(), "15")) {
			t.Fatalf("lock %v %q", le.Until, le.Error())
		}
	}
	_, _, why, err := s.Login(ctx, "alice", pw, "")
	var le *LockedError
	if !errors.As(err, &le) || why != FailLocked {
		t.Fatalf("locked login: %v %v", why, err)
	}
	if l, _ := s.ListUsers(); l[0].LockedUntil == nil {
		t.Fatal("lock not listed")
	}
	c.add(14 * time.Minute)
	if _, _, _, err := s.Login(ctx, "alice", pw, ""); !errors.As(err, &le) || !strings.Contains(err.Error(), "1 minute") {
		t.Fatalf("still locked: %v", err)
	}
	c.add(time.Minute)
	if _, _, _, err := s.Login(ctx, "alice", pw, ""); err != nil {
		t.Fatal("not unlocked after 15 minutes", err)
	}
	// Unknown names lock as well (the lock does not reveal which exist).
	for range 5 {
		s.Login(ctx, "ghost", pw, "")
	}
	if _, _, _, err := s.Login(ctx, "ghost", pw, ""); !errors.As(err, &le) {
		t.Fatal("unknown name not locked", err)
	}
	// A password reset by an admin unlocks.
	mustAdd(t, s, "bob", RoleUser)
	for range 5 {
		s.Login(ctx, "bob", "wrong password!", "")
	}
	np := "another long password"
	if err := s.UpdateUser("bob", UserChange{Password: &np}); err != nil {
		t.Fatal(err)
	}
	if _, _, _, err := s.Login(ctx, "bob", np, ""); err != nil {
		t.Fatal("reset did not unlock", err)
	}
}

func TestExpiryAndDisable(t *testing.T) {
	s, c, _ := newService(t)
	ctx := context.Background()
	mustAdd(t, s, "admin", RoleAdmin)
	exp := c.now().Add(2 * time.Hour)
	if err := s.AddUser(NewAccount{Name: "vendor", Role: RoleUser, Password: pw, ExpiresAt: &exp}); err != nil {
		t.Fatal(err)
	}
	past := c.now().Add(-time.Hour)
	if err := s.AddUser(NewAccount{Name: "late", Role: RoleUser, Password: pw, ExpiresAt: &past}); err == nil {
		t.Fatal("expiry in the past accepted")
	}
	sess, _, _, err := s.Login(ctx, "vendor", pw, "")
	if err != nil {
		t.Fatal(err)
	}
	secret, _, err := s.CreateToken("vendor", "ci", nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.TokenAuth(secret); err != nil {
		t.Fatal(err)
	}
	c.add(2 * time.Hour)
	// Expired: no login, and its session and tokens stop working at once.
	if _, _, why, err := s.Login(ctx, "vendor", pw, ""); !errors.Is(err, ErrBadCredentials) || why != FailExpired {
		t.Fatalf("expired login: %v %v", why, err)
	}
	if _, _, err := s.Session(sess.ID, true); !errors.Is(err, ErrNoSession) {
		t.Fatal("session of expired account still valid")
	}
	select {
	case <-sess.Done():
	default:
		t.Fatal("session not closed")
	}
	if _, _, err := s.TokenAuth(secret); !errors.Is(err, ErrBadToken) {
		t.Fatal("token of expired account still valid")
	}
	if l, _ := s.ListUsers(); !l[1].Expired || l[1].ExpiresAt == nil {
		t.Fatalf("list %+v", l[1])
	}
	// Extending the expiry makes it usable again.
	later := c.now().Add(24 * time.Hour)
	if err := s.UpdateUser("vendor", UserChange{SetExpiry: true, ExpiresAt: &later}); err != nil {
		t.Fatal(err)
	}
	sess, _, _, err = s.Login(ctx, "vendor", pw, "")
	if err != nil {
		t.Fatal(err)
	}
	// Disabling ends the sessions and the tokens.
	yes := true
	if err := s.UpdateUser("vendor", UserChange{Disabled: &yes}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-sess.Done():
	default:
		t.Fatal("session not closed on disable")
	}
	if _, _, why, _ := s.Login(ctx, "vendor", pw, ""); why != FailDisabled {
		t.Fatal("disabled account logged in")
	}
	if _, _, err := s.TokenAuth(secret); !errors.Is(err, ErrBadToken) {
		t.Fatal("token of disabled account still valid")
	}
	no := false
	if err := s.UpdateUser("vendor", UserChange{Disabled: &no}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.TokenAuth(secret); err != nil {
		t.Fatal("token not valid after enable", err)
	}
}

func TestLastAdmin(t *testing.T) {
	s, c, _ := newService(t)
	exp := c.now().Add(time.Hour)
	if err := s.AddUser(NewAccount{Name: "first", Role: RoleAdmin, Password: pw, ExpiresAt: &exp}); !errors.Is(err, ErrLastAdmin) {
		t.Fatalf("first admin with expiry: %v", err)
	}
	mustAdd(t, s, "root", RoleAdmin)
	mustAdd(t, s, "user", RoleUser)
	yes, user := true, RoleUser
	for name, ch := range map[string]UserChange{
		"disable": {Disabled: &yes},
		"demote":  {Role: &user},
		"expire":  {SetExpiry: true, ExpiresAt: &exp},
	} {
		if err := s.UpdateUser("root", ch); !errors.Is(err, ErrLastAdmin) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if err := s.DeleteUser("root"); !errors.Is(err, ErrLastAdmin) {
		t.Fatal("deleted the last admin", err)
	}
	// Changes of other users are not blocked.
	if err := s.UpdateUser("user", UserChange{Disabled: &yes}); err != nil {
		t.Fatal(err)
	}
	// With a second admin, either can go.
	mustAdd(t, s, "root2", RoleAdmin)
	if err := s.UpdateUser("root", UserChange{Role: &user}); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteUser("root2"); !errors.Is(err, ErrLastAdmin) {
		t.Fatal("deleted the new last admin", err)
	}
	if err := s.DeleteUser("user"); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteUser("user"); err == nil {
		t.Fatal("deleted twice")
	}
}

func TestSessions(t *testing.T) {
	s, c, _ := newService(t)
	ctx := context.Background()
	mustAdd(t, s, "alice", RoleUser)
	mustAdd(t, s, "admin", RoleAdmin)
	a1, _, _, _ := s.Login(ctx, "alice", pw, "")
	a2, _, _, _ := s.Login(ctx, "alice", pw, "")
	// Idle timeout: activity keeps a session; background requests do not.
	c.add(479 * time.Minute)
	if _, _, err := s.Session(a1.ID, true); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Session(a2.ID, false); err != nil {
		t.Fatal(err)
	}
	c.add(2 * time.Minute)
	if _, _, err := s.Session(a1.ID, false); err != nil {
		t.Fatal("touched session expired", err)
	}
	if _, _, err := s.Session(a2.ID, true); !errors.Is(err, ErrNoSession) {
		t.Fatal("idle session still valid")
	}
	if _, _, err := s.Session("nonexistent", true); !errors.Is(err, ErrNoSession) {
		t.Fatal("unknown session")
	}
	// Changing one's own password keeps the current session and ends the
	// others; the old password no longer works.
	a3, _, _, _ := s.Login(ctx, "alice", pw, "")
	np := "a brand new password"
	if err := s.ChangePassword("alice", "wrong password!", np, a1.ID); !errors.Is(err, ErrWrongPassword) {
		t.Fatal(err)
	}
	if err := s.ChangePassword("alice", pw, "too short", a1.ID); err == nil {
		t.Fatal("short password accepted")
	}
	if err := s.ChangePassword("alice", pw, pw, a1.ID); err == nil {
		t.Fatal("same password accepted")
	}
	if err := s.ChangePassword("alice", pw, np, a1.ID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Session(a1.ID, true); err != nil {
		t.Fatal("current session ended", err)
	}
	if _, _, err := s.Session(a3.ID, true); !errors.Is(err, ErrNoSession) {
		t.Fatal("other session still valid")
	}
	if _, _, _, err := s.Login(ctx, "alice", pw, ""); err == nil {
		t.Fatal("old password works")
	}
	// An admin reset sets "must change" and ends every session.
	reset, yes := "reset by admin 123", true
	if err := s.UpdateUser("alice", UserChange{Password: &reset, MustChange: &yes}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Session(a1.ID, true); !errors.Is(err, ErrNoSession) {
		t.Fatal("session survived reset")
	}
	_, id, _, err := s.Login(ctx, "alice", reset, "")
	if err != nil || !id.MustChange {
		t.Fatalf("must change: %+v %v", id, err)
	}
	ss, _, _, _ := s.Login(ctx, "alice", reset, "")
	s.ChangePassword("alice", reset, np, ss.ID)
	if _, id, _ := s.Session(ss.ID, true); id == nil || id.MustChange {
		t.Fatal("must change not cleared")
	}
	// Logout and deletion.
	s.Logout(ss.ID)
	if _, _, err := s.Session(ss.ID, true); err == nil {
		t.Fatal("logged out session valid")
	}
	ss, _, _, _ = s.Login(ctx, "alice", np, "")
	s.DeleteUser("alice")
	if _, _, err := s.Session(ss.ID, true); err == nil {
		t.Fatal("session of deleted account valid")
	}
	// Role changes apply to existing sessions.
	adm, _, _, _ := s.Login(ctx, "admin", pw, "")
	mustAdd(t, s, "admin2", RoleAdmin)
	user := RoleUser
	s.UpdateUser("admin", UserChange{Role: &user})
	if _, id, _ := s.Session(adm.ID, true); id == nil || id.IsAdmin() {
		t.Fatal("role change not applied")
	}
}

func TestTokens(t *testing.T) {
	s, c, _ := newService(t)
	mustAdd(t, s, "alice", RoleUser)
	exp := c.now().Add(24 * time.Hour)
	secret, info, err := s.CreateToken("alice", "  nightly  ", &exp)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(secret, "rv_"+info.ID+"_") || info.Name != "nightly" || len(secret) < 40 {
		t.Fatalf("token %q %+v", secret, info)
	}
	a, _, _ := s.Users.Get("alice")
	if strings.Contains(a.Tokens[0].Hash, secret) || !strings.HasPrefix(a.Tokens[0].Hash, "$argon2id$") {
		t.Fatal("token not hashed")
	}
	id, tid, err := s.TokenAuth(secret)
	if err != nil || id.Name != "alice" || tid != info.ID {
		t.Fatalf("auth %+v %v", id, err)
	}
	// cached the second time
	if _, _, err := s.TokenAuth(secret); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"", "rv_", "rv_" + info.ID, secret + "x", strings.Replace(secret, "rv_", "xx_", 1), "rv_0000000000000000_" + secret[len(secret)-43:]} {
		if _, _, err := s.TokenAuth(bad); !errors.Is(err, ErrBadToken) {
			t.Errorf("%q accepted", bad)
		}
	}
	if _, _, err := s.CreateToken("alice", "", nil); err == nil {
		t.Fatal("empty name accepted")
	}
	secret2, _, err := s.CreateToken("alice", "forever", nil)
	if err != nil {
		t.Fatal(err)
	}
	l, _ := s.Tokens("alice")
	if len(l) != 2 || l[1].ExpiresAt != nil {
		t.Fatalf("list %+v", l)
	}
	c.add(24 * time.Hour)
	if _, _, err := s.TokenAuth(secret); !errors.Is(err, ErrBadToken) {
		t.Fatal("expired token valid")
	}
	if l, _ := s.Tokens("alice"); !l[0].Expired {
		t.Fatal("expired not listed")
	}
	if _, _, err := s.TokenAuth(secret2); err != nil {
		t.Fatal(err)
	}
	if name, err := s.DeleteToken("alice", l[1].ID); err != nil || name != "forever" {
		t.Fatal(name, err)
	}
	if _, _, err := s.TokenAuth(secret2); !errors.Is(err, ErrBadToken) {
		t.Fatal("deleted token valid")
	}
	if _, err := s.DeleteToken("alice", "nope"); err == nil {
		t.Fatal("deleted unknown token")
	}
	// Tokens survive a password change.
	secret3, _, _ := s.CreateToken("alice", "x", nil)
	s.ChangePassword("alice", pw, "a brand new password", "")
	if _, _, err := s.TokenAuth(secret3); err != nil {
		t.Fatal("token ended by password change", err)
	}
}
