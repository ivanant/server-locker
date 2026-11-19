package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeConfig(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

const validConfig = `{
  "version": 1,
  "provider": "aliyun",
  "aliyun": {
    "access_key_id": "LTAI1234567890",
    "access_key_secret": "secret-value",
    "targets": [
      {"region_id": "cn-hangzhou", "security_group_name": "prod-web"}
    ]
  },
  "ports": [22, 3900, 3389],
  "refresh_minutes": 30
}`

func TestLoadValid(t *testing.T) {
	cfg, err := Load(writeConfig(t, validConfig))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if cfg.Source == "" {
		t.Fatal("expected source")
	}
	if cfg.RefreshDuration().Minutes() != 30 {
		t.Fatalf("refresh = %v", cfg.RefreshDuration())
	}
	if len(cfg.Ports) != 3 {
		t.Fatalf("ports = %v", cfg.Ports)
	}
}

func TestLoadDefaultFailsWithoutCredentials(t *testing.T) {
	_, err := Load("")
	if err == nil || !strings.Contains(err.Error(), "access_key_id") {
		t.Fatalf("expected access_key_id error, got %v", err)
	}
}

func TestValidatePorts(t *testing.T) {
	cases := []struct {
		name  string
		ports string
		want  string
	}{
		{"empty", `[]`, "at least one"},
		{"duplicate", `[22,22]`, "duplicate"},
		{"range", `[0]`, "out of range"},
		{"too many", `[1,2,3,4,5,6,7,8,9,10,11,12,13,14,15,16,17,18,19,20,21]`, "at most"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			body := strings.Replace(validConfig, `"ports": [22, 3900, 3389]`, `"ports": `+tc.ports, 1)
			_, err := Load(writeConfig(t, body))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("expected %q, got %v", tc.want, err)
			}
		})
	}
}

func TestValidateTargets(t *testing.T) {
	both := strings.Replace(validConfig, `{"region_id": "cn-hangzhou", "security_group_name": "prod-web"}`,
		`{"region_id": "cn-hangzhou", "security_group_name": "prod-web", "security_group_id": "sg-1"}`, 1)
	if _, err := Load(writeConfig(t, both)); err != nil {
		t.Fatalf("both name and id should be allowed: %v", err)
	}

	none := strings.Replace(validConfig, `{"region_id": "cn-hangzhou", "security_group_name": "prod-web"}`,
		`{"region_id": "cn-hangzhou"}`, 1)
	_, err := Load(writeConfig(t, none))
	if err == nil || !strings.Contains(err.Error(), "security_group_name or security_group_id") {
		t.Fatalf("expected missing target error, got %v", err)
	}
}

func TestMasked(t *testing.T) {
	cfg, err := Load(writeConfig(t, validConfig))
	if err != nil {
		t.Fatal(err)
	}
	m := cfg.Masked()
	if strings.Contains(m.Aliyun.AccessKeySecret, "secret") {
		t.Fatal("secret leaked")
	}
	if m.Aliyun.AccessKeySecret != "***" {
		t.Fatalf("secret = %q", m.Aliyun.AccessKeySecret)
	}
	if m.Aliyun.AccessKeyID == cfg.Aliyun.AccessKeyID {
		t.Fatal("access key id should be masked")
	}
}
