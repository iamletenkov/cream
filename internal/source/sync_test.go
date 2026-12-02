package source

import (
	"archive/tar"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/iamletenkov/cream/internal/cerr"
	"github.com/iamletenkov/cream/internal/fsx"
	"github.com/iamletenkov/cream/internal/paths"
)

var syncNow = time.Date(2026, 10, 18, 12, 0, 0, 0, time.UTC)

// fakeFetcher serves fixed bodies by URL and counts calls; for https it
// reads the key like the real fetcher and records it.
type fakeFetcher struct {
	bodies map[string][]byte
	calls  int
	keys   []string
}

func (f *fakeFetcher) Fetch(_ context.Context, url string, w io.Writer, limit int64, key KeyFunc) error {
	f.calls++
	if key != nil && strings.HasPrefix(url, "https://") {
		k, err := key()
		if err != nil {
			return err
		}
		f.keys = append(f.keys, k)
	}
	b, ok := f.bodies[url]
	if !ok {
		return cerr.New(cerr.ExitSource, "source.fetch", "нет %s", url)
	}
	if int64(len(b)) > limit {
		return cerr.New(cerr.ExitSource, "source.too_large", "больше лимита")
	}
	_, err := w.Write(b)
	return err
}

// catalogValidator accepts a tree with cream-catalog.yaml and returns its
// content as the catalog version; it records the directories it saw.
type catalogValidator struct{ seen []string }

func (v *catalogValidator) validate(dir string) (string, error) {
	v.seen = append(v.seen, dir)
	b, err := os.ReadFile(filepath.Join(dir, "cream-catalog.yaml"))
	if err != nil {
		return "", cerr.Wrap(err, cerr.ExitData, "manifest.catalog", "нет cream-catalog.yaml")
	}
	return strings.TrimSpace(string(b)), nil
}

func newSyncer(t *testing.T, f Fetcher) (*Syncer, *catalogValidator) {
	t.Helper()
	v := &catalogValidator{}
	return &Syncer{Layout: paths.Layout{Root: t.TempDir()}, Fetch: f, Validate: v.validate,
		Now: func() time.Time { return syncNow }}, v
}

func TestSyncArchive(t *testing.T) {
	t.Parallel()
	good := makeTarGz(t, []tarEntry{{name: "c-4.0.0/", typ: tar.TypeDir},
		{name: "c-4.0.0/cream-catalog.yaml", body: "4.0.0"}, {name: "c-4.0.0/ext/a", body: "a"}})
	const url = "https://portal.example/c.tar.gz"
	ff := &fakeFetcher{bodies: map[string][]byte{url: good}}
	s, v := newSyncer(t, ff)
	src := Source{Name: "stvor", Type: TypeArchive, URL: url, SHA256: strings.ToUpper(sha256Hex(good))}
	e, err := s.Sync(context.Background(), src)
	if err != nil {
		t.Fatalf("Sync: %v", err)
	}
	want := LockEntry{Name: "stvor", Type: TypeArchive, Origin: url, Resolved: "sha256:" + sha256Hex(good),
		SyncedAt: syncNow, CatalogVersion: "4.0.0"}
	if e != want {
		t.Errorf("LockEntry %+v, ждали %+v", e, want)
	}
	cache := s.Layout.SourceCache("stvor")
	if got := readFile(t, filepath.Join(cache, "ext", "a")); got != "a" {
		t.Errorf("кеш: ext/a = %q", got)
	}
	if len(v.seen) != 1 || v.seen[0] == cache {
		t.Errorf("валидатор видел %v: должен проверять частный каталог до подмены", v.seen)
	}
	lock, err := ReadLock(s.Layout.SourcesLock())
	if err != nil || len(lock) != 1 || lock[0] != want {
		t.Fatalf("sources.lock = %+v, %v", lock, err)
	}
	// Никакого мусора рядом с кешем.
	ents, _ := os.ReadDir(filepath.Dir(cache))
	if len(ents) != 1 {
		t.Errorf("рядом с кешем: %v", ents)
	}
}

func TestSyncArchiveSHA256MismatchBeforeExtract(t *testing.T) {
	t.Parallel()
	// Тело — не gzip: несовпадение sha256 должно сработать раньше распаковки.
	const url = "file:///srv/c.tar.gz"
	s, v := newSyncer(t, &fakeFetcher{bodies: map[string][]byte{url: []byte("not a tarball")}})
	_, err := s.Sync(context.Background(), Source{Name: "off", Type: TypeArchive, URL: url, SHA256: hexA})
	wantCerr(t, err, cerr.ExitSource, "source.sha256_mismatch")
	if len(v.seen) != 0 {
		t.Error("валидатор вызван при несовпадении sha256")
	}
	if _, err := os.Lstat(s.Layout.SourceCache("off")); err == nil {
		t.Error("кеш создан")
	}
	if _, err := os.Lstat(s.Layout.SourcesLock()); err == nil {
		t.Error("sources.lock записан")
	}
}

func TestSyncBrokenCatalogKeepsPreviousCache(t *testing.T) {
	t.Parallel()
	const url = "https://x/c.tar.gz"
	v1 := makeTarGz(t, []tarEntry{{name: "cream-catalog.yaml", body: "1.0.0"}, {name: "a", body: "old"}})
	broken := makeTarGz(t, []tarEntry{{name: "a", body: "new"}, {name: "b", body: "new"}})
	hostile := makeTarGz(t, []tarEntry{{name: "cream-catalog.yaml", body: "2"}, {name: "../x", body: "x"}})
	ff := &fakeFetcher{bodies: map[string][]byte{url: v1}}
	s, _ := newSyncer(t, ff)
	src := Source{Name: "s", Type: TypeArchive, URL: url, SHA256: sha256Hex(v1)}
	first, err := s.Sync(context.Background(), src)
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name     string
		body     []byte
		wantExit int
		wantCode string
	}{
		{name: "validator refuses", body: broken, wantExit: cerr.ExitData, wantCode: "manifest.catalog"},
		{name: "hostile archive", body: hostile, wantExit: cerr.ExitSource, wantCode: "source.bad_archive"},
	}
	for _, tc := range tests {
		ff.bodies[url] = tc.body
		_, err := s.Sync(context.Background(), Source{Name: "s", Type: TypeArchive, URL: url, SHA256: sha256Hex(tc.body)})
		wantCerr(t, err, tc.wantExit, tc.wantCode)
		if got := readFile(t, filepath.Join(s.Layout.SourceCache("s"), "a")); got != "old" {
			t.Errorf("%s: прежний кеш подменён: a = %q", tc.name, got)
		}
		lock, _ := ReadLock(s.Layout.SourcesLock())
		if len(lock) != 1 || lock[0] != first {
			t.Errorf("%s: sources.lock изменён: %+v", tc.name, lock)
		}
		ents, _ := os.ReadDir(filepath.Dir(s.Layout.SourceCache("s")))
		if len(ents) != 1 {
			t.Errorf("%s: мусор рядом с кешем: %v", tc.name, ents)
		}
	}
}

func TestSyncReplacesCacheAndKeepsOtherLockEntries(t *testing.T) {
	t.Parallel()
	const url = "https://x/c.tar.gz"
	v1 := makeTarGz(t, []tarEntry{{name: "cream-catalog.yaml", body: "1"}, {name: "gone", body: "old"}})
	v2 := makeTarGz(t, []tarEntry{{name: "cream-catalog.yaml", body: "2"}, {name: "new", body: "new"}})
	ff := &fakeFetcher{bodies: map[string][]byte{url: v1}}
	s, _ := newSyncer(t, ff)
	dev := filepath.Join(t.TempDir(), "dev")
	writeTree(t, dev, map[string]string{"cream-catalog.yaml": "0.1"})
	if _, err := s.Sync(context.Background(), Source{Name: "dev", Type: TypePath, Path: dev}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Sync(context.Background(), Source{Name: "s", Type: TypeArchive, URL: url, SHA256: sha256Hex(v1)}); err != nil {
		t.Fatal(err)
	}
	ff.bodies[url] = v2
	e, err := s.Sync(context.Background(), Source{Name: "s", Type: TypeArchive, URL: url, SHA256: sha256Hex(v2)})
	if err != nil {
		t.Fatal(err)
	}
	cache := s.Layout.SourceCache("s")
	if _, err := os.Lstat(filepath.Join(cache, "gone")); err == nil {
		t.Error("старый файл остался в кеше")
	}
	if readFile(t, filepath.Join(cache, "new")) != "new" {
		t.Error("новый кеш не на месте")
	}
	lock, err := ReadLock(s.Layout.SourcesLock())
	if err != nil || len(lock) != 2 || lock[0].Name != "dev" || lock[1] != e || e.CatalogVersion != "2" {
		t.Errorf("sources.lock = %+v, %v", lock, err)
	}
	ents, _ := os.ReadDir(filepath.Dir(cache))
	if len(ents) != 2 {
		t.Errorf("рядом с кешем: %v", ents)
	}
}

func TestSyncPath(t *testing.T) {
	t.Parallel()
	s, _ := newSyncer(t, nil)
	dev := filepath.Join(t.TempDir(), "dev")
	writeTree(t, dev, map[string]string{"cream-catalog.yaml": "0.1", "ext/x/extension.yaml": "m"})
	if err := os.Symlink("x", filepath.Join(dev, "ext", "y")); err != nil {
		t.Fatal(err)
	}
	e, err := s.Sync(context.Background(), Source{Name: "dev", Type: TypePath, Path: dev})
	if err != nil {
		t.Fatalf("Sync: %v", err)
	}
	digest, err := fsx.TreeDigest(dev)
	if err != nil {
		t.Fatal(err)
	}
	if e.Resolved != digest || e.Origin != dev || e.Type != TypePath || e.CatalogVersion != "0.1" {
		t.Errorf("LockEntry %+v, resolved ждали %s", e, digest)
	}
	cache := s.Layout.SourceCache("dev")
	if st, err := os.Lstat(cache); err != nil || !st.IsDir() {
		t.Fatalf("кеш path — не копия-каталог: %v", err)
	}
	if l, err := os.Readlink(filepath.Join(cache, "ext", "y")); err != nil || l != "x" {
		t.Errorf("ссылка внутри дерева: %q, %v", l, err)
	}

	// Ссылка наружу — отказ, кеш прежний.
	if err := os.Symlink("../../outside", filepath.Join(dev, "ext", "z")); err != nil {
		t.Fatal(err)
	}
	_, err = s.Sync(context.Background(), Source{Name: "dev", Type: TypePath, Path: dev})
	wantCerr(t, err, cerr.ExitSource, "source.path")
	if _, err := os.Lstat(filepath.Join(cache, "ext", "y")); err != nil {
		t.Errorf("прежний кеш тронут: %v", err)
	}

	_, err = s.Sync(context.Background(), Source{Name: "none", Type: TypePath, Path: filepath.Join(dev, "none")})
	wantCerr(t, err, cerr.ExitSource, "source.path")
}

func TestSyncRefusesInvalidSource(t *testing.T) {
	t.Parallel()
	s, _ := newSyncer(t, &fakeFetcher{})
	tests := []struct {
		name     string
		src      Source
		wantExit int
		wantCode string
	}{
		{name: "git", src: Source{Name: "g", Type: "git", URL: "https://x/y.git"}, wantExit: cerr.ExitData, wantCode: "source.reserved"},
		{name: "no sha256", src: Source{Name: "a", Type: TypeArchive, URL: "https://x"}, wantExit: cerr.ExitData, wantCode: "source.invalid"},
		{name: "fetch fails", src: Source{Name: "a", Type: TypeArchive, URL: "https://x/none", SHA256: hexA},
			wantExit: cerr.ExitSource, wantCode: "source.fetch"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			_, err := s.Sync(context.Background(), tc.src)
			wantCerr(t, err, tc.wantExit, tc.wantCode)
		})
	}
}

func TestSyncWithCacheFlagKeepsLockInCache(t *testing.T) {
	t.Parallel()
	s, _ := newSyncer(t, nil)
	s.Layout.CacheDir = filepath.Join(t.TempDir(), "bisquite-cache")
	dev := filepath.Join(t.TempDir(), "dev")
	writeTree(t, dev, map[string]string{"cream-catalog.yaml": "1"})
	if _, err := s.Sync(context.Background(), Source{Name: "dev", Type: TypePath, Path: dev}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(s.Layout.CacheDir, "sources.lock")); err != nil {
		t.Errorf("Р12: sources.lock не в каталоге --cache: %v", err)
	}
	if _, err := os.Stat(filepath.Join(s.Layout.Root, "var/lib/cream/sources.lock")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("Р12: общий sources.lock тронут: %v", err)
	}
}

func TestForget(t *testing.T) {
	t.Parallel()
	s, _ := newSyncer(t, nil)
	for _, n := range []string{"a", "b"} {
		dev := filepath.Join(t.TempDir(), n)
		writeTree(t, dev, map[string]string{"cream-catalog.yaml": n})
		if _, err := s.Sync(context.Background(), Source{Name: n, Type: TypePath, Path: dev}); err != nil {
			t.Fatal(err)
		}
	}
	if err := Forget(s.Layout, "a"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(s.Layout.SourceCache("a")); err == nil {
		t.Error("кеш a остался")
	}
	lock, err := ReadLock(s.Layout.SourcesLock())
	if err != nil || len(lock) != 1 || lock[0].Name != "b" {
		t.Errorf("sources.lock = %+v, %v", lock, err)
	}
	if err := Forget(s.Layout, "never-synced"); err != nil {
		t.Errorf("Forget несинхронизированного: %v", err)
	}
}

// sources.lock is read and the new content prepared before the swap: a
// corrupt lock refuses the sync and the cache stays the previous one.
func TestSyncCorruptLockKeepsCache(t *testing.T) {
	t.Parallel()
	const url = "https://x/c.tar.gz"
	v1 := makeTarGz(t, []tarEntry{{name: "cream-catalog.yaml", body: "1"}, {name: "a", body: "old"}})
	v2 := makeTarGz(t, []tarEntry{{name: "cream-catalog.yaml", body: "2"}, {name: "a", body: "new"}})
	ff := &fakeFetcher{bodies: map[string][]byte{url: v1}}
	s, _ := newSyncer(t, ff)
	if _, err := s.Sync(context.Background(), Source{Name: "s", Type: TypeArchive, URL: url, SHA256: sha256Hex(v1)}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(s.Layout.SourcesLock(), []byte("{broken"), 0o644); err != nil {
		t.Fatal(err)
	}
	ff.bodies[url] = v2
	_, err := s.Sync(context.Background(), Source{Name: "s", Type: TypeArchive, URL: url, SHA256: sha256Hex(v2)})
	wantCerr(t, err, cerr.ExitState, "state.corrupt")
	if got := readFile(t, filepath.Join(s.Layout.SourceCache("s"), "a")); got != "old" {
		t.Errorf("кеш подменён при битом sources.lock: a = %q", got)
	}
	ents, _ := os.ReadDir(filepath.Dir(s.Layout.SourceCache("s")))
	if len(ents) != 1 {
		t.Errorf("мусор рядом с кешем: %v", ents)
	}
}

// A failed write of sources.lock after the swap puts the previous cache back
// (or removes a first-time cache), so the cache and the lock stay in step.
func TestSyncLockWriteFailureRestoresCache(t *testing.T) {
	t.Parallel()
	const url = "https://x/c.tar.gz"
	v1 := makeTarGz(t, []tarEntry{{name: "cream-catalog.yaml", body: "1"}, {name: "a", body: "old"}})
	v2 := makeTarGz(t, []tarEntry{{name: "cream-catalog.yaml", body: "2"}, {name: "a", body: "new"}})
	ff := &fakeFetcher{bodies: map[string][]byte{url: v1}}
	s, _ := newSyncer(t, ff)
	errDisk := errors.New("диск полон")
	s.writeLock = func(string, []byte, os.FileMode) error { return errDisk }
	_, err := s.Sync(context.Background(), Source{Name: "s", Type: TypeArchive, URL: url, SHA256: sha256Hex(v1)})
	wantCerr(t, err, cerr.ExitState, "io.write")
	if _, err := os.Lstat(s.Layout.SourceCache("s")); err == nil {
		t.Error("первый кеш остался без записи в sources.lock")
	}
	s.writeLock = nil
	if _, err := s.Sync(context.Background(), Source{Name: "s", Type: TypeArchive, URL: url, SHA256: sha256Hex(v1)}); err != nil {
		t.Fatal(err)
	}
	s.writeLock = func(string, []byte, os.FileMode) error { return errDisk }
	ff.bodies[url] = v2
	_, err = s.Sync(context.Background(), Source{Name: "s", Type: TypeArchive, URL: url, SHA256: sha256Hex(v2)})
	wantCerr(t, err, cerr.ExitState, "io.write")
	if got := readFile(t, filepath.Join(s.Layout.SourceCache("s"), "a")); got != "old" {
		t.Errorf("прежний кеш не возвращён: a = %q", got)
	}
	ents, _ := os.ReadDir(filepath.Dir(s.Layout.SourceCache("s")))
	if len(ents) != 1 {
		t.Errorf("мусор рядом с кешем: %v", ents)
	}
}

func TestExchange(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	a, b := filepath.Join(dir, "a"), filepath.Join(dir, "b")
	writeTree(t, a, map[string]string{"who": "a"})
	writeTree(t, b, map[string]string{"who": "b"})
	err := exchange(a, b)
	if errors.Is(err, syscall.ENOSYS) || errors.Is(err, syscall.EINVAL) {
		t.Skipf("renameat2 RENAME_EXCHANGE недоступен: %v", err)
	}
	if err != nil {
		t.Fatal(err)
	}
	if readFile(t, filepath.Join(a, "who")) != "b" || readFile(t, filepath.Join(b, "who")) != "a" {
		t.Error("каталоги не поменялись местами")
	}
}

// Without RENAME_EXCHANGE (ENOSYS, EINVAL) swapIn falls back to two renames
// and undo puts the previous cache back; any other error changes nothing.
func TestSwapInFallback(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		xerr    error
		wantErr bool
	}{
		{"ENOSYS", syscall.ENOSYS, false},
		{"EINVAL", syscall.EINVAL, false},
		{"other error", syscall.EPERM, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			next, cache, old := filepath.Join(dir, "next"), filepath.Join(dir, "cache"), filepath.Join(dir, "old")
			writeTree(t, next, map[string]string{"v": "new"})
			writeTree(t, cache, map[string]string{"v": "old"})
			undo, err := swapIn(next, cache, old, func(string, string) error { return tc.xerr })
			if tc.wantErr {
				if err == nil {
					t.Fatal("ждали ошибку")
				}
				if readFile(t, filepath.Join(cache, "v")) != "old" {
					t.Error("кеш изменён при ошибке обмена")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if readFile(t, filepath.Join(cache, "v")) != "new" {
				t.Error("новый кеш не на месте")
			}
			if err := undo(); err != nil {
				t.Fatal(err)
			}
			if readFile(t, filepath.Join(cache, "v")) != "old" {
				t.Error("undo не вернул прежний кеш")
			}
		})
	}
}

// Р13: ключ источника читается только для https-архива — в момент загрузки;
// file://- и path-источник с --auth-file на несуществующий путь
// синхронизируются; https без файла ключа — 69 source.auth_missing.
func TestSyncAuth(t *testing.T) {
	t.Parallel()
	good := makeTarGz(t, []tarEntry{{name: "c/", typ: tar.TypeDir}, {name: "c/cream-catalog.yaml", body: "4.0.0"}})
	sum := sha256Hex(good)
	dir := t.TempDir()
	missing := Auth{AuthFile: filepath.Join(dir, "none"), Dist: "https://portal.example/dist"}

	t.Run("file:// без файла ключа", func(t *testing.T) {
		t.Parallel()
		arch := filepath.Join(t.TempDir(), "c.tar.gz")
		if err := os.WriteFile(arch, good, 0o644); err != nil {
			t.Fatal(err)
		}
		s, _ := newSyncer(t, NewHTTPFetcher(nil))
		s.Auth = func(string) (Auth, error) { return missing, nil }
		if _, err := s.Sync(context.Background(), Source{Name: "stvor", Type: TypeArchive,
			URL: "file://" + arch, SHA256: sum}); err != nil {
			t.Errorf("Sync: %v", err)
		}
	})

	t.Run("path без файла ключа", func(t *testing.T) {
		t.Parallel()
		s, _ := newSyncer(t, nil)
		s.Auth = func(string) (Auth, error) {
			t.Error("ключ запрошен для path")
			return missing, nil
		}
		dev := filepath.Join(t.TempDir(), "dev")
		writeTree(t, dev, map[string]string{"cream-catalog.yaml": "0.1"})
		if _, err := s.Sync(context.Background(), Source{Name: "dev", Type: TypePath, Path: dev}); err != nil {
			t.Errorf("Sync: %v", err)
		}
	})

	const url = "https://portal.example/c.tar.gz"
	t.Run("https без файла ключа", func(t *testing.T) {
		t.Parallel()
		ff := &fakeFetcher{bodies: map[string][]byte{url: good}}
		s, _ := newSyncer(t, ff)
		s.Auth = func(string) (Auth, error) { return missing, nil }
		_, err := s.Sync(context.Background(), Source{Name: "stvor", Type: TypeArchive, URL: url, SHA256: sum})
		wantCerr(t, err, cerr.ExitSource, "source.auth_missing")
		if !strings.Contains(err.Error(), missing.AuthFile) {
			t.Errorf("в ошибке нет пути: %v", err)
		}
		if _, err := os.Stat(s.Layout.SourceCache("stvor")); !os.IsNotExist(err) {
			t.Errorf("кеш появился: %v", err)
		}
	})

	t.Run("https с ключом из файла", func(t *testing.T) {
		t.Parallel()
		key := filepath.Join(t.TempDir(), "key")
		if err := os.WriteFile(key, []byte(testKey+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		ff := &fakeFetcher{bodies: map[string][]byte{url: good}}
		s, _ := newSyncer(t, ff)
		var asked []string
		s.Auth = func(name string) (Auth, error) {
			asked = append(asked, name)
			return Auth{AuthFile: key}, nil
		}
		e, err := s.Sync(context.Background(), Source{Name: "stvor", Type: TypeArchive, URL: url, SHA256: sum})
		if err != nil {
			t.Fatalf("Sync: %v", err)
		}
		if len(ff.keys) != 1 || ff.keys[0] != testKey || len(asked) != 1 || asked[0] != "stvor" {
			t.Errorf("ключи %q, запрошены %q", ff.keys, asked)
		}
		if e.Origin != url {
			t.Errorf("origin %q", e.Origin)
		}
	})

	t.Run("ошибка чтения auth.d — только при https", func(t *testing.T) {
		t.Parallel()
		ff := &fakeFetcher{bodies: map[string][]byte{url: good}}
		s, _ := newSyncer(t, ff)
		s.Auth = func(string) (Auth, error) {
			return Auth{}, cerr.New(cerr.ExitPerm, "perm.auth", "auth.d/stvor.yaml: права шире 0600")
		}
		_, err := s.Sync(context.Background(), Source{Name: "stvor", Type: TypeArchive, URL: url, SHA256: sum})
		wantCerr(t, err, cerr.ExitPerm, "perm.auth")
	})

	t.Run("без Auth — без ключа", func(t *testing.T) {
		t.Parallel()
		ff := &fakeFetcher{bodies: map[string][]byte{url: good}}
		s, _ := newSyncer(t, ff)
		if _, err := s.Sync(context.Background(), Source{Name: "stvor", Type: TypeArchive, URL: url, SHA256: sum}); err != nil {
			t.Fatalf("Sync: %v", err)
		}
		if len(ff.keys) != 1 || ff.keys[0] != "" {
			t.Errorf("ключи %q", ff.keys)
		}
	})
}
