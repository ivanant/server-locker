package config

import (
	"bytes"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strings"
	"time"

	assets "server-locker"
)

//go:embed all:embedded
var embeddedFS embed.FS

const (
	embeddedConfigPath = "embedded/config.json"

	defaultRefreshMinutes = 30
	maxPorts              = 20
)

type Target struct {
	RegionID          string `json:"region_id"`
	SecurityGroupName string `json:"security_group_name,omitempty"`
	SecurityGroupID   string `json:"security_group_id,omitempty"`
}

type Aliyun struct {
	AccessKeyID     string   `json:"access_key_id"`
	AccessKeySecret string   `json:"access_key_secret"`
	Targets         []Target `json:"targets"`
}

type Config struct {
	Version        int    `json:"version"`
	Provider       string `json:"provider"`
	Aliyun         Aliyun `json:"aliyun"`
	Ports          []int  `json:"ports"`
	RefreshMinutes int    `json:"refresh_minutes"`
	Source         string `json:"-"`
}

// Load reads an explicit config path when provided, otherwise the embedded
// config.json, falling back to the embedded default template.
func Load(path string) (*Config, error) {
	if path != "" {
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, fmt.Errorf("read config %s: %w", path, err)
		}
		cfg, err := parse(data, path)
		if err != nil {
			return nil, err
		}
		cfg.Source = path
		return cfg, nil
	}

	if data, err := embeddedFS.ReadFile(embeddedConfigPath); err == nil {
		cfg, err := parse(data, "embedded config.json")
		if err != nil {
			return nil, err
		}
		cfg.Source = "embedded config.json"
		return cfg, nil
	} else if !errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("read embedded config: %w", err)
	}

	data := assets.DefaultConfig
	cfg, err := parse(data, "config-default.json")
	if err != nil {
		return nil, err
	}
	cfg.Source = "config-default.json"
	return cfg, nil
}

func parse(data []byte, source string) (*Config, error) {
	data = bytes.TrimPrefix(data, []byte{0xEF, 0xBB, 0xBF})
	var cfg Config
	if err := json.Unmarshal(data, &cfg); err != nil {
		return nil, fmt.Errorf("parse %s: %w", source, err)
	}
	cfg.applyDefaults()
	if err := cfg.Validate(); err != nil {
		return nil, fmt.Errorf("%s: %w", source, err)
	}
	return &cfg, nil
}

func (c *Config) applyDefaults() {
	if c.Version == 0 {
		c.Version = 1
	}
	c.Provider = strings.ToLower(strings.TrimSpace(c.Provider))
	if c.Provider == "" {
		c.Provider = "aliyun"
	}
	if c.RefreshMinutes == 0 {
		c.RefreshMinutes = defaultRefreshMinutes
	}
	for i := range c.Aliyun.Targets {
		c.Aliyun.Targets[i].RegionID = strings.TrimSpace(c.Aliyun.Targets[i].RegionID)
		c.Aliyun.Targets[i].SecurityGroupName = strings.TrimSpace(c.Aliyun.Targets[i].SecurityGroupName)
		c.Aliyun.Targets[i].SecurityGroupID = strings.TrimSpace(c.Aliyun.Targets[i].SecurityGroupID)
	}
}

func (c *Config) Validate() error {
	if c.Version != 1 {
		return fmt.Errorf("unsupported config version %d", c.Version)
	}
	if c.Provider != "aliyun" {
		return fmt.Errorf("unsupported provider %q", c.Provider)
	}
	if strings.TrimSpace(c.Aliyun.AccessKeyID) == "" {
		return errors.New("aliyun.access_key_id is required")
	}
	if strings.TrimSpace(c.Aliyun.AccessKeySecret) == "" {
		return errors.New("aliyun.access_key_secret is required")
	}
	if len(c.Aliyun.Targets) == 0 {
		return errors.New("aliyun.targets must contain at least one target")
	}
	if err := validateTargets(c.Aliyun.Targets); err != nil {
		return err
	}
	if err := validatePorts(c.Ports); err != nil {
		return err
	}
	if c.RefreshMinutes < 1 || c.RefreshMinutes > 1440 {
		return fmt.Errorf("refresh_minutes must be between 1 and 1440")
	}
	return nil
}

func validateTargets(targets []Target) error {
	seen := make(map[string]struct{}, len(targets))
	for i, t := range targets {
		if t.RegionID == "" {
			return fmt.Errorf("aliyun.targets[%d].region_id is required", i)
		}
		if t.SecurityGroupName == "" && t.SecurityGroupID == "" {
			return fmt.Errorf("aliyun.targets[%d] must set security_group_name or security_group_id", i)
		}
		key := t.RegionID + "\x00" + t.SecurityGroupID + "\x00" + t.SecurityGroupName
		if _, ok := seen[key]; ok {
			return fmt.Errorf("duplicate target %s/%s", t.RegionID, t.DisplayName())
		}
		seen[key] = struct{}{}
	}
	return nil
}

func validatePorts(ports []int) error {
	if len(ports) == 0 {
		return errors.New("ports must contain at least one port")
	}
	if len(ports) > maxPorts {
		return fmt.Errorf("ports supports at most %d entries", maxPorts)
	}
	seen := make(map[int]struct{}, len(ports))
	for _, p := range ports {
		if p < 1 || p > 65535 {
			return fmt.Errorf("port %d is out of range 1-65535", p)
		}
		if _, ok := seen[p]; ok {
			return fmt.Errorf("duplicate port %d", p)
		}
		seen[p] = struct{}{}
	}
	return nil
}

func (c *Config) RefreshDuration() time.Duration {
	return time.Duration(c.RefreshMinutes) * time.Minute
}

// Masked returns a copy safe to print. It never exposes the secret.
func (c *Config) Masked() Config {
	out := *c
	out.Aliyun.AccessKeyID = maskAccessKeyID(c.Aliyun.AccessKeyID)
	out.Aliyun.AccessKeySecret = "***"
	out.Aliyun.Targets = append([]Target(nil), c.Aliyun.Targets...)
	return out
}

func maskAccessKeyID(id string) string {
	if len(id) <= 8 {
		return "***"
	}
	return id[:4] + "****" + id[len(id)-4:]
}

func (t Target) DisplayName() string {
	if t.SecurityGroupName != "" {
		return t.SecurityGroupName
	}
	return t.SecurityGroupID
}

func (t Target) IsID() bool {
	return t.SecurityGroupID != ""
}
