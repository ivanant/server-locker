package app

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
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

func TestNewDeviceName(t *testing.T) {
	name, err := NewDeviceName()
	if err != nil {
		t.Fatal(err)
	}
	if name == "" || name == "unknown" {
		t.Fatalf("default name = %q", name)
	}
	host, herr := os.Hostname()
	if herr == nil && rules.SanitizeDevice(host) != "" {
		if name != rules.SanitizeDevice(host) {
			t.Fatalf("default name = %q, want hostname %q", name, host)
		}
	}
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

	c := New(cfg, []rules.Target{{RegionID: "cn-hangzhou", GroupID: "sg-test"}}, backend, fetcher, "ivan-pc", logger)
	if err := c.RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(backend.items) != 1 {
		t.Fatalf("items = %d", len(backend.items))
	}
	if backend.items[0].Description != "server-locker:ivan-pc" {
		t.Fatalf("description = %q", backend.items[0].Description)
	}
	if c.lastIP != "8.8.8.8" || c.next.IsZero() {
		t.Fatalf("controller state: ip=%q next=%v", c.lastIP, c.next)
	}
	if !c.Applied() {
		t.Fatal("controller should be applied after a successful sync")
	}

	n, err := c.CleanupOwn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 || len(backend.items) != 0 {
		t.Fatalf("cleanup removed %d, items left %d", n, len(backend.items))
	}
}

func TestCleanupOwnSkipsBeforeFirstSync(t *testing.T) {
	backend := &fakeBackend{items: []rules.Rule{
		{ID: "sgr-1", Description: "server-locker:ivan-pc", SourceCIDR: "1.2.3.4/32"},
	}}
	c := New(&config.Config{}, nil, backend, nil, "ivan-pc", nil)
	if c.Applied() {
		t.Fatal("new controller must not be applied")
	}
	n, err := c.CleanupOwn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if n != 0 || len(backend.items) != 1 {
		t.Fatalf("cleanup removed %d, items left %d", n, len(backend.items))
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
