package github

import (
	"archive/zip"
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"
)

// client returns a client of h whose pauses take no time but are recorded.
func client(t *testing.T, h http.HandlerFunc) (*Client, *[]time.Duration) {
	t.Helper()
	ts := httptest.NewServer(h)
	t.Cleanup(ts.Close)
	c := NewClient(ts.URL, "acme/api", "t0ken", "test")
	var waits []time.Duration
	c.Wait = func(_ context.Context, d time.Duration) error { waits = append(waits, d); return nil }
	return c, &waits
}

func TestRetries(t *testing.T) {
	for name, tt := range map[string]struct {
		fail  func(w http.ResponseWriter)
		waits []time.Duration
		err   string
	}{
		"outage": {fail: func(w http.ResponseWriter) { w.WriteHeader(502) }, waits: []time.Duration{time.Second}},
		"asked to wait": {fail: func(w http.ResponseWriter) {
			w.Header().Set("Retry-After", "7")
			w.WriteHeader(403)
		}, waits: []time.Duration{7 * time.Second}},
		"hourly limit": {fail: func(w http.ResponseWriter) {
			w.Header().Set("X-RateLimit-Remaining", "0")
			w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(time.Now().Add(time.Hour).Unix(), 10))
			w.WriteHeader(403)
		}, err: "no more requests with this token until"},
		"forbidden": {fail: func(w http.ResponseWriter) {
			w.WriteHeader(403)
			fmt.Fprint(w, `{"message":"Resource not accessible by integration"}`)
		}, err: "GitHub answered 403: Resource not accessible by integration"},
		"not found": {fail: func(w http.ResponseWriter) { w.WriteHeader(404) }, err: "may not read its Actions"},
	} {
		t.Run(name, func(t *testing.T) {
			n := 0
			c, waits := client(t, func(w http.ResponseWriter, _ *http.Request) {
				if n++; n == 1 {
					tt.fail(w)
					return
				}
				fmt.Fprint(w, `{"id":5}`)
			})
			r, err := c.Run(t.Context(), 5)
			if tt.err != "" {
				if err == nil || !strings.Contains(err.Error(), tt.err) || n != 1 {
					t.Fatalf("got %v after %d requests, want %q after one", err, n, tt.err)
				}
				return
			}
			if err != nil || r.ID != 5 || fmt.Sprint(*waits) != fmt.Sprint(tt.waits) {
				t.Errorf("run %d, error %v, pauses %v; want pauses %v", r.ID, err, *waits, tt.waits)
			}
		})
	}
}

func TestPace(t *testing.T) {
	c, waits := client(t, func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, `{}`) })
	for range perMinute {
		c.sent = append(c.sent, time.Now().Add(-20*time.Second))
	}
	c.Wait = func(_ context.Context, d time.Duration) error {
		*waits = append(*waits, d)
		c.sent = nil
		return nil
	}
	if _, err := c.Run(t.Context(), 1); err != nil {
		t.Fatal(err)
	}
	if len(*waits) != 1 || (*waits)[0] < 30*time.Second || (*waits)[0] > 40*time.Second {
		t.Errorf("paused %v, want about 40s once", *waits)
	}
}

func TestArtifactsStopAtTime(t *testing.T) {
	since := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	c, _ := client(t, func(w http.ResponseWriter, r *http.Request) {
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		if page > Parallel {
			t.Errorf("asked for page %d", page)
		}
		var items []string
		for i := range perPage {
			// Page 3 is too old, and each page repeats the last entry of the
			// one before.
			at := since.Add(time.Duration(5-2*page) * time.Hour)
			items = append(items, fmt.Sprintf(`{"id":%d,"created_at":%q}`, 100000-page*(perPage-1)-i, at.Format(time.RFC3339)))
		}
		fmt.Fprintf(w, `{"artifacts":[%s]}`, strings.Join(items, ","))
	})
	got, err := c.Artifacts(t.Context(), since)
	if err != nil || len(got) != 2*perPage-1 {
		t.Errorf("%d artifacts, %v; want %d", len(got), err, 2*perPage-1)
	}
}

func TestXMLFiles(t *testing.T) {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	big := strings.Repeat("0123456789", 300_000)
	for _, f := range []struct{ name, body string }{{"a/1.xml", big}, {"b.txt", "no"}, {"dir.xml/", ""}, {"2.XML", "<x/>"}} {
		w, err := zw.CreateHeader(&zip.FileHeader{Name: f.name, Method: zip.Store})
		if err != nil {
			t.Fatal(err)
		}
		_, _ = io.WriteString(w, f.body)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	for _, mode := range []string{"parts", "whole", "expires"} {
		t.Run(mode, func(t *testing.T) {
			located, requests := 0, 0
			var c *Client
			c, _ = client(t, func(w http.ResponseWriter, r *http.Request) {
				if strings.HasSuffix(r.URL.Path, "/zip") {
					located++
					w.Header().Set("Location", c.BaseURL+"/blob?sig=s3cret")
					w.WriteHeader(http.StatusFound)
					return
				}
				if r.Header.Get("Authorization") != "" {
					t.Error("the storage got the token")
				}
				requests++
				switch {
				case mode == "whole":
					_, _ = w.Write(buf.Bytes())
				case mode == "expires" && requests%3 == 0:
					w.WriteHeader(http.StatusForbidden)
				default:
					http.ServeContent(w, r, "", time.Time{}, bytes.NewReader(buf.Bytes()))
				}
			})
			files, err := c.XMLFiles(t.Context(), Artifact{ID: 9, Name: "x", Size: int64(buf.Len())})
			if err != nil || len(files) != 2 {
				t.Fatalf("%d files, %v; want 2", len(files), err)
			}
			for i, want := range []string{big, "<x/>"} {
				r, err := files[i].Open()
				if err != nil {
					t.Fatal(err)
				}
				got, err := io.ReadAll(r)
				if err != nil || string(got) != want {
					t.Errorf("%s: %d bytes, %v; want %d", files[i].Name, len(got), err, len(want))
				}
			}
			if mode == "expires" && located < 2 {
				t.Error("did not ask for a new address")
			}
			if mode == "parts" && requests > 6 {
				t.Errorf("%d requests for 3 MB", requests)
			}
		})
	}
}

// The signature in the address gives access to the artifact.
func TestErrorsHideTheAddress(t *testing.T) {
	c, _ := client(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Location", "http://127.0.0.1:1/blob?sig=s3cret")
		w.WriteHeader(http.StatusFound)
	})
	_, err := c.XMLFiles(t.Context(), Artifact{ID: 9, Name: "x", Size: 100})
	if err == nil || strings.Contains(err.Error(), "s3cret") {
		t.Errorf("error %v", err)
	}
}

func TestWorkflow(t *testing.T) {
	for p, want := range map[string]string{".github/workflows/ci.yml": "ci", ".github/workflows/nightly.yaml@refs/heads/main": "nightly", "dynamic/github-code-scanning/codeql": "codeql"} {
		if got := (Run{Path: p}).Workflow(); got != want {
			t.Errorf("%s: %q, want %q", p, got, want)
		}
	}
}
