package publicip

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestFetchFallback(t *testing.T) {
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("not an ip"))
	}))
	defer bad.Close()
	good := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("当前 IP：8.8.8.8\n"))
	}))
	defer good.Close()

	f := &Fetcher{
		Client:  good.Client(),
		Sources: []Source{{Name: "bad", URL: bad.URL}, {Name: "good", URL: good.URL}},
	}
	ip, err := f.Fetch(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if ip != "8.8.8.8" {
		t.Fatalf("ip = %q", ip)
	}
}

func TestFetchRejectsPrivate(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte("10.0.0.1"))
	}))
	defer srv.Close()

	f := &Fetcher{Client: srv.Client(), Sources: []Source{{Name: "private", URL: srv.URL}}}
	if _, err := f.Fetch(context.Background()); err == nil {
		t.Fatal("expected error for private IP")
	}
}

func TestIsPublicIPv4(t *testing.T) {
	for _, tc := range []struct {
		ip   string
		want bool
	}{
		{"8.8.8.8", true},
		{"1.1.1.1", true},
		{"10.0.0.1", false},
		{"192.168.1.1", false},
		{"127.0.0.1", false},
		{"169.254.1.1", false},
		{"not-an-ip", false},
	} {
		if got := IsPublicIPv4(tc.ip); got != tc.want {
			t.Errorf("IsPublicIPv4(%q) = %v, want %v", tc.ip, got, tc.want)
		}
	}
}
