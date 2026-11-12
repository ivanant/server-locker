package app

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"server-locker/internal/config"
	"server-locker/internal/publicip"
	"server-locker/internal/rules"
)

type fakeBackend struct {
	items []rules.Rule
	fail  bool
}

func (f *fakeBackend) ListIngress(context.Context, rules.Target) ([]rules.Rule, error) {
	out := append([]rules.Rule(nil), f.items...)
	return out, nil
}

func (f *fakeBackend) Authorize(_ context.Context, _ rules.Target, r rules.Rule) error {
	if f.fail {
		return context.DeadlineExceeded
	}
	r.ID = "sgr-test"
	r.CreatedAt = time.Now()
	f.items = append(f.items, r)
	return nil
}

func (f *fakeBackend) Revoke(_ context.Context, _ rules.Target, r rules.Rule) error {
	for i, item := range f.items {
		if item.RuleKey() == r.RuleKey() {
			f.items = append(f.items[:i], f.items[i+1:]...)
			return nil
		}
	}
	return nil
}

func TestRunOnceSuccess(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("8.8.8.8"))
	}))
	defer srv.Close()

	backend := &fakeBackend{}
	cfg := &config.Config{Ports: []int{22}, RefreshMinutes: 30}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	fetcher := &publicip.Fetcher{Client: srv.Client(), Sources: []publicip.Source{{Name: "test", URL: srv.URL}}}

	c := New(cfg, []rules.Target{{RegionID: "cn-hangzhou", GroupID: "sg-test"}}, backend, fetcher, "aaaaaaaaaaaa", logger)
	if err := c.RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(backend.items) != 1 {
		t.Fatalf("items = %d", len(backend.items))
	}
	if c.lastIP != "8.8.8.8" || c.next.IsZero() {
		t.Fatalf("controller state: ip=%q next=%v", c.lastIP, c.next)
	}
}

func TestRunOnceFailure(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("8.8.8.8"))
	}))
	defer srv.Close()

	backend := &fakeBackend{fail: true}
	cfg := &config.Config{Ports: []int{22}, RefreshMinutes: 30}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	fetcher := &publicip.Fetcher{Client: srv.Client(), Sources: []publicip.Source{{Name: "test", URL: srv.URL}}}

	c := New(cfg, []rules.Target{{RegionID: "cn-hangzhou", GroupID: "sg-test"}}, backend, fetcher, "aaaaaaaaaaaa", logger)
	if err := c.RunOnce(context.Background()); err == nil {
		t.Fatal("expected error")
	}
}
