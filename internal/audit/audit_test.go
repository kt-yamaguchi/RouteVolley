package audit

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestWriteQueryPrune(t *testing.T) {
	dir := t.TempDir()
	l, err := Open(dir, 90*24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 12, 10, 0, 0, 0, time.Local)
	l.SetClock(func() time.Time { return now })
	at := func(days int) time.Time { return now.AddDate(0, 0, -days) }
	for _, r := range []Record{
		{At: at(200), User: "alice", Op: OpLogin, OK: true},
		{At: at(100), User: "alice", Op: OpLogin, OK: true},
		{At: at(91), User: "bob", Op: OpTestStart, Target: "20260912-1", OK: true},
		{At: at(89), User: "alice", Op: OpTestStop, Target: "20260914-1", OK: true},
		{At: at(1), User: "bob", Op: OpLogin, OK: false},
		{User: "alice", IP: "10.0.0.5", Via: "web", Op: OpResultDelete, Target: "20261212-1", OK: true},
	} {
		if err := l.Write(r); err != nil {
			t.Fatal(err)
		}
	}
	fi, err := os.Stat(filepath.Join(dir, "audit", "2026-12.jsonl"))
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("file %v %v", fi, err)
	}
	recs, trunc, err := l.Query(at(365), now.Add(time.Second), "", 0)
	if err != nil || trunc || len(recs) != 6 || !recs[0].At.Equal(now) || recs[0].IP != "10.0.0.5" {
		t.Fatalf("all: %v %+v", err, recs)
	}
	recs, _, _ = l.Query(at(95), at(0), "bob", 0)
	if len(recs) != 2 || recs[0].OK || recs[1].Target != "20260912-1" {
		t.Fatalf("bob: %+v", recs)
	}
	recs, trunc, _ = l.Query(at(365), now.Add(time.Second), "alice", 2)
	if len(recs) != 2 || !trunc || recs[1].Op != OpTestStop {
		t.Fatalf("limit: %+v", recs)
	}
	if err := l.Prune(); err != nil {
		t.Fatal(err)
	}
	recs, _, _ = l.Query(at(365), now.Add(time.Second), "", 0)
	if len(recs) != 3 || recs[2].Op != OpTestStop {
		t.Fatalf("after prune: %+v", recs)
	}
	// The month that only had old records is gone.
	if _, err := os.Stat(filepath.Join(dir, "audit", at(200).Format("2006-01")+".jsonl")); !os.IsNotExist(err) {
		t.Fatal("old month file kept")
	}
	// Pruning again changes nothing.
	if err := l.Prune(); err != nil {
		t.Fatal(err)
	}
	if recs, _, _ = l.Query(at(365), now.Add(time.Second), "", 0); len(recs) != 3 {
		t.Fatal("second prune removed records")
	}
}
