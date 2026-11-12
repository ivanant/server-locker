package rules

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"
)

type fakeBackend struct {
	items        []Rule
	authorizeErr error
	listErr      error
	added        []Rule
	revoked      []Rule
	nextID       int
}

func (f *fakeBackend) ListIngress(context.Context, Target) ([]Rule, error) {
	if f.listErr != nil {
		return nil, f.listErr
	}
	out := make([]Rule, len(f.items))
	copy(out, f.items)
	return out, nil
}

func (f *fakeBackend) Authorize(_ context.Context, _ Target, r Rule) error {
	if f.authorizeErr != nil {
		return f.authorizeErr
	}
	f.nextID++
	r.ID = fmt.Sprintf("sgr-new-%d", f.nextID)
	r.CreatedAt = time.Now()
	f.items = append(f.items, r)
	f.added = append(f.added, r)
	return nil
}

func (f *fakeBackend) Revoke(_ context.Context, _ Target, r Rule) error {
	f.revoked = append(f.revoked, r)
	for i, item := range f.items {
		if item.RuleKey() == r.RuleKey() {
			f.items = append(f.items[:i], f.items[i+1:]...)
			return nil
		}
	}
	return nil
}

func managedRule(id, ip string, port int, device string, at time.Time) Rule {
	return Rule{
		ID:          id,
		Protocol:    "TCP",
		Port:        port,
		PortRange:   PortRange(port),
		SourceCIDR:  ip + "/32",
		Description: NewDescription(device, at),
		Policy:      "accept",
		Priority:    1,
		CreatedAt:   at,
	}
}

func TestSyncAddsEveryPort(t *testing.T) {
	b := &fakeBackend{}
	now := time.Now()
	s := &Syncer{Backend: b, Now: func() time.Time { return now }}
	res, err := s.Sync(context.Background(), Target{GroupID: "sg-1"}, "1.2.3.4", []int{22, 3900}, "aaaaaaaaaaaa")
	if err != nil {
		t.Fatal(err)
	}
	if res.Added != 2 || len(b.added) != 2 {
		t.Fatalf("added=%d backend=%d", res.Added, len(b.added))
	}
	if len(b.revoked) != 0 {
		t.Fatalf("unexpected revoked %d", len(b.revoked))
	}
}

func TestSyncDedupesSameIPAndPort(t *testing.T) {
	now := time.Now()
	b := &fakeBackend{items: []Rule{
		managedRule("old-22", "1.2.3.4", 22, "aaaaaaaaaaaa", now.Add(-2*time.Hour)),
		managedRule("old-3900", "1.2.3.4", 3900, "aaaaaaaaaaaa", now.Add(-2*time.Hour)),
	}}
	s := &Syncer{Backend: b, Now: func() time.Time { return now }}
	res, err := s.Sync(context.Background(), Target{GroupID: "sg-1"}, "1.2.3.4", []int{22, 3900}, "aaaaaaaaaaaa")
	if err != nil {
		t.Fatal(err)
	}
	if res.Added != 2 || res.Deduped != 2 {
		t.Fatalf("result = %+v", res)
	}
	if len(b.items) != 2 {
		t.Fatalf("left %d rules, want 2", len(b.items))
	}
}

func TestSyncDoesNotTouchOtherIP(t *testing.T) {
	now := time.Now()
	other := managedRule("other", "5.6.7.8", 22, "bbbbbbbbbbbb", now.Add(-time.Hour))
	b := &fakeBackend{items: []Rule{other}}
	s := &Syncer{Backend: b, Now: func() time.Time { return now }}
	res, err := s.Sync(context.Background(), Target{GroupID: "sg-1"}, "1.2.3.4", []int{22}, "aaaaaaaaaaaa")
	if err != nil {
		t.Fatal(err)
	}
	if res.Deduped != 0 || res.StaleDeleted != 0 {
		t.Fatalf("result = %+v", res)
	}
	if len(b.items) != 2 {
		t.Fatalf("left %d rules, want 2", len(b.items))
	}
}

func TestSyncDeletesAllManagedOlderThan24h(t *testing.T) {
	now := time.Now()
	b := &fakeBackend{items: []Rule{
		managedRule("stale-other", "5.6.7.8", 22, "bbbbbbbbbbbb", now.Add(-25*time.Hour)),
		managedRule("fresh-other", "5.6.7.9", 22, "bbbbbbbbbbbb", now.Add(-time.Hour)),
	}}
	s := &Syncer{Backend: b, Now: func() time.Time { return now }}
	res, err := s.Sync(context.Background(), Target{GroupID: "sg-1"}, "1.2.3.4", []int{22}, "aaaaaaaaaaaa")
	if err != nil {
		t.Fatal(err)
	}
	if res.StaleDeleted != 1 {
		t.Fatalf("result = %+v", res)
	}
	if len(b.items) != 2 { // new current + fresh other
		t.Fatalf("left %d rules, want 2", len(b.items))
	}
}

func TestSyncAddFailureSkipsCleanup(t *testing.T) {
	now := time.Now()
	b := &fakeBackend{
		items:        []Rule{managedRule("old", "1.2.3.4", 22, "aaaaaaaaaaaa", now.Add(-25*time.Hour))},
		authorizeErr: errors.New("boom"),
	}
	s := &Syncer{Backend: b, Now: func() time.Time { return now }}
	if _, err := s.Sync(context.Background(), Target{GroupID: "sg-1"}, "1.2.3.4", []int{22}, "aaaaaaaaaaaa"); err == nil {
		t.Fatal("expected error")
	}
	if len(b.revoked) != 0 {
		t.Fatalf("revoked %d rules, want 0", len(b.revoked))
	}
}

func TestSyncDuplicateFallbackKeepsNewest(t *testing.T) {
	now := time.Now()
	b := &fakeBackend{
		items: []Rule{
			managedRule("old", "1.2.3.4", 22, "aaaaaaaaaaaa", now.Add(-2*time.Hour)),
			managedRule("newer", "1.2.3.4", 22, "aaaaaaaaaaaa", now.Add(-time.Hour)),
			managedRule("stale-other", "5.6.7.8", 22, "bbbbbbbbbbbb", now.Add(-25*time.Hour)),
		},
		authorizeErr: fmt.Errorf("%w: duplicate", ErrRuleExists),
	}
	s := &Syncer{Backend: b, Now: func() time.Time { return now }}
	res, err := s.Sync(context.Background(), Target{GroupID: "sg-1"}, "1.2.3.4", []int{22}, "aaaaaaaaaaaa")
	if err != nil {
		t.Fatalf("duplicate fallback should be non-fatal: %v", err)
	}
	if res.SkippedCleanup {
		t.Fatalf("expected cleanup to run, got %+v", res)
	}
	if res.Deduped != 1 || res.StaleDeleted != 1 {
		t.Fatalf("result = %+v", res)
	}
	if len(b.items) != 1 || b.items[0].ID != "newer" {
		t.Fatalf("items = %+v", b.items)
	}
}

func TestCleanupOwnOnly(t *testing.T) {
	b := &fakeBackend{items: []Rule{
		managedRule("mine", "1.2.3.4", 22, "aaaaaaaaaaaa", time.Now()),
		managedRule("other-device", "1.2.3.4", 22, "bbbbbbbbbbbb", time.Now()),
		managedRule("other-ip", "5.6.7.8", 22, "aaaaaaaaaaaa", time.Now()),
	}}
	n, err := CleanupOwn(context.Background(), b, Target{GroupID: "sg-1"}, "1.2.3.4", "aaaaaaaaaaaa")
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 || len(b.items) != 2 {
		t.Fatalf("n=%d items=%d", n, len(b.items))
	}
}

func TestParseManaged(t *testing.T) {
	at := time.UnixMilli(1762920133123)
	desc := NewDescription("a1b2c3d4e5f6", at)
	m, ok := ParseManaged(desc)
	if !ok {
		t.Fatal("not parsed")
	}
	if m.DeviceID != "a1b2c3d4e5f6" || !m.CreatedAt.Equal(at) {
		t.Fatalf("managed = %+v", m)
	}
	if _, ok := ParseManaged("manual rule"); ok {
		t.Fatal("manual rule parsed")
	}
}
