package decision

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestSystemOneResponsePrivacy(t *testing.T) {
	const canary = "private-recording-canary"
	for _, tc := range []struct {
		name   string
		status int
		body   string
		class  string
	}{
		{"service message", 502, `{"error":{"message":"` + canary + `"}}`, "service"},
		{"invalid number", 200, `{"usage":{"latency_ms":"` + canary + `"}}`, "decode"},
		{"invalid answer", 200, `{"answers":{"q-choice":{"type":"` + canary + `","choice":"` + canary + `","probabilities":{"` + canary + `":1}}}}`, "invalid result"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tc.status)
				io.WriteString(w, tc.body)
			}))
			defer srv.Close()
			c := SystemOneClient{Endpoint: srv.URL}
			_, err := c.Evaluate(context.Background(), canary, testQuestions())
			if err == nil || strings.Contains(err.Error(), canary) {
				t.Fatal("expected a redacted response error")
			}
			for _, field := range []string{tc.class, fmt.Sprintf("status=%d", tc.status), fmt.Sprintf("bytes_read=%d", len(tc.body))} {
				if !strings.Contains(err.Error(), field) {
					t.Errorf("response error missing %q", field)
				}
			}
		})
	}
}

type inspectDeadline func(*http.Request) (*http.Response, error)

func (f inspectDeadline) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestSystemOneDeadlineWithoutParent(t *testing.T) {
	for _, tc := range []struct {
		name    string
		custom  bool
		timeout time.Duration
		want    time.Duration
	}{
		{"default client", false, 0, 45 * time.Second},
		{"custom unbounded client", true, 0, 45 * time.Second},
		{"explicit longer timeout", true, 3 * time.Minute, 3 * time.Minute},
	} {
		t.Run(tc.name, func(t *testing.T) {
			start := time.Now()
			probe := inspectDeadline(func(req *http.Request) (*http.Response, error) {
				d, ok := req.Context().Deadline()
				if !ok || d.Before(start.Add(tc.want)) || d.After(time.Now().Add(tc.want)) {
					t.Errorf("request deadline %v, want timeout %s", d, tc.want)
				}
				return nil, errors.New("end deadline probe")
			})
			c := SystemOneClient{Endpoint: "http://localhost"}
			if tc.custom {
				c.HTTPClient = &http.Client{Transport: probe, Timeout: tc.timeout}
			} else {
				previous := http.DefaultTransport
				http.DefaultTransport = probe
				defer func() { http.DefaultTransport = previous }()
			}
			_, _ = c.Evaluate(context.Background(), "state", testQuestions())
		})
	}
}

func TestSystemOneUnresponsiveService(t *testing.T) {
	stop := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		io.Copy(io.Discard, r.Body)
		select {
		case <-r.Context().Done():
		case <-stop:
		}
	}))
	defer srv.Close()
	defer close(stop)
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	c := SystemOneClient{Endpoint: srv.URL, HTTPClient: srv.Client()}
	result := make(chan error, 1)
	go func() {
		_, err := c.Evaluate(ctx, "state", testQuestions())
		result <- err
	}()
	select {
	case err := <-result:
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("unresponsive service returned %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("request outlived parent deadline")
	}
}
