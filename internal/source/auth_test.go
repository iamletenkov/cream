package source

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/iamletenkov/cream/internal/cerr"
)

// testKey — значение ключа в тестах; ни одна ошибка и ни один вывод не должны
// его содержать.
const testKey = "hunter2-dist"

func TestAuthPath(t *testing.T) {
	t.Parallel()
	if got, want := AuthPath("/etc/cream/sources.yaml", "stvor"), "/etc/cream/auth.d/stvor.yaml"; got != want {
		t.Errorf("AuthPath = %q, ждали %q", got, want)
	}
	if got, want := AuthPath("/build/s.yaml", "x"), "/build/auth.d/x.yaml"; got != want {
		t.Errorf("AuthPath = %q, ждали %q", got, want)
	}
}

func TestAuthKind(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		a    Auth
		want string
	}{
		{Auth{}, ""},
		{Auth{Dist: "https://h/dist"}, ""},
		{Auth{AuthFile: "/run/secrets/k"}, "file:/run/secrets/k"},
		{Auth{Token: testKey}, "stored"},
	} {
		if got := tc.a.Kind(); got != tc.want {
			t.Errorf("%+v.Kind() = %q, ждали %q", tc.a, got, tc.want)
		}
	}
}

// Р12: auth.d/<имя>.yaml — 0600 в каталоге 0700, атомарно; пустой Auth
// удаляет файл; удаление отсутствующего — не ошибка.
func TestSaveLoadAuth(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	sources := filepath.Join(dir, "sources.yaml")
	want := Auth{Dist: "https://portal.example/dist", AuthFile: "/run/secrets/stvor-dist"}
	if err := SaveAuth(sources, "stvor", want); err != nil {
		t.Fatalf("SaveAuth: %v", err)
	}
	p := AuthPath(sources, "stvor")
	st, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	if st.Mode().Perm() != 0o600 {
		t.Errorf("права файла %04o, ждали 0600", st.Mode().Perm())
	}
	dst, err := os.Stat(filepath.Dir(p))
	if err != nil {
		t.Fatal(err)
	}
	if dst.Mode().Perm() != 0o700 {
		t.Errorf("права каталога %04o, ждали 0700", dst.Mode().Perm())
	}
	got, err := LoadAuth(sources, "stvor", false)
	if err != nil || got != want {
		t.Errorf("LoadAuth = %+v, %v; ждали %+v", got, err, want)
	}
	stored := Auth{Token: testKey}
	if err := SaveAuth(sources, "stvor", stored); err != nil {
		t.Fatal(err)
	}
	if got, err := LoadAuth(sources, "stvor", false); err != nil || got != stored {
		t.Errorf("LoadAuth = %+v, %v", got, err)
	}
	// Каталог, созданный шире, сужается до 0700.
	if err := os.Chmod(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := SaveAuth(sources, "stvor", want); err != nil {
		t.Fatal(err)
	}
	if dst, _ := os.Stat(filepath.Dir(p)); dst.Mode().Perm() != 0o700 {
		t.Errorf("каталог после повторной записи %04o", dst.Mode().Perm())
	}
	if err := SaveAuth(sources, "stvor", Auth{}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(p); !os.IsNotExist(err) {
		t.Errorf("пустой Auth не удалил файл: %v", err)
	}
	if err := RemoveAuth(sources, "stvor"); err != nil {
		t.Errorf("RemoveAuth отсутствующего: %v", err)
	}
	if got, err := LoadAuth(sources, "none", false); err != nil || got != (Auth{}) {
		t.Errorf("LoadAuth отсутствующего = %+v, %v", got, err)
	}
	if left, _ := os.ReadDir(filepath.Dir(p)); len(left) != 0 {
		t.Errorf("в auth.d остались файлы: %v", left)
	}
}

// Р12: права шире 0600 или ссылка — отказ 77 perm.auth даже без проверки
// владельца (частный режим bisquite).
func TestLoadAuthPerm(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	sources := filepath.Join(dir, "sources.yaml")
	if err := SaveAuth(sources, "stvor", Auth{Token: testKey}); err != nil {
		t.Fatal(err)
	}
	p := AuthPath(sources, "stvor")
	if err := os.Chmod(p, 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := LoadAuth(sources, "stvor", false)
	wantCerr(t, err, cerr.ExitPerm, "perm.auth")
	if err := os.Chmod(p, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(p, AuthPath(sources, "link")); err != nil {
		t.Fatal(err)
	}
	_, err = LoadAuth(sources, "link", false)
	wantCerr(t, err, cerr.ExitPerm, "perm.auth")
}

func TestLoadAuthInvalid(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, body string }{
		{"unknown field", "dist: https://h/d\nkey: " + testKey + "\n"},
		{"file and token", "auth_file: /k\ntoken: " + testKey + "\n"},
		{"relative auth_file", "auth_file: k\n"},
		{"bad dist", "dist: http://h/d\ntoken: " + testKey + "\n"},
		{"bad token", "token: \"" + testKey + " x\"\n"},
		{"not a mapping", "- " + testKey + "\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			sources := filepath.Join(dir, "sources.yaml")
			p := AuthPath(sources, "s")
			if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p, []byte(tc.body), 0o600); err != nil {
				t.Fatal(err)
			}
			_, err := LoadAuth(sources, "s", false)
			wantCerr(t, err, cerr.ExitData, "source.auth_invalid")
			if strings.Contains(err.Error(), testKey) {
				t.Errorf("ошибка содержит значение ключа: %v", err)
			}
		})
	}
}

// Р4: файл ключа читается при каждом обращении; нет файла — 69
// source.auth_missing с путём; пустой, большой, многострочный, не обычный —
// 65 source.auth_invalid; значения в тексте ошибки нет.
func TestAuthKeyFile(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	key := filepath.Join(dir, "key")
	if err := os.WriteFile(key, []byte("  "+testKey+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	a := Auth{AuthFile: key}
	if got, err := a.Key(); err != nil || got != testKey {
		t.Fatalf("Key() = %q, %v", got, err)
	}
	if err := os.WriteFile(key, []byte(testKey+"-next"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := a.Key(); err != nil || got != testKey+"-next" {
		t.Errorf("новое содержимое не прочитано: %q, %v", got, err)
	}

	missing := filepath.Join(dir, "none")
	_, err := Auth{AuthFile: missing}.Key()
	wantCerr(t, err, cerr.ExitSource, "source.auth_missing")
	if !strings.Contains(err.Error(), missing) {
		t.Errorf("в ошибке нет пути: %v", err)
	}
	var ce *cerr.Error
	if !errors.As(err, &ce) || ce.Details["auth_file"] != missing {
		t.Errorf("details: %+v", err)
	}

	fifo := filepath.Join(dir, "fifo")
	if err := syscall.Mkfifo(fifo, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		body string
		path string
	}{
		{name: "empty", body: " \n"},
		{name: "too large", body: testKey + strings.Repeat("a", MaxKeySize)},
		{name: "two lines", body: testKey + "\n" + testKey + "\n"},
		{name: "space inside", body: testKey + " " + testKey},
		{name: "control", body: testKey + "\x00"},
		{name: "not ascii", body: testKey + "ключ"},
		{name: "directory", path: dir},
		{name: "fifo", path: fifo},
	} {
		p := tc.path
		if p == "" {
			p = filepath.Join(dir, strings.ReplaceAll(tc.name, " ", "-"))
			if err := os.WriteFile(p, []byte(tc.body), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		_, err := Auth{AuthFile: p}.Key()
		if err == nil {
			t.Errorf("%s: ошибки нет", tc.name)
			continue
		}
		if cerr.ExitCode(err) != cerr.ExitData || cerr.CodeOf(err) != "source.auth_invalid" {
			t.Errorf("%s: %d %s (%v)", tc.name, cerr.ExitCode(err), cerr.CodeOf(err), err)
		}
		if strings.Contains(err.Error(), testKey) {
			t.Errorf("%s: ошибка содержит значение ключа: %v", tc.name, err)
		}
	}

	if got, err := (Auth{Token: testKey}).Key(); err != nil || got != testKey {
		t.Errorf("Key() хранимого = %q, %v", got, err)
	}
	if got, err := (Auth{Dist: "https://h/d"}).Key(); err != nil || got != "" {
		t.Errorf("Key() без ключа = %q, %v", got, err)
	}
}

// ParseKey — ключ со stdin (--auth-stdin): те же правила, что у файла.
func TestParseKey(t *testing.T) {
	t.Parallel()
	if got, err := ParseKey([]byte(testKey + "\r\n")); err != nil || got != testKey {
		t.Errorf("ParseKey = %q, %v", got, err)
	}
	for _, in := range []string{"", "\n", testKey + "\n" + testKey, strings.Repeat("a", MaxKeySize+1)} {
		_, err := ParseKey([]byte(in))
		wantCerr(t, err, cerr.ExitData, "source.auth_invalid")
		if strings.Contains(err.Error(), testKey) {
			t.Errorf("ошибка содержит значение ключа: %v", err)
		}
	}
}

// Р5: база раздачи — только https с хостом, без учётных данных, запроса и
// фрагмента; конечный / срезается.
func TestCheckDist(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{
		"https://portal.example/dist":       "https://portal.example/dist",
		"https://portal.example:8443/dist/": "https://portal.example:8443/dist",
		"https://portal.example":            "https://portal.example",
	} {
		if got, err := CheckDist(in); err != nil || got != want {
			t.Errorf("CheckDist(%q) = %q, %v; ждали %q", in, got, err, want)
		}
	}
	for _, in := range []string{"", "http://portal.example/dist", "file:///dist", "https:///dist",
		"https://u:" + testKey + "@portal.example/dist", "https://portal.example/dist?k=1",
		"https://portal.example/dist#x", "portal.example/dist"} {
		_, err := CheckDist(in)
		if err == nil {
			t.Errorf("CheckDist(%q): ошибки нет", in)
			continue
		}
		if strings.Contains(err.Error(), testKey) {
			t.Errorf("ошибка содержит учётные данные: %v", err)
		}
	}
}
