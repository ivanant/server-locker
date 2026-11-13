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
	"unicode"
)

const (
	// MarkerPrefix starts every rule this tool manages.
	MarkerPrefix = "server-locker:"
)

// maxDeviceLen keeps the device name close to the DNS hostname limit. The
// Aliyun rule description allows up to 512 characters, so this is a display
// constraint rather than an API one.
const maxDeviceLen = 63

// StaleAfter is how long a managed rule may survive without being refreshed.
// It only matters for machines that were killed or lost power, because a
// graceful exit removes this machine's rules explicitly.
const StaleAfter = 12 * time.Hour

var (
	// New format: server-locker:<machine name>.
	markerPattern = regexp.MustCompile(`^server-locker:(.+)$`)
	// Legacy format: server-locker:v1:<unix_ms>:<device id>.
	legacyPattern = regexp.MustCompile(`^server-locker:v1:(\d+):(.+)$`)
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
	Device    string
	CreatedAt time.Time
}

// SanitizeDevice normalizes a machine name so it can live inside the rule
// description: letters, digits, '.', '_' and '-' are kept, everything else
// (including ':') becomes a single '-'. The result never contains ':' so the
// marker stays parseable, and it is capped at maxDeviceLen runes.
func SanitizeDevice(name string) string {
	var b strings.Builder
	lastDash := false
	for _, r := range strings.TrimSpace(name) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) || r == '.' || r == '_' || r == '-' {
			b.WriteRune(r)
			lastDash = r == '-'
			continue
		}
		if b.Len() > 0 && !lastDash {
			b.WriteByte('-')
			lastDash = true
		}
	}
	out := strings.Trim(b.String(), "-")
	if runes := []rune(out); len(runes) > maxDeviceLen {
		out = strings.Trim(string(runes[:maxDeviceLen]), "-")
	}
	return out
}

// NewDescription returns the remark written to the security group rule, for
// example "server-locker:ivan-pc".
func NewDescription(device string) string {
	device = SanitizeDevice(device)
	if device == "" {
		device = "unknown"
	}
	return MarkerPrefix + device
}

// ParseManaged accepts both the current "server-locker:<name>" format and the
// legacy "server-locker:v1:<unix_ms>:<device id>" one. CreatedAt is only known
// for legacy rules; current rules rely on the Aliyun CreateTime field.
func ParseManaged(description string) (Managed, bool) {
	description = strings.TrimSpace(description)
	if m := legacyPattern.FindStringSubmatch(description); m != nil {
		ms, err := strconv.ParseInt(m[1], 10, 64)
		if err != nil {
			return Managed{}, false
		}
		return Managed{Device: m[2], CreatedAt: time.UnixMilli(ms)}, true
	}
	if m := markerPattern.FindStringSubmatch(description); m != nil {
		device := SanitizeDevice(m[1])
		if device == "" {
			return Managed{}, false
		}
		return Managed{Device: device}, true
	}
	return Managed{}, false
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

// Expired reports whether a managed rule has outlived StaleAfter. A rule with
// no usable creation time is never considered expired (safe by default).
func (r Rule) Expired(now time.Time) bool {
	if !r.IsManaged() {
		return false
	}
	created := r.EffectiveTime()
	return !created.IsZero() && created.Before(now.Add(-StaleAfter))
}

// IsLegacy reports whether the rule was written by a version that used
// "server-locker:v1:<unix_ms>:<device id>" as the description.
func (r Rule) IsLegacy() bool {
	return legacyPattern.MatchString(strings.TrimSpace(r.Description))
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
	Added      int
	OwnRemoved int
	Expired    int
	Replaced   int
}

type Syncer struct {
	Backend Backend
	Now     func() time.Time
	Log     *slog.Logger
}

// Sync implements the refresh policy:
//  1. expire managed rules created more than 12h ago and replace legacy rules
//     that occupy the current IP+port;
//  2. add a rule for every configured port, described as "server-locker:<name>";
//  3. remove this machine's older rules, whatever IP or port they cover.
//
// Rules reused after a duplicate error are never removed in the same pass.
func (s *Syncer) Sync(ctx context.Context, target Target, ip string, ports []int, device string) (Result, error) {
	var result Result
	if len(ports) == 0 {
		return result, errors.New("no ports configured")
	}
	device = SanitizeDevice(device)
	if device == "" {
		return result, errors.New("no device name")
	}
	now := s.now()
	before, err := s.Backend.ListIngress(ctx, target)
	if err != nil {
		return result, fmt.Errorf("list rules: %w", err)
	}

	revoked := make(map[string]struct{})
	var firstErr error

	// Expire first: a rule that outlived 12h is removed. Legacy rules
	// ("server-locker:v1:...") are also replaced when they occupy the current
	// IP+port, because Aliyun rejects a duplicate tuple and the new description
	// could otherwise never take over. This machine's own rules are left to the
	// explicit removal step below so they are replaced without a gap.
	for _, r := range before {
		if sameDevice(r, device) {
			continue
		}
		if !r.Expired(now) && !blocksCurrent(r, ip, ports) {
			continue
		}
		if err := s.Backend.Revoke(ctx, target, r); err != nil {
			if firstErr == nil {
				firstErr = fmt.Errorf("expire %s rule %s: %w", target.DisplayName(), r.ID, err)
			}
			if s.Log != nil {
				s.Log.Error("expire revoke failed", "target", target.DisplayName(), "rule", r.ID, "error", err)
			}
			continue
		}
		revoked[r.RuleKey()] = struct{}{}
		if r.IsLegacy() {
			result.Replaced++
		} else {
			result.Expired++
		}
	}

	added := make(map[int]bool, len(ports))
	duplicateFallback := make(map[int]bool)
	for _, port := range ports {
		rule := Rule{
			Protocol:    "TCP",
			Port:        port,
			PortRange:   PortRange(port),
			SourceCIDR:  ip + "/32",
			Description: NewDescription(device),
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

	if !anyMap(added) && len(duplicateFallback) == 0 {
		return result, errors.New("no rule was added")
	}

	// For a port that hit a duplicate, the newest existing managed rule for the
	// same IP+port is the rule currently in effect; never delete it. It may
	// belong to another machine sharing the NAT IP, or be a fresh legacy rule.
	keepKeys := make(map[string]struct{})
	for _, port := range ports {
		if !duplicateFallback[port] {
			continue
		}
		var matching []Rule
		for _, r := range before {
			if _, done := revoked[r.RuleKey()]; done {
				continue
			}
			if SameCurrent(r, ip, port) {
				matching = append(matching, r)
			}
		}
		if len(matching) == 0 {
			if s.Log != nil {
				s.Log.Warn("duplicate rule is not managed by server-locker", "target", target.DisplayName())
			}
			continue
		}
		keepKeys[newest(matching).RuleKey()] = struct{}{}
	}

	// Remove this machine's older rules now that the new ones are in place.
	for _, r := range before {
		if !sameDevice(r, device) {
			continue
		}
		if _, keep := keepKeys[r.RuleKey()]; keep {
			continue
		}
		if _, done := revoked[r.RuleKey()]; done {
			continue
		}
		if err := s.Backend.Revoke(ctx, target, r); err != nil {
			if firstErr == nil {
				firstErr = fmt.Errorf("remove own rule %s port %s: %w", target.DisplayName(), r.PortRange, err)
			}
			if s.Log != nil {
				s.Log.Error("remove own rule failed", "target", target.DisplayName(), "rule", r.ID, "error", err)
			}
			continue
		}
		result.OwnRemoved++
	}
	return result, firstErr
}

// blocksCurrent reports whether a legacy rule occupies the current IP and one
// of the configured ports. Such a rule makes Authorize fail with a duplicate
// error, so it has to be removed before the new description can be written.
func blocksCurrent(rule Rule, ip string, ports []int) bool {
	if !rule.IsLegacy() {
		return false
	}
	for _, port := range ports {
		if SameCurrent(rule, ip, port) {
			return true
		}
	}
	return false
}

// sameDevice reports whether the rule carries this machine's name. Names are
// compared case-insensitively so hostname casing does not matter.
func sameDevice(rule Rule, device string) bool {
	m, ok := ParseManaged(rule.Description)
	return ok && strings.EqualFold(m.Device, device)
}

// CleanupDevice removes every rule carrying this machine's name, regardless of
// source IP. It runs on exit, so it never touches rules of other machines.
func CleanupDevice(ctx context.Context, backend Backend, target Target, device string) (int, error) {
	device = SanitizeDevice(device)
	if device == "" {
		return 0, errors.New("no device name")
	}
	items, err := backend.ListIngress(ctx, target)
	if err != nil {
		return 0, fmt.Errorf("list rules: %w", err)
	}
	deleted := 0
	var firstErr error
	for _, r := range items {
		if !sameDevice(r, device) {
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
