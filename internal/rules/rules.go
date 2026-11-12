package rules

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"regexp"
	"strconv"
	"strings"
	"time"
)

const MarkerPrefix = "server-locker:v1:"

var (
	markerPattern = regexp.MustCompile(`^server-locker:v1:(\d+):([0-9a-f]{12})$`)
	ErrRuleExists = errors.New("security group rule already exists")
)

type Target struct {
	RegionID  string
	GroupID   string
	GroupName string
}

func (t Target) DisplayName() string {
	if t.GroupName != "" {
		return t.GroupName
	}
	return t.GroupID
}

type Rule struct {
	ID          string
	Protocol    string
	Port        int
	PortRange   string
	SourceCIDR  string
	Description string
	Policy      string
	Priority    int32
	CreatedAt   time.Time
}

type Backend interface {
	ListIngress(ctx context.Context, target Target) ([]Rule, error)
	Authorize(ctx context.Context, target Target, rule Rule) error
	Revoke(ctx context.Context, target Target, rule Rule) error
}

type Managed struct {
	DeviceID  string
	CreatedAt time.Time
}

func NewDescription(deviceID string, at time.Time) string {
	return fmt.Sprintf("%s%d:%s", MarkerPrefix, at.UnixMilli(), deviceID)
}

func ParseManaged(description string) (Managed, bool) {
	m := markerPattern.FindStringSubmatch(description)
	if m == nil {
		return Managed{}, false
	}
	ms, err := strconv.ParseInt(m[1], 10, 64)
	if err != nil {
		return Managed{}, false
	}
	return Managed{
		DeviceID:  m[2],
		CreatedAt: time.UnixMilli(ms),
	}, true
}

func (r Rule) IsManaged() bool {
	_, ok := ParseManaged(r.Description)
	return ok
}

func (r Rule) SourceIP() string {
	s := strings.TrimSpace(r.SourceCIDR)
	if ip, _, err := net.ParseCIDR(s); err == nil {
		return ip.String()
	}
	if ip := net.ParseIP(s); ip != nil {
		return ip.String()
	}
	return ""
}

func (r Rule) IsTCP() bool {
	return strings.EqualFold(r.Protocol, "TCP")
}

func (r Rule) EffectiveTime() time.Time {
	if !r.CreatedAt.IsZero() {
		return r.CreatedAt
	}
	if m, ok := ParseManaged(r.Description); ok {
		return m.CreatedAt
	}
	return time.Time{}
}

func PortRange(port int) string {
	return fmt.Sprintf("%d/%d", port, port)
}

func ParsePortRange(s string) (int, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return 0, false
	}
	if i := strings.IndexByte(s, '/'); i >= 0 {
		start, err1 := strconv.Atoi(s[:i])
		end, err2 := strconv.Atoi(s[i+1:])
		if err1 != nil || err2 != nil || start != end {
			return 0, false
		}
		return start, true
	}
	p, err := strconv.Atoi(s)
	return p, err == nil
}

func (r Rule) RuleKey() string {
	if r.ID != "" {
		return "id:" + r.ID
	}
	return fmt.Sprintf("tuple:%s|%s|%s|%s|%d", strings.ToUpper(r.Protocol), r.PortRange, r.SourceCIDR, r.Policy, r.Priority)
}

func SameCurrent(rule Rule, ip string, port int) bool {
	if !rule.IsManaged() || !rule.IsTCP() {
		return false
	}
	p, ok := ParsePortRange(rule.PortRange)
	if !ok || p != port {
		return false
	}
	return rule.SourceIP() == ip
}

type Result struct {
	Added          int
	Deduped        int
	StaleDeleted   int
	SkippedCleanup bool
}

type Syncer struct {
	Backend Backend
	Now     func() time.Time
	Log     *slog.Logger
}

// Sync implements the refresh policy:
//  1. add a new rule for every configured port (duplicates are allowed),
//  2. remove older managed rules for the same current IP + port,
//  3. remove every managed rule older than 24h, except rules kept as current.
//
// If an add fails, no cleanup is performed for the target.
func (s *Syncer) Sync(ctx context.Context, target Target, ip string, ports []int, deviceID string) (Result, error) {
	var result Result
	if len(ports) == 0 {
		return result, errors.New("no ports configured")
	}
	now := s.now()
	before, err := s.Backend.ListIngress(ctx, target)
	if err != nil {
		return result, fmt.Errorf("list rules: %w", err)
	}

	added := make(map[int]bool, len(ports))
	duplicateFallback := make(map[int]bool)
	for _, port := range ports {
		rule := Rule{
			Protocol:    "TCP",
			Port:        port,
			PortRange:   PortRange(port),
			SourceCIDR:  ip + "/32",
			Description: NewDescription(deviceID, now),
			Policy:      "accept",
			Priority:    1,
		}
		if err := s.Backend.Authorize(ctx, target, rule); err != nil {
			if errors.Is(err, ErrRuleExists) {
				duplicateFallback[port] = true
				if s.Log != nil {
					s.Log.Warn("rule already exists, reusing existing rule", "target", target.DisplayName(), "port", port)
				}
				continue
			}
			if s.Log != nil {
				s.Log.Error("authorize failed", "target", target.DisplayName(), "port", port, "error", err)
			}
			return result, fmt.Errorf("authorize port %d: %w", port, err)
		}
		added[port] = true
		result.Added++
	}

	// Deduplicate current IP + port. Newly added rules are not in `before`,
	// so for successful ports every matching old rule can be removed. In the
	// duplicate-error fallback, keep the newest existing rule per port.
	deleteKeys := make(map[string]Rule)
	keepKeys := make(map[string]struct{})
	fallbackUnresolved := false
	for _, port := range ports {
		var matching []Rule
		for _, r := range before {
			if SameCurrent(r, ip, port) {
				matching = append(matching, r)
			}
		}
		if len(matching) == 0 {
			if duplicateFallback[port] {
				fallbackUnresolved = true
			}
			continue
		}
		keep := Rule{}
		if duplicateFallback[port] {
			keep = newest(matching)
			keepKeys[keep.RuleKey()] = struct{}{}
		}
		for _, r := range matching {
			if keep.ID != "" && r.RuleKey() == keep.RuleKey() {
				continue
			}
			deleteKeys[r.RuleKey()] = r
		}
	}

	if !anyMap(added) && len(duplicateFallback) == 0 {
		result.SkippedCleanup = true
		return result, errors.New("no rule was added; cleanup skipped")
	}
	if fallbackUnresolved {
		result.SkippedCleanup = true
		if s.Log != nil {
			s.Log.Warn("duplicate rule is not managed by server-locker; cleanup skipped", "target", target.DisplayName())
		}
	}

	var firstErr error
	for _, r := range deleteKeys {
		if err := s.Backend.Revoke(ctx, target, r); err != nil {
			result.SkippedCleanup = true
			if firstErr == nil {
				firstErr = fmt.Errorf("dedupe %s port %s: %w", target.DisplayName(), r.PortRange, err)
			}
			if s.Log != nil {
				s.Log.Error("dedupe revoke failed", "target", target.DisplayName(), "rule", r.ID, "error", err)
			}
			continue
		}
		result.Deduped++
	}
	if result.SkippedCleanup {
		return result, firstErr
	}

	cutoff := now.Add(-24 * time.Hour)
	for _, r := range before {
		if !r.IsManaged() {
			continue
		}
		if _, keep := keepKeys[r.RuleKey()]; keep {
			continue
		}
		if _, already := deleteKeys[r.RuleKey()]; already {
			continue
		}
		created := r.EffectiveTime()
		if created.IsZero() || !created.Before(cutoff) {
			continue
		}
		if err := s.Backend.Revoke(ctx, target, r); err != nil {
			if firstErr == nil {
				firstErr = fmt.Errorf("stale cleanup %s rule %s: %w", target.DisplayName(), r.ID, err)
			}
			if s.Log != nil {
				s.Log.Error("stale revoke failed", "target", target.DisplayName(), "rule", r.ID, "error", err)
			}
			continue
		}
		result.StaleDeleted++
	}
	return result, firstErr
}

// CleanupOwn removes only rules created by this device for the given source IP.
// It is used by the manual cleanup command and never deletes other devices' rules.
func CleanupOwn(ctx context.Context, backend Backend, target Target, ip, deviceID string) (int, error) {
	items, err := backend.ListIngress(ctx, target)
	if err != nil {
		return 0, fmt.Errorf("list rules: %w", err)
	}
	deleted := 0
	var firstErr error
	for _, r := range items {
		if !r.IsManaged() || r.SourceIP() != ip {
			continue
		}
		m, ok := ParseManaged(r.Description)
		if !ok || m.DeviceID != deviceID {
			continue
		}
		if err := backend.Revoke(ctx, target, r); err != nil {
			if firstErr == nil {
				firstErr = fmt.Errorf("revoke rule %s: %w", r.ID, err)
			}
			continue
		}
		deleted++
	}
	return deleted, firstErr
}

func (s *Syncer) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func newest(items []Rule) Rule {
	best := items[0]
	bestTime := best.EffectiveTime()
	for _, item := range items[1:] {
		t := item.EffectiveTime()
		if t.After(bestTime) || (t.Equal(bestTime) && item.RuleKey() > best.RuleKey()) {
			best = item
			bestTime = t
		}
	}
	return best
}

func anyMap(m map[int]bool) bool {
	for _, v := range m {
		return v
	}
	return false
}
