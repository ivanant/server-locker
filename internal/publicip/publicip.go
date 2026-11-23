package publicip

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"regexp"
	"strings"
	"time"
)

var ipv4Pattern = regexp.MustCompile(`\b(?:\d{1,3}\.){3}\d{1,3}\b`)

type Source struct {
	Name string
	URL  string
}

type Fetcher struct {
	Client  *http.Client
	Sources []Source
}

func New() *Fetcher {
	return &Fetcher{
		Client: &http.Client{Timeout: 5 * time.Second},
		Sources: []Source{
			{Name: "ipip", URL: "https://myip.ipip.net"},
			{Name: "ipw.cn", URL: "https://4.ipw.cn"},
			{Name: "ipify", URL: "https://api.ipify.org"},
			{Name: "ifconfig.me", URL: "https://ifconfig.me/ip"},
			{Name: "ipinfo.io", URL: "https://ipinfo.io/ip"},
		},
	}
}

func (f *Fetcher) Fetch(ctx context.Context) (string, error) {
	if len(f.Sources) == 0 {
		return "", fmt.Errorf("no public IP sources configured")
	}
	var errs []string
	for _, src := range f.Sources {
		ip, err := f.fetchOne(ctx, src)
		if err == nil {
			return ip, nil
		}
		errs = append(errs, src.Name+": "+err.Error())
	}
	return "", fmt.Errorf("all public IP sources failed: %s", strings.Join(errs, "; "))
}

func (f *Fetcher) fetchOne(ctx context.Context, src Source) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, src.URL, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", "server-locker/1.0.0")
	resp, err := f.Client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
	if err != nil {
		return "", err
	}
	for _, candidate := range ipv4Pattern.FindAllString(string(body), -1) {
		if IsPublicIPv4(candidate) {
			return candidate, nil
		}
	}
	return "", fmt.Errorf("no public IPv4 in response")
}

func IsPublicIPv4(s string) bool {
	ip := net.ParseIP(strings.TrimSpace(s))
	if ip == nil || ip.To4() == nil {
		return false
	}
	if ip.IsUnspecified() || ip.IsLoopback() || ip.IsPrivate() ||
		ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsMulticast() {
		return false
	}
	return true
}
