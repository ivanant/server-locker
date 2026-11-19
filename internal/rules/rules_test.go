package rules

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

type fakeBackend struct {
	items          []Rule
	authorizeErr   error
	listErr        error
	added          []Rule
	revoked        []Rule
	nextID         int
	duplicateTimes int
	authorizeCalls int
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
	f.authorizeCalls++
	if f.duplicateTimes > 0 && f.authorizeCalls <= f.duplicateTimes {
		return fmt.Errorf("%w: duplicate", ErrRuleExists)
	}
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
		Description: NewDescription(device),
		Policy:      "accept",
		Priority:    1,
		CreatedAt:   at,
	}
}

// legacyRule builds a description in the old server-locker:v1 format.
func legacyRule(id, ip string, port int, device string, at time.Time) Rule {
	r := managedRule(id, ip, port, device, at)
	r.CreatedAt = time.Time{}
	r.Description = fmt.Sprintf("server-locker:v1:%d:%s", at.UnixMilli(), device)
	return r
}

func TestSyncAddsEveryPort(t *testing.T) {
	b := &fakeBackend{}
	now := time.Now()
	s := &Syncer{Backend: b, Now: func() time.Time { return now }}
	res, err := s.Sync(context.Background(), Target{GroupID: "sg-1"}, "1.2.3.4", []int{22, 3900}, "ivan-pc")
	if err != nil {
		t.Fatal(err)
	}
	if res.Added != 2 || len(b.added) != 2 {
		t.Fatalf("added=%d backend=%d", res.Added, len(b.added))
	}
	for _, r := range b.added {
		if r.Description != "server-locker:ivan-pc" {
			t.Fatalf("description = %q", r.Description)
		}
	}
	if len(b.revoked) != 0 {
		t.Fatalf("unexpected revoked %d", len(b.revoked))
	}
}

func TestSyncLeavesSameIPRulesUntouched(t *testing.T) {
	now := time.Now()
	b := &fakeBackend{items: []Rule{
		managedRule("old-22", "1.2.3.4", 22, "ivan-pc", now.Add(-2*time.Hour)),
		managedRule("old-3900", "1.2.3.4", 3900, "ivan-pc", now.Add(-2*time.Hour)),
	}}
	s := &Syncer{Backend: b, Now: func() time.Time { return now }}
	res, err := s.Sync(context.Background(), Target{GroupID: "sg-1"}, "1.2.3.4", []int{22, 3900}, "ivan-pc")
	if err != nil {
		t.Fatal(err)
	}
	if res.Added != 0 || res.OwnRemoved != 0 || res.Expired != 0 || res.Replaced != 0 {
		t.Fatalf("result = %+v", res)
	}
	if len(b.revoked) != 0 || b.authorizeCalls != 0 {
		t.Fatalf("revoked %d, authorize calls %d", len(b.revoked), b.authorizeCalls)
	}
	if len(b.items) != 2 {
		t.Fatalf("left %d rules, want 2", len(b.items))
	}
}

func TestSyncRemovesOwnRulesForOldIP(t *testing.T) {
	now := time.Now()
	b := &fakeBackend{items: []Rule{
		managedRule("old-ip", "5.6.7.8", 22, "ivan-pc", now.Add(-time.Hour)),
		managedRule("removed-port", "1.2.3.4", 8080, "ivan-pc", now.Add(-time.Hour)),
	}}
	s := &Syncer{Backend: b, Now: func() time.Time { return now }}
	res, err := s.Sync(context.Background(), Target{GroupID: "sg-1"}, "1.2.3.4", []int{22}, "ivan-pc")
	if err != nil {
		t.Fatal(err)
	}
	if res.OwnRemoved != 2 || res.Added != 1 || len(b.items) != 1 {
		t.Fatalf("result = %+v items = %+v", res, b.items)
	}
	if b.items[0].Description != "server-locker:ivan-pc" || b.items[0].Port != 22 {
		t.Fatalf("items = %+v", b.items)
	}
}

func TestSyncAddsOnlyMissingPorts(t *testing.T) {
	now := time.Now()
	b := &fakeBackend{items: []Rule{
		managedRule("current-22", "1.2.3.4", 22, "ivan-pc", now.Add(-time.Hour)),
	}}
	s := &Syncer{Backend: b, Now: func() time.Time { return now }}
	res, err := s.Sync(context.Background(), Target{GroupID: "sg-1"}, "1.2.3.4", []int{22, 3900}, "ivan-pc")
	if err != nil {
		t.Fatal(err)
	}
	if res.Added != 1 || len(b.added) != 1 || b.added[0].Port != 3900 {
		t.Fatalf("result = %+v added = %+v", res, b.added)
	}
	if len(b.items) != 2 {
		t.Fatalf("items = %d, want 2", len(b.items))
	}
}

func TestSyncRotatesExpiredOwnRule(t *testing.T) {
	now := time.Now()
	b := &fakeBackend{items: []Rule{
		managedRule("old", "1.2.3.4", 22, "ivan-pc", now.Add(-13*time.Hour)),
	}}
	s := &Syncer{Backend: b, Now: func() time.Time { return now }}
	res, err := s.Sync(context.Background(), Target{GroupID: "sg-1"}, "1.2.3.4", []int{22}, "ivan-pc")
	if err != nil {
		t.Fatal(err)
	}
	if res.Expired != 1 || res.Added != 1 {
		t.Fatalf("result = %+v", res)
	}
	if len(b.items) != 1 || b.items[0].Description != "server-locker:ivan-pc" {
		t.Fatalf("items = %+v", b.items)
	}
}

func TestSyncDoesNotTouchOtherDevice(t *testing.T) {
	now := time.Now()
	other := managedRule("other", "5.6.7.8", 22, "colleague-pc", now.Add(-time.Hour))
	b := &fakeBackend{items: []Rule{other}}
	s := &Syncer{Backend: b, Now: func() time.Time { return now }}
	res, err := s.Sync(context.Background(), Target{GroupID: "sg-1"}, "1.2.3.4", []int{22}, "ivan-pc")
	if err != nil {
		t.Fatal(err)
	}
	if res.OwnRemoved != 0 || res.Expired != 0 {
		t.Fatalf("result = %+v", res)
	}
	if len(b.items) != 2 {
		t.Fatalf("left %d rules, want 2", len(b.items))
	}
}

func TestSyncExpiresRulesOlderThan12h(t *testing.T) {
	now := time.Now()
	b := &fakeBackend{items: []Rule{
		managedRule("stale-other", "5.6.7.8", 22, "colleague-pc", now.Add(-25*time.Hour)),
		managedRule("fresh-other", "5.6.7.9", 22, "colleague-pc", now.Add(-time.Hour)),
		managedRule("eleven-hours", "5.6.7.10", 22, "colleague-pc", now.Add(-11*time.Hour)),
		managedRule("thirteen-hours", "5.6.7.11", 22, "colleague-pc", now.Add(-13*time.Hour)),
	}}
	s := &Syncer{Backend: b, Now: func() time.Time { return now }}
	res, err := s.Sync(context.Background(), Target{GroupID: "sg-1"}, "1.2.3.4", []int{22}, "ivan-pc")
	if err != nil {
		t.Fatal(err)
	}
	if res.Expired != 2 {
		t.Fatalf("result = %+v", res)
	}
	kept := make(map[string]bool)
	for _, r := range b.items {
		kept[r.ID] = true
	}
	if !kept["fresh-other"] || !kept["eleven-hours"] {
		t.Fatalf("fresh rules were removed: %+v", b.items)
	}
	if kept["stale-other"] || kept["thirteen-hours"] {
		t.Fatalf("expired rules survived: %+v", b.items)
	}
}

func TestSyncExpiresLegacyRules(t *testing.T) {
	now := time.Now()
	b := &fakeBackend{items: []Rule{
		legacyRule("legacy-old", "5.6.7.8", 22, "a1b2c3d4e5f6", now.Add(-13*time.Hour)),
		legacyRule("legacy-new", "5.6.7.9", 22, "a1b2c3d4e5f6", now.Add(-time.Hour)),
	}}
	s := &Syncer{Backend: b, Now: func() time.Time { return now }}
	res, err := s.Sync(context.Background(), Target{GroupID: "sg-1"}, "1.2.3.4", []int{22}, "ivan-pc")
	if err != nil {
		t.Fatal(err)
	}
	if res.Expired != 1 || len(b.items) != 2 {
		t.Fatalf("result = %+v items = %d", res, len(b.items))
	}
}

func TestSyncAddFailureAfterExpiry(t *testing.T) {
	now := time.Now()
	b := &fakeBackend{
		items:        []Rule{managedRule("old", "1.2.3.4", 22, "ivan-pc", now.Add(-25*time.Hour))},
		authorizeErr: errors.New("boom"),
	}
	s := &Syncer{Backend: b, Now: func() time.Time { return now }}
	if _, err := s.Sync(context.Background(), Target{GroupID: "sg-1"}, "1.2.3.4", []int{22}, "ivan-pc"); err == nil {
		t.Fatal("expected error")
	}
	// The 25h-old rule is expired before the add is attempted.
	if len(b.revoked) != 1 || len(b.items) != 0 {
		t.Fatalf("revoked %d rules, items %d", len(b.revoked), len(b.items))
	}
}

func TestSyncKeepsCurrentIPRulesAndExpiresStale(t *testing.T) {
	now := time.Now()
	b := &fakeBackend{
		items: []Rule{
			managedRule("old", "1.2.3.4", 22, "ivan-pc", now.Add(-2*time.Hour)),
			managedRule("newer", "1.2.3.4", 22, "ivan-pc", now.Add(-time.Hour)),
			managedRule("stale-other", "5.6.7.8", 22, "colleague-pc", now.Add(-25*time.Hour)),
		},
		authorizeErr: fmt.Errorf("%w: duplicate", ErrRuleExists),
	}
	s := &Syncer{Backend: b, Now: func() time.Time { return now }}
	res, err := s.Sync(context.Background(), Target{GroupID: "sg-1"}, "1.2.3.4", []int{22}, "ivan-pc")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if res.Expired != 1 || res.OwnRemoved != 0 || res.Added != 0 {
		t.Fatalf("result = %+v", res)
	}
	if b.authorizeCalls != 0 {
		t.Fatalf("authorize calls = %d, want 0", b.authorizeCalls)
	}
	if len(b.items) != 2 {
		t.Fatalf("items = %+v", b.items)
	}
}

func TestSyncDuplicateWithManualRuleKeepsIt(t *testing.T) {
	now := time.Now()
	b := &fakeBackend{
		items: []Rule{{
			ID: "manual", Protocol: "TCP", Port: 22, PortRange: "22/22",
			SourceCIDR: "1.2.3.4/32", Description: "created by hand",
			Policy: "accept", Priority: 1, CreatedAt: now.Add(-time.Hour),
		}},
		authorizeErr: fmt.Errorf("%w: duplicate", ErrRuleExists),
	}
	s := &Syncer{Backend: b, Now: func() time.Time { return now }}
	res, err := s.Sync(context.Background(), Target{GroupID: "sg-1"}, "1.2.3.4", []int{22}, "ivan-pc")
	if err != nil {
		t.Fatalf("duplicate fallback should be non-fatal: %v", err)
	}
	if len(b.revoked) != 0 || len(b.items) != 1 {
		t.Fatalf("result = %+v revoked = %d items = %d", res, len(b.revoked), len(b.items))
	}
}

func TestSyncReplacesExpiredLegacyRule(t *testing.T) {
	now := time.Now()
	b := &fakeBackend{items: []Rule{
		legacyRule("legacy-current", "1.2.3.4", 22, "a1b2c3d4e5f6", now.Add(-13*time.Hour)),
	}}
	s := &Syncer{Backend: b, Now: func() time.Time { return now }}
	res, err := s.Sync(context.Background(), Target{GroupID: "sg-1"}, "1.2.3.4", []int{22}, "ivan-pc")
	if err != nil {
		t.Fatal(err)
	}
	if res.Expired != 1 || res.Added != 1 {
		t.Fatalf("result = %+v", res)
	}
	if len(b.items) != 1 || b.items[0].Description != "server-locker:ivan-pc" {
		t.Fatalf("items = %+v", b.items)
	}
}

func TestSyncReplacesFreshLegacyRuleOnCurrentPort(t *testing.T) {
	now := time.Now()
	b := &fakeBackend{items: []Rule{
		legacyRule("legacy-current", "1.2.3.4", 22, "a1b2c3d4e5f6", now.Add(-time.Hour)),
	}}
	s := &Syncer{Backend: b, Now: func() time.Time { return now }}
	res, err := s.Sync(context.Background(), Target{GroupID: "sg-1"}, "1.2.3.4", []int{22}, "ivan-pc")
	if err != nil {
		t.Fatal(err)
	}
	if res.Replaced != 1 || res.Added != 1 {
		t.Fatalf("result = %+v", res)
	}
	if len(b.items) != 1 || b.items[0].Description != "server-locker:ivan-pc" {
		t.Fatalf("items = %+v", b.items)
	}
}

func TestSyncKeepsFreshLegacyRuleForOtherIP(t *testing.T) {
	now := time.Now()
	b := &fakeBackend{items: []Rule{
		legacyRule("legacy-other-ip", "5.6.7.8", 22, "a1b2c3d4e5f6", now.Add(-time.Hour)),
	}}
	s := &Syncer{Backend: b, Now: func() time.Time { return now }}
	res, err := s.Sync(context.Background(), Target{GroupID: "sg-1"}, "1.2.3.4", []int{22}, "ivan-pc")
	if err != nil {
		t.Fatal(err)
	}
	if res.Replaced != 0 || len(b.items) != 2 {
		t.Fatalf("result = %+v items = %d", res, len(b.items))
	}
}

func withFastRetries(t *testing.T) {
	t.Helper()
	old := authorizeRetryDelays
	authorizeRetryDelays = []time.Duration{time.Millisecond, time.Millisecond, time.Millisecond}
	t.Cleanup(func() { authorizeRetryDelays = old })
}

// After a legacy blocker is revoked, Aliyun can keep reporting the tuple as a
// duplicate for a few seconds. The sync must retry instead of silently leaving
// the port closed.
func TestSyncRetriesWhileDeletedRuleIsStillCached(t *testing.T) {
	withFastRetries(t)
	now := time.Now()
	b := &fakeBackend{
		items:          []Rule{legacyRule("legacy-current", "1.2.3.4", 22, "a1b2c3d4e5f6", now.Add(-time.Hour))},
		duplicateTimes: 2,
	}
	s := &Syncer{Backend: b, Now: func() time.Time { return now }}
	res, err := s.Sync(context.Background(), Target{GroupID: "sg-1"}, "1.2.3.4", []int{22}, "ivan-pc")
	if err != nil {
		t.Fatal(err)
	}
	if res.Replaced != 1 || res.Added != 1 {
		t.Fatalf("result = %+v", res)
	}
	if len(b.items) != 1 || b.items[0].Description != "server-locker:ivan-pc" {
		t.Fatalf("items = %+v", b.items)
	}
}

func TestSyncFailsWhenDuplicateNeverClears(t *testing.T) {
	withFastRetries(t)
	now := time.Now()
	b := &fakeBackend{
		items:          []Rule{legacyRule("legacy-current", "1.2.3.4", 22, "a1b2c3d4e5f6", now.Add(-time.Hour))},
		duplicateTimes: 1000,
	}
	s := &Syncer{Backend: b, Now: func() time.Time { return now }}
	if _, err := s.Sync(context.Background(), Target{GroupID: "sg-1"}, "1.2.3.4", []int{22}, "ivan-pc"); err == nil {
		t.Fatal("expected an error instead of a silent success")
	}
	if len(b.added) != 0 {
		t.Fatalf("added %d rules, want 0", len(b.added))
	}
}

func TestCleanupDevice(t *testing.T) {
	b := &fakeBackend{items: []Rule{
		managedRule("mine-current", "1.2.3.4", 22, "ivan-pc", time.Now()),
		managedRule("mine-old-ip", "5.6.7.8", 22, "ivan-pc", time.Now()),
		managedRule("other-device", "1.2.3.4", 22, "colleague-pc", time.Now()),
		managedRule("legacy", "1.2.3.4", 22, "a1b2c3d4e5f6", time.Now()),
	}}
	n, err := CleanupDevice(context.Background(), b, Target{GroupID: "sg-1"}, "IVAN-PC")
	if err != nil {
		t.Fatal(err)
	}
	if n != 2 || len(b.items) != 2 {
		t.Fatalf("n=%d items=%d", n, len(b.items))
	}
}

func TestExpired(t *testing.T) {
	now := time.Now()
	cases := []struct {
		name string
		rule Rule
		want bool
	}{
		{"fresh", managedRule("a", "1.2.3.4", 22, "ivan-pc", now.Add(-11*time.Hour)), false},
		{"old", managedRule("b", "1.2.3.4", 22, "ivan-pc", now.Add(-13*time.Hour)), true},
		{"no creation time", Rule{Description: NewDescription("ivan-pc")}, false},
		{"legacy old", legacyRule("c", "1.2.3.4", 22, "a1b2c3d4e5f6", now.Add(-13*time.Hour)), true},
		{"manual", Rule{Description: "created by hand", CreatedAt: now.Add(-48 * time.Hour)}, false},
	}
	for _, tc := range cases {
		if got := tc.rule.Expired(now); got != tc.want {
			t.Errorf("%s: Expired = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestParseManaged(t *testing.T) {
	m, ok := ParseManaged(NewDescription("DESKTOP-ABC123"))
	if !ok {
		t.Fatal("not parsed")
	}
	if m.Device != "DESKTOP-ABC123" || !m.CreatedAt.IsZero() {
		t.Fatalf("managed = %+v", m)
	}

	at := time.UnixMilli(1762920133123)
	legacy, ok := ParseManaged(fmt.Sprintf("server-locker:v1:%d:a1b2c3d4e5f6", at.UnixMilli()))
	if !ok || legacy.Device != "a1b2c3d4e5f6" || !legacy.CreatedAt.Equal(at) {
		t.Fatalf("legacy managed = %+v ok=%v", legacy, ok)
	}

	for _, desc := range []string{"manual rule", "", "server-locker:", "Server-Locker:ivan-pc"} {
		if _, ok := ParseManaged(desc); ok {
			t.Fatalf("%q parsed as managed", desc)
		}
	}
}

func TestSanitizeDevice(t *testing.T) {
	cases := []struct{ in, want string }{
		{"DESKTOP-ABC123", "DESKTOP-ABC123"},
		{"  ivan-pc  ", "ivan-pc"},
		{"ivan:pc", "ivan-pc"},
		{"my laptop (home)", "my-laptop-home"},
		{"ivan的笔记本", "ivan的笔记本"},
		{"a::b", "a-b"},
		{"", ""},
		{":::", ""},
	}
	for _, tc := range cases {
		if got := SanitizeDevice(tc.in); got != tc.want {
			t.Errorf("SanitizeDevice(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}
}

func TestNewDescriptionAlwaysParses(t *testing.T) {
	for _, name := range []string{"", ":::", "my:pc", "名字 带空格", strings.Repeat("x", 200)} {
		desc := NewDescription(name)
		m, ok := ParseManaged(desc)
		if !ok {
			t.Fatalf("description %q did not parse", desc)
		}
		if m.Device == "" || len([]rune(m.Device)) > maxDeviceLen {
			t.Fatalf("device %q out of range", m.Device)
		}
	}
}
