package app

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"log/slog"
	"os"
	"strings"
	"time"

	"server-locker/internal/config"
	"server-locker/internal/publicip"
	"server-locker/internal/rules"
)

type Status string

const (
	StatusStarting Status = "starting"
	StatusSyncing  Status = "syncing"
	StatusOK       Status = "ok"
	StatusError    Status = "error"
)

type Snapshot struct {
	Status      Status    `json:"status"`
	At          time.Time `json:"at"`
	IP          string    `json:"ip,omitempty"`
	NextRefresh time.Time `json:"next_refresh,omitempty"`
	RetryAt     time.Time `json:"retry_at,omitempty"`
	Err         string    `json:"error,omitempty"`
}

type EventKind int

const (
	EventState EventKind = iota
	EventLog
)

type Event struct {
	Kind  EventKind
	State Snapshot
	Text  string
}

type Controller struct {
	cfg     *config.Config
	targets []rules.Target
	backend rules.Backend
	fetcher *publicip.Fetcher
	device  string
	log     *slog.Logger

	events    chan Event
	refreshCh chan struct{}

	now        func() time.Time
	next       time.Time
	retryCount int
	lastIP     string
	last       Snapshot
	applied    bool
}

var retryDelays = []time.Duration{30 * time.Second, time.Minute, 2 * time.Minute, 5 * time.Minute}

func NewDeviceID() (string, error) {
	buf := make([]byte, 6)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("generate device id: %w", err)
	}
	return hex.EncodeToString(buf), nil
}

// NewDeviceName returns the machine name written into rule descriptions so the
// machine can be recognized in the Aliyun console. It uses the hostname and
// falls back to a random id only when the hostname is unavailable.
func NewDeviceName() (string, error) {
	if host, err := os.Hostname(); err == nil {
		if name := rules.SanitizeDevice(host); name != "" {
			return name, nil
		}
	}
	return NewDeviceID()
}

func New(
	cfg *config.Config,
	targets []rules.Target,
	backend rules.Backend,
	fetcher *publicip.Fetcher,
	device string,
	log *slog.Logger,
) *Controller {
	if log == nil {
		log = slog.Default()
	}
	return &Controller{
		cfg:       cfg,
		targets:   targets,
		backend:   backend,
		fetcher:   fetcher,
		device:    device,
		log:       log,
		events:    make(chan Event, 64),
		refreshCh: make(chan struct{}, 1),
		now:       time.Now,
		last:      Snapshot{Status: StatusStarting, At: time.Now()},
	}
}

func (c *Controller) Events() <-chan Event { return c.events }

// Applied reports whether this process created at least one rule. Exit
// cleanup only runs in that case, so a failed startup never wipes the
// whitelist left by a previous healthy run.
func (c *Controller) Applied() bool { return c.applied }

func (c *Controller) Refresh() {
	select {
	case c.refreshCh <- struct{}{}:
	default:
	}
}

func (c *Controller) Run(ctx context.Context) error {
	c.sync(ctx)
	for {
		next := c.next
		if next.IsZero() {
			next = c.now()
		}
		wait := time.Until(next)
		if wait < 0 {
			wait = 0
		}
		timer := time.NewTimer(wait)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil
		case <-timer.C:
			c.sync(ctx)
		case <-c.refreshCh:
			if !timer.Stop() {
				select {
				case <-timer.C:
				default:
				}
			}
			c.sync(ctx)
		}
	}
}

// RunOnce performs one sync and returns its error. It never deletes rules on exit.
func (c *Controller) RunOnce(ctx context.Context) error {
	c.sync(ctx)
	if c.last.Status == StatusOK {
		return nil
	}
	if c.last.Err != "" {
		return fmt.Errorf("%s", c.last.Err)
	}
	return fmt.Errorf("sync did not complete")
}

func (c *Controller) sync(ctx context.Context) {
	start := c.now()
	snap := Snapshot{
		Status: StatusSyncing,
		At:     start,
		IP:     c.lastIP,
	}
	c.emitState(snap)

	fetchCtx, cancel := context.WithTimeout(ctx, 15*time.Second)
	ip, err := c.fetcher.Fetch(fetchCtx)
	cancel()
	if err != nil {
		c.fail(start, "", fmt.Errorf("获取公网 IP 失败: %w", err))
		return
	}
	snap.IP = ip

	syncer := &rules.Syncer{Backend: c.backend, Now: func() time.Time { return c.now() }, Log: c.log}
	var failures []string
	totalAdded, totalOwnRemoved, totalExpired, totalReplaced := 0, 0, 0, 0
	for _, target := range c.targets {
		select {
		case <-ctx.Done():
			return
		default:
		}
		res, err := syncer.Sync(ctx, target, ip, c.cfg.Ports, c.device)
		if res.Added > 0 || err == nil {
			// Even a partial sync created rules that exit cleanup should remove.
			c.applied = true
		}
		if err != nil {
			failures = append(failures, fmt.Sprintf("%s: %v", target.DisplayName(), err))
			c.emitLog(fmt.Sprintf("%s：同步失败：%v", target.DisplayName(), err))
			continue
		}
		totalAdded += res.Added
		totalOwnRemoved += res.OwnRemoved
		totalExpired += res.Expired
		totalReplaced += res.Replaced
	}

	if len(failures) > 0 {
		c.fail(start, ip, fmt.Errorf("%s", strings.Join(failures, "; ")))
		return
	}

	now := c.now()
	snap.Status = StatusOK
	snap.At = now
	snap.IP = ip
	snap.NextRefresh = now.Add(c.cfg.RefreshDuration())
	snap.Err = ""
	c.next = snap.NextRefresh
	c.retryCount = 0
	c.lastIP = ip
	c.emitState(snap)
	c.log.Info("sync completed",
		"ip", ip,
		"device", c.device,
		"added", totalAdded,
		"own_removed", totalOwnRemoved,
		"expired", totalExpired,
		"replaced", totalReplaced,
		"targets", len(c.targets),
	)
}

// CleanupOwn removes this machine's rules from every target. It is called on
// exit (Ctrl+C, closing the terminal, quitting the UI) and is a no-op unless
// this process already managed to apply rules, so a failed startup never wipes
// the whitelist left by a previous healthy run.
func (c *Controller) CleanupOwn(ctx context.Context) (int, error) {
	if !c.applied {
		return 0, nil
	}
	total := 0
	var failures []string
	for _, target := range c.targets {
		n, err := rules.CleanupDevice(ctx, c.backend, target, c.device)
		total += n
		if err != nil {
			failures = append(failures, fmt.Sprintf("%s: %v", target.DisplayName(), err))
		}
	}
	if len(failures) > 0 {
		return total, fmt.Errorf("%s", strings.Join(failures, "; "))
	}
	return total, nil
}

func (c *Controller) fail(at time.Time, ip string, err error) {
	delay := retryDelays[len(retryDelays)-1]
	if c.retryCount < len(retryDelays) {
		delay = retryDelays[c.retryCount]
	}
	c.retryCount++
	now := c.now()
	next := now.Add(delay)
	if c.retryCount > len(retryDelays) {
		next = now.Add(c.cfg.RefreshDuration())
	}
	snap := Snapshot{
		Status:  StatusError,
		At:      now,
		IP:      ip,
		RetryAt: next,
		Err:     err.Error(),
	}
	c.next = next
	c.last = snap
	c.emitState(snap)
	c.emitLog("解锁失败：" + err.Error())
	c.log.Error("sync failed", "ip", ip, "error", err, "retry_at", next.Format(time.RFC3339))
}

func (c *Controller) emitState(s Snapshot) {
	c.last = s
	select {
	case c.events <- Event{Kind: EventState, State: s}:
	default:
	}
}

func (c *Controller) emitLog(text string) {
	select {
	case c.events <- Event{Kind: EventLog, Text: text}:
	default:
	}
}
