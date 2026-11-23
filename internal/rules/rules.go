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
//  1. delete every managed rule created more than 12h ago;
//  2. keep this machine's rules for the current IP and configured ports
//     unchanged, without adding duplicate rules on every refresh;
//  3. delete this machine's rules for another IP (or a port that is no longer
//     configured) and add rules for the current IP.
//
// Legacy "server-locker:v1:..." rules holding a port we need are replaced,
// because Aliyun rejects a duplicate tuple until the old rule is gone.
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

	// 1. A rule that outlived 12h is removed, whoever created it.
	for _, r := range before {
		if !r.Expired(now) {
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
		result.Expired++
	}

	// 2. Keep this machine's rules for the current IP and configured ports;
	// delete its rules for an old IP or a port that is no longer configured.
	configured := make(map[int]bool, len(ports))
	for _, port := range ports {
		configured[port] = true
	}
	covered := make(map[int]bool, len(ports))
	for _, r := range before {
		if _, done := revoked[r.RuleKey()]; done {
			continue
		}
		if !sameDevice(r, device) {
			continue
		}
		port, ok := ParsePortRange(r.PortRange)
		if ok && r.IsTCP() && configured[port] && r.SourceIP() == ip {
			covered[port] = true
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
		revoked[r.RuleKey()] = struct{}{}
		result.OwnRemoved++
	}

	// 3. Legacy rules that still hold a port we need are replaced first:
	// Aliyun rejects a duplicate tuple, so the new description cannot be
	// written while the old rule exists.
	for _, r := range before {
		if _, done := revoked[r.RuleKey()]; done {
			continue
		}
		if !r.IsLegacy() || !r.IsTCP() {
			continue
		}
		port, ok := ParsePortRange(r.PortRange)
		if !ok || !configured[port] || covered[port] || r.SourceIP() != ip {
			continue
		}
		if err := s.Backend.Revoke(ctx, target, r); err != nil {
			if firstErr == nil {
				firstErr = fmt.Errorf("replace legacy rule %s port %s: %w", target.DisplayName(), r.PortRange, err)
			}
			if s.Log != nil {
				s.Log.Error("replace legacy rule failed", "target", target.DisplayName(), "rule", r.ID, "error", err)
			}
			continue
		}
		revoked[r.RuleKey()] = struct{}{}
		result.Replaced++
	}

	// 4. Add a rule for every configured port that is not covered yet.
	for _, port := range ports {
		if covered[port] {
			continue
		}
		rule := Rule{
			Protocol:    "TCP",
			Port:        port,
			PortRange:   PortRange(port),
			SourceCIDR:  ip + "/32",
			Description: NewDescription(device),
			Policy:      "accept",
			Priority:    1,
		}
		err := s.Backend.Authorize(ctx, target, rule)
		if err == nil {
			result.Added++
			continue
		}
		if !errors.Is(err, ErrRuleExists) {
			if s.Log != nil {
				s.Log.Error("authorize failed", "target", target.DisplayName(), "port", port, "error", err)
			}
			return result, fmt.Errorf("authorize port %d: %w", port, err)
		}

		// Another machine's managed rule already allows this port.
		if len(matchingCurrent(before, revoked, ip, port)) > 0 {
			if s.Log != nil {
				s.Log.Warn("rule already exists, reusing existing rule", "target", target.DisplayName(), "port", port)
			}
			continue
		}
		// A manual (unmanaged) rule already allows this port.
		if hasTuple(before, revoked, ip, port) {
			if s.Log != nil {
				s.Log.Warn("port already allowed by a rule not managed by server-locker", "target", target.DisplayName(), "port", port)
			}
			continue
		}

		// The duplicate is a rule we just deleted and whose removal has not
		// propagated yet: retry instead of silently leaving the port closed.
		err = s.retryAuthorize(ctx, target, rule)
		if err == nil {
			result.Added++
			continue
		}
		if s.Log != nil {
			s.Log.Error("authorize after replacing rule failed", "target", target.DisplayName(), "port", port, "error", err)
		}
		return result, fmt.Errorf("authorize port %d after replacing its rule: %w", port, err)
	}
	return result, firstErr
}

// authorizeRetryDelays is the wait before each retry when Aliyun reports a
// duplicate that is not present in the rule list. That usually means a rule we
// just revoked is still cached, so the retry waits for the deletion to land.
var authorizeRetryDelays = []time.Duration{500 * time.Millisecond, time.Second, 2 * time.Second}

// retryAuthorize retries only on duplicate errors; other errors are returned
// immediately.
func (s *Syncer) retryAuthorize(ctx context.Context, target Target, rule Rule) error {
	var err error
	for attempt := 0; attempt <= len(authorizeRetryDelays); attempt++ {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(authorizeRetryDelays[attempt-1]):
			}
		}
		err = s.Backend.Authorize(ctx, target, rule)
		if err == nil || !errors.Is(err, ErrRuleExists) {
			return err
		}
	}
	return err
}

// matchingCurrent returns the managed rules for this IP+port that still exist.
func matchingCurrent(rules []Rule, revoked map[string]struct{}, ip string, port int) []Rule {
	var out []Rule
	for _, r := range rules {
		if _, done := revoked[r.RuleKey()]; done {
			continue
		}
		if SameCurrent(r, ip, port) {
			out = append(out, r)
		}
	}
	return out
}

// hasTuple reports whether any rule (managed or manual) still occupies the
// protocol+port+source tuple, which is what Aliyun uses for duplicate checks.
func hasTuple(rules []Rule, revoked map[string]struct{}, ip string, port int) bool {
	for _, r := range rules {
		if _, done := revoked[r.RuleKey()]; done {
			continue
		}
		if !r.IsTCP() {
			continue
		}
		if p, ok := ParsePortRange(r.PortRange); !ok || p != port {
			continue
		}
		if r.SourceIP() != ip {
			continue
		}
		if !strings.EqualFold(r.Policy, "accept") || r.Priority != 1 {
			continue
		}
		return true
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
