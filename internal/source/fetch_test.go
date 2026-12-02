package source

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/iamletenkov/cream/internal/cerr"
)

func TestHTTPFetcher(t *testing.T) {
	t.Parallel()
	body := strings.Repeat("x", 1000)
	plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(plain.Close)
	var srv *httptest.Server
	srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/ok":
			_, _ = w.Write([]byte(body))
		case r.URL.Path == "/missing":
			http.NotFound(w, r)
		case r.URL.Path == "/to-http":
			http.Redirect(w, r, plain.URL+"/ok", http.StatusFound)
		case strings.HasPrefix(r.URL.Path, "/hop/"):
			n, _ := strconv.Atoi(strings.TrimPrefix(r.URL.Path, "/hop/"))
			if n == 0 {
				_, _ = w.Write([]byte(body))
				return
			}
			http.Redirect(w, r, fmt.Sprintf("%s/hop/%d", srv.URL, n-1), http.StatusFound)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(srv.Close)

	file := filepath.Join(t.TempDir(), "c.tar.gz")
	if err := os.WriteFile(file, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name     string
		url      string
		limit    int64
		wantExit int
		wantCode string
	}{
		{name: "https", url: srv.URL + "/ok", limit: MaxArchiveSize},
		{name: "five redirects https→https", url: srv.URL + "/hop/5", limit: MaxArchiveSize},
		{name: "six redirects", url: srv.URL + "/hop/6", limit: MaxArchiveSize,
			wantExit: cerr.ExitSource, wantCode: "source.redirect"},
		{name: "redirect https→http", url: srv.URL + "/to-http", limit: MaxArchiveSize,
			wantExit: cerr.ExitSource, wantCode: "source.redirect"},
		{name: "http is refused", url: plain.URL + "/ok", limit: MaxArchiveSize,
			wantExit: cerr.ExitSource, wantCode: "source.fetch"},
		{name: "404", url: srv.URL + "/missing", limit: MaxArchiveSize,
			wantExit: cerr.ExitSource, wantCode: "source.fetch"},
		{name: "limit exactly the size", url: srv.URL + "/ok", limit: int64(len(body))},
		{name: "over the limit", url: srv.URL + "/ok", limit: int64(len(body)) - 1,
			wantExit: cerr.ExitSource, wantCode: "source.too_large"},
		{name: "file://", url: "file://" + file, limit: MaxArchiveSize},
		{name: "file:// over the limit", url: "file://" + file, limit: 10,
			wantExit: cerr.ExitSource, wantCode: "source.too_large"},
		{name: "file:// missing", url: "file://" + file + ".none", limit: MaxArchiveSize,
			wantExit: cerr.ExitSource, wantCode: "source.fetch"},
		{name: "file:// directory", url: "file://" + filepath.Dir(file), limit: MaxArchiveSize,
			wantExit: cerr.ExitSource, wantCode: "source.fetch"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := NewHTTPFetcher(srv.Client())
			var buf bytes.Buffer
			err := f.Fetch(context.Background(), tc.url, &buf, tc.limit, nil)
			if tc.wantExit != 0 {
				wantCerr(t, err, tc.wantExit, tc.wantCode)
				return
			}
			if err != nil {
				t.Fatalf("Fetch: %v", err)
			}
			if buf.String() != body {
				t.Errorf("получено %d байт, ждали %d", buf.Len(), len(body))
			}
		})
	}
}

func TestHTTPFetcherDoesNotMutateClient(t *testing.T) {
	t.Parallel()
	c := &http.Client{}
	_ = NewHTTPFetcher(c)
	if c.CheckRedirect != nil {
		t.Error("NewHTTPFetcher изменил переданный клиент")
	}
	if NewHTTPFetcher(nil) == nil {
		t.Error("NewHTTPFetcher(nil) = nil")
	}
}

// A server that sends part of the body and then goes silent is cut off after
// the idle timeout: 69 source.fetch, not a hang until the overall timeout.
func TestHTTPFetcherIdleTimeout(t *testing.T) {
	t.Parallel()
	stop := make(chan struct{})
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", "1000")
		_, _ = w.Write([]byte("partial"))
		w.(http.Flusher).Flush()
		select {
		case <-stop:
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(srv.Close)
	t.Cleanup(func() { close(stop) })
	f, ok := NewHTTPFetcher(srv.Client()).(*httpFetcher)
	if !ok {
		t.Fatal("не *httpFetcher")
	}
	f.idle = 200 * time.Millisecond
	start := time.Now()
	var buf bytes.Buffer
	err := f.Fetch(context.Background(), srv.URL+"/slow", &buf, MaxArchiveSize, nil)
	wantCerr(t, err, cerr.ExitSource, "source.fetch")
	if el := time.Since(start); el > 10*time.Second {
		t.Errorf("обрыв через %v", el)
	}
	if !strings.Contains(err.Error(), "нет данных") {
		t.Errorf("ошибка %v: ждали упоминание простоя", err)
	}
	if buf.String() != "partial" {
		t.Errorf("получено %q", buf.String())
	}
}

// Р5, Р13: Authorization: Bearer уходит только на хост (схема, хост, порт)
// запроса; перенаправление на другой хост — без заголовка, хотя Go сам
// переносит его на тот же hostname с другим портом. Ключ читается только
// для https и только в момент запроса.
func TestHTTPFetcherAuth(t *testing.T) {
	t.Parallel()
	const key = "hunter2-dist"
	type seen struct{ path, auth string }
	got := make(chan seen, 16)
	handler := func(other *httptest.Server) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			got <- seen{r.URL.Path, r.Header.Get("Authorization")}
			switch r.URL.Path {
			case "/to-self":
				http.Redirect(w, r, "/ok", http.StatusFound)
			case "/to-other":
				http.Redirect(w, r, other.URL+"/ok", http.StatusFound)
			default:
				_, _ = w.Write([]byte("body"))
			}
		}
	}
	// Оба сервера — 127.0.0.1 с общим тестовым сертификатом, разные порты.
	other := httptest.NewTLSServer(handler(nil))
	t.Cleanup(other.Close)
	srv := httptest.NewTLSServer(handler(other))
	t.Cleanup(srv.Close)
	calls := 0
	keyFn := func() (string, error) { calls++; return key, nil }
	f := NewHTTPFetcher(srv.Client())

	fetch := func(url string, k KeyFunc) []seen {
		t.Helper()
		var buf bytes.Buffer
		if err := f.Fetch(context.Background(), url, &buf, MaxArchiveSize, k); err != nil {
			t.Fatalf("Fetch %s: %v", url, err)
		}
		var out []seen
		for {
			select {
			case s := <-got:
				out = append(out, s)
			default:
				return out
			}
		}
	}
	if s := fetch(srv.URL+"/ok", keyFn); len(s) != 1 || s[0].auth != "Bearer "+key {
		t.Errorf("тот же хост: %+v", s)
	}
	if s := fetch(srv.URL+"/to-self", keyFn); len(s) != 2 || s[1].auth != "Bearer "+key {
		t.Errorf("перенаправление на тот же хост: %+v", s)
	}
	if s := fetch(srv.URL+"/to-other", keyFn); len(s) != 2 || s[0].auth != "Bearer "+key || s[1].auth != "" {
		t.Errorf("перенаправление на другой хост: %+v", s)
	}
	if s := fetch(srv.URL+"/ok", nil); len(s) != 1 || s[0].auth != "" {
		t.Errorf("без ключа: %+v", s)
	}
	if s := fetch(srv.URL+"/ok", func() (string, error) { return "", nil }); len(s) != 1 || s[0].auth != "" {
		t.Errorf("пустой ключ: %+v", s)
	}
	if calls != 3 {
		t.Errorf("ключ прочитан %d раз, ждали 3 (по разу на загрузку)", calls)
	}

	// file:// — ключ не читается вовсе (Р13).
	file := filepath.Join(t.TempDir(), "c.tar.gz")
	if err := os.WriteFile(file, []byte("body"), 0o644); err != nil {
		t.Fatal(err)
	}
	failing := func() (string, error) {
		t.Error("ключ прочитан для file://")
		return "", nil
	}
	var buf bytes.Buffer
	if err := f.Fetch(context.Background(), "file://"+file, &buf, MaxArchiveSize, failing); err != nil {
		t.Errorf("file://: %v", err)
	}

	// Ошибка чтения ключа (нет файла) — отказ загрузки с её кодом, запроса нет.
	missing := func() (string, error) {
		return "", cerr.New(cerr.ExitSource, "source.auth_missing", "нет файла ключа /run/secrets/x")
	}
	err := f.Fetch(context.Background(), srv.URL+"/ok", &buf, MaxArchiveSize, missing)
	wantCerr(t, err, cerr.ExitSource, "source.auth_missing")
	select {
	case s := <-got:
		t.Errorf("запрос ушёл без ключа: %+v", s)
	default:
	}
}
