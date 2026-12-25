package store

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"sync"
	"testing"
	"time"
)

func open(t *testing.T, path string) *Store {
	t.Helper()
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func TestRoundTrip(t *testing.T) {
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "odd dir?#%20", "hooks.db")
	s := open(t, path)
	want := &Request{
		ReceivedAt: time.UnixMilli(1700000000123), Method: "POST", Host: "h", Path: "/a%2Fb", Query: "x=1&x=2",
		Headers: http.Header{"X-A": {"1", "2"}}, Body: []byte{0, 255, '\n'}, ContentType: "x/y", Tag: "t",
	}
	if err := s.AddRequest(ctx, want); err != nil {
		t.Fatal(err)
	}
	_ = s.Close()

	s = open(t, path) // a second open must not migrate again
	got, err := s.LastRequest(ctx)
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v, %v\nwant %+v", got, err, want)
	}
	if info, err := os.Stat(path); err != nil {
		t.Error(err)
	} else if runtime.GOOS != "windows" && info.Mode().Perm() != 0o600 {
		t.Errorf("database is readable by others: %v", info.Mode())
	}
}

func TestDeleteBefore(t *testing.T) {
	ctx := context.Background()
	s := open(t, filepath.Join(t.TempDir(), "hooks.db"))
	now := time.Now()
	for _, age := range []time.Duration{48 * time.Hour, time.Hour} {
		r := &Request{ReceivedAt: now.Add(-age), Method: "POST", Path: "/"}
		if err := s.AddRequest(ctx, r); err != nil {
			t.Fatal(err)
		}
		if err := s.AddAttempt(ctx, &Attempt{RequestID: r.ID, Kind: Forward, Status: 200}); err != nil {
			t.Fatal(err)
		}
	}
	if n, err := s.DeleteBefore(ctx, now.Add(-24*time.Hour)); n != 1 || err != nil {
		t.Fatalf("deleted %d, %v", n, err)
	}
	if _, err := s.LastAttempt(ctx, 1); !errors.Is(err, ErrNotFound) {
		t.Errorf("attempts outlived their request: %v", err)
	}
	if _, err := s.LastAttempt(ctx, 2); err != nil {
		t.Error(err)
	}
	// Ids are never reused.
	if _, err := s.DeleteBefore(ctx, now.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	r := &Request{Method: "POST", Path: "/"}
	if err := s.AddRequest(ctx, r); err != nil || r.ID != 3 {
		t.Errorf("new id is %d, %v", r.ID, err)
	}
}

func TestTwoProcesses(t *testing.T) {
	path := filepath.Join(t.TempDir(), "hooks.db")
	stores := []*Store{open(t, path), open(t, path)}
	var wg sync.WaitGroup
	for i := range 40 {
		wg.Go(func() {
			if err := stores[i%2].AddRequest(context.Background(), &Request{Method: "POST", Path: "/"}); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if n, err := stores[0].CountBefore(context.Background(), time.Now()); n != 40 || err != nil {
		t.Errorf("stored %d of 40, %v", n, err)
	}
}
