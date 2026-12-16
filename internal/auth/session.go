package auth

import (
	"sync"
	"time"
)

// Session is a login session, kept in the server's memory only: restarting
// the server logs everyone out.
type Session struct {
	ID      string
	User    string
	IP      string
	Created time.Time

	epoch    uint64
	lastSeen time.Time
	done     chan struct{}
}

// Done is closed when the session ends (logout, idle timeout noticed,
// password changed, account disabled or deleted). The WebSocket feed uses
// it to disconnect.
func (s *Session) Done() <-chan struct{} { return s.done }

type sessions struct {
	mu   sync.Mutex
	m    map[string]*Session
	idle time.Duration
	now  func() time.Time
}

func newSessions(idle time.Duration, now func() time.Time) *sessions {
	return &sessions{m: map[string]*Session{}, idle: idle, now: now}
}

func (ss *sessions) add(user string, epoch uint64, ip string) *Session {
	now := ss.now()
	s := &Session{ID: randomString(32), User: user, IP: ip, Created: now, epoch: epoch, lastSeen: now, done: make(chan struct{})}
	ss.mu.Lock()
	defer ss.mu.Unlock()
	for id, x := range ss.m { // drop idle sessions now and then
		if now.Sub(x.lastSeen) > ss.idle {
			ss.drop(id)
		}
	}
	ss.m[s.ID] = s
	return s
}

// get returns the session with id and its epoch, unless it has been idle
// too long; touch counts this request as activity.
func (ss *sessions) get(id string, touch bool) (*Session, uint64) {
	ss.mu.Lock()
	defer ss.mu.Unlock()
	s := ss.m[id]
	if s == nil {
		return nil, 0
	}
	now := ss.now()
	if now.Sub(s.lastSeen) > ss.idle {
		ss.drop(id)
		return nil, 0
	}
	if touch {
		s.lastSeen = now
	}
	return s, s.epoch
}

// drop removes a session; ss.mu must be held.
func (ss *sessions) drop(id string) {
	if s := ss.m[id]; s != nil {
		close(s.done)
		delete(ss.m, id)
	}
}

func (ss *sessions) remove(id string) {
	ss.mu.Lock()
	ss.drop(id)
	ss.mu.Unlock()
}

// removeUser ends all sessions of user except keep.
func (ss *sessions) removeUser(user, keep string) {
	ss.mu.Lock()
	defer ss.mu.Unlock()
	for id, s := range ss.m {
		if s.User == user && id != keep {
			ss.drop(id)
		}
	}
}

func (ss *sessions) setEpoch(id string, epoch uint64) {
	ss.mu.Lock()
	if s := ss.m[id]; s != nil {
		s.epoch = epoch
	}
	ss.mu.Unlock()
}

// count returns the number of sessions (for tests).
func (ss *sessions) count() int {
	ss.mu.Lock()
	defer ss.mu.Unlock()
	return len(ss.m)
}
