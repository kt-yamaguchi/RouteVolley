package auth

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/kt-yamaguchi/routevolley/internal/i18n"
)

// TokenPrefix starts every API token: rv_<id>_<secret>.
const TokenPrefix = "rv_"

// ErrBadToken is returned for an unknown, expired or revoked token, or one
// whose owner can no longer log in.
var ErrBadToken = i18n.New("err.auth.bad_token")

// TokenInfo is an API token as listed to its owner (without the hash).
type TokenInfo struct {
	ID        string     `json:"id"`
	Name      string     `json:"name"`
	CreatedAt time.Time  `json:"created_at"`
	ExpiresAt *time.Time `json:"expires_at,omitempty"`
	Expired   bool       `json:"expired"`
}

// tokenCache remembers tokens whose hash has been verified (sha256 of the
// whole token -> token ID), so that each API request does not compute an
// argon2id hash. The token must still exist and be valid at every use.
type tokenCache struct {
	mu sync.Mutex
	m  map[[32]byte]string
}

func (c *tokenCache) get(k [32]byte) (string, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	id, ok := c.m[k]
	return id, ok
}

func (c *tokenCache) put(k [32]byte, id string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.m) >= 1000 {
		clear(c.m)
	}
	c.m[k] = id
}

func newTokenID() string {
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}

// CreateToken issues an API token for user. The returned secret (the whole
// token) is shown once; only its hash is saved.
func (s *Service) CreateToken(user, name string, expires *time.Time) (string, TokenInfo, error) {
	name = strings.TrimSpace(name)
	if name == "" || utf8.RuneCountInString(name) > maxTokenName {
		return "", TokenInfo{}, i18n.New("err.auth.token_name", "max", maxTokenName)
	}
	if err := s.checkExpiry(expires); err != nil {
		return "", TokenInfo{}, err
	}
	id := newTokenID()
	secret := TokenPrefix + id + "_" + randomString(32)
	h, err := Hash(secret, TokenParams)
	if err != nil {
		return "", TokenInfo{}, err
	}
	tok := Token{ID: id, Name: name, Hash: h, CreatedAt: s.now(), ExpiresAt: expires}
	err = s.Users.Update(func(m map[string]*Account) error {
		a, ok := m[user]
		if !ok {
			return i18n.New("err.auth.no_user", "name", user)
		}
		if len(a.Tokens) >= maxTokens {
			return i18n.New("err.auth.token_limit", "max", maxTokens)
		}
		a.Tokens = append(a.Tokens, tok)
		return nil
	})
	if err != nil {
		return "", TokenInfo{}, err
	}
	return secret, TokenInfo{ID: id, Name: name, CreatedAt: tok.CreatedAt, ExpiresAt: expires}, nil
}

// Tokens lists the API tokens of user.
func (s *Service) Tokens(user string) ([]TokenInfo, error) {
	a, ok, err := s.Users.Get(user)
	if err != nil {
		return nil, err
	}
	out := []TokenInfo{}
	if !ok {
		return out, nil
	}
	now := s.now()
	for _, t := range a.Tokens {
		out = append(out, TokenInfo{ID: t.ID, Name: t.Name, CreatedAt: t.CreatedAt, ExpiresAt: t.ExpiresAt, Expired: t.Expired(now)})
	}
	return out, nil
}

// DeleteToken revokes one of user's tokens and returns its name.
func (s *Service) DeleteToken(user, id string) (string, error) {
	var name string
	err := s.Users.Update(func(m map[string]*Account) error {
		a, ok := m[user]
		if !ok {
			return i18n.New("err.auth.no_user", "name", user)
		}
		for i, t := range a.Tokens {
			if t.ID == id {
				name = t.Name
				a.Tokens = append(a.Tokens[:i], a.Tokens[i+1:]...)
				return nil
			}
		}
		return i18n.New("err.auth.no_token", "id", id)
	})
	return name, err
}

// TokenAuth returns the owner of an API token. A token has its owner's
// role, and stops working when it expires, is revoked, or its owner is
// disabled, expires or is deleted.
func (s *Service) TokenAuth(token string) (*Identity, string, error) {
	rest, ok := strings.CutPrefix(token, TokenPrefix)
	if !ok {
		return nil, "", ErrBadToken
	}
	id, _, ok := strings.Cut(rest, "_")
	if !ok || id == "" {
		return nil, "", ErrBadToken
	}
	l, err := s.Users.List()
	if err != nil {
		return nil, "", err
	}
	now := s.now()
	for _, a := range l {
		for _, t := range a.Tokens {
			if t.ID != id {
				continue
			}
			if !a.Usable(now) || t.Expired(now) {
				return nil, "", ErrBadToken
			}
			k := sha256.Sum256([]byte(token))
			if cid, ok := s.tokens.get(k); !ok || cid != id {
				match, err := Verify(token, t.Hash)
				if err != nil || !match {
					return nil, "", ErrBadToken
				}
				s.tokens.put(k, id)
			}
			return identity(a), id, nil
		}
	}
	return nil, "", ErrBadToken
}
