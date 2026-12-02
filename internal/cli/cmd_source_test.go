package cli

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/iamletenkov/cream/internal/fsx"
	"github.com/iamletenkov/cream/internal/manifest"
	"github.com/iamletenkov/cream/internal/paths"
	"github.com/iamletenkov/cream/internal/source"
)

// sourceTestDeps — сборка cream 1.0.0 (как релиз, без platform.dev_build) и
// настоящий загрузчик: тесты ходят только по file://, без сети.
func sourceTestDeps() catalogDeps {
	return catalogDeps{cream: manifest.ParseCreamBuild("1.0.0"), fetch: source.NewHTTPFetcher(nil), arch: "amd64"}
}

// sourceRunCLI — как runCLI, но с командами источников и каталога на deps
// (сквозь тот же диспетчер run).
func sourceRunCLI(t *testing.T, d catalogDeps, in cliIn, args ...string) cliOut {
	t.Helper()
	var stdout, stderr bytes.Buffer
	app := App{Stdin: strings.NewReader(in.Stdin), Stdout: &stdout, Stderr: &stderr,
		Env:  func(k string) string { return in.Env[k] },
		Euid: func() int { return in.Euid },
		Now:  func() time.Time { return cliNow }}
	if in.Root != "" {
		args = append([]string{"--root", in.Root}, args...)
	}
	cmds := append(sourceCommandsWith(d), catalogCommandsWith(d)...)
	code := run(args, app, cmds)
	return cliOut{Code: code, Stdout: stdout.String(), Stderr: stderr.String()}
}

// sourceCopyFixture копирует каталог testdata/<rel> под root/src/<name> и
// возвращает путь копии (пути в выводе тогда заменяет normRoot).
func sourceCopyFixture(t *testing.T, root, name string, rel ...string) string {
	t.Helper()
	dst := filepath.Join(root, "src", name)
	if err := fsx.CopyTree(cliTestdataDir(t, rel...), dst); err != nil {
		t.Fatal(err)
	}
	return dst
}

// sourcePackFixture упаковывает каталог dir в root/<name>.tar.gz и
// возвращает file://-URL и sha256 архива.
func sourcePackFixture(t *testing.T, root, name, dir string) (string, string) {
	t.Helper()
	var buf bytes.Buffer
	if err := source.Pack(dir, &buf, time.Unix(0, 0)); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(root, name+".tar.gz")
	if err := os.WriteFile(p, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(buf.Bytes())
	return "file://" + p, hex.EncodeToString(sum[:])
}

// sourceEnvelope разбирает конверт --json.
type sourceEnvelope struct {
	OK       bool            `json:"ok"`
	Result   json.RawMessage `json:"result"`
	Warnings []struct {
		Code    string         `json:"code"`
		Details map[string]any `json:"details"`
	} `json:"warnings"`
	Error *struct {
		Code    string         `json:"code"`
		Details map[string]any `json:"details"`
	} `json:"error"`
}

func sourceParse(t *testing.T, out cliOut) sourceEnvelope {
	t.Helper()
	var env sourceEnvelope
	if err := json.Unmarshal([]byte(out.Stdout), &env); err != nil {
		t.Fatalf("конверт: %v\n%s\nstderr:\n%s", err, out.Stdout, out.Stderr)
	}
	return env
}

func sourceErrCode(t *testing.T, out cliOut) string {
	t.Helper()
	env := sourceParse(t, out)
	if env.Error == nil {
		return ""
	}
	return env.Error.Code
}

func sourceNames(t *testing.T, l paths.Layout) []string {
	t.Helper()
	f, err := source.LoadFile(l.Sources(), false)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, s := range f.Sources {
		out = append(out, s.Name)
	}
	return out
}

// TestGoldenSource — формы result `cream source …` (§9.1, §11.4).
func TestGoldenSource(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	d := sourceTestDeps()
	d.cream = manifest.ParseCreamBuild("1.1.0") // каталог фикстур со стадиями configure cream 1.1
	in := cliIn{Root: root}
	cat := sourceCopyFixture(t, root, "catalog", "catalog")
	next := sourceCopyFixture(t, root, "catalog-next", "catalog-next")
	url, sum := sourcePackFixture(t, root, "next", next)

	steps := []struct {
		name     string
		args     []string
		wantExit int
	}{
		{name: "source-add-sync", args: []string{"source", "add", "fx", "--path", cat, "--sync", "--json"}},
		{name: "source-add-unchanged", args: []string{"--json", "source", "add", "fx", "--path", cat}},
		{name: "source-add-archive", args: []string{"source", "add", "--json", "next", "--archive", url, "--sha256", sum}},
		{name: "source-list", args: []string{"source", "list", "--json"}},
		{name: "source-show", args: []string{"source", "show", "fx", "--json"}},
		{name: "source-sync", args: []string{"source", "sync", "--json"}},
		{name: "source-remove", args: []string{"source", "remove", "next", "--json"}},
		{name: "source-show-missing", args: []string{"source", "show", "next", "--json"}, wantExit: 66},
	}
	digests := map[string]string{sum: "<NEXT_SHA256>"}
	for _, st := range steps {
		out := sourceRunCLI(t, d, in, st.args...)
		if out.Code != st.wantExit {
			t.Errorf("%s: exit = %d, want %d; stdout:\n%s\nstderr:\n%s", st.name, out.Code, st.wantExit, out.Stdout, out.Stderr)
		}
		if st.name == "source-add-sync" {
			digests[sourceResolvedHex(t, paths.Layout{Root: root}, "fx")] = "<FX_TREE>"
		}
		golden(t, st.name, sourceNormDigests(normRoot(out.Stdout, root), digests))
	}
}

// sourceResolvedHex — hex ревизии источника name из sources.lock.
func sourceResolvedHex(t *testing.T, l paths.Layout, name string) string {
	t.Helper()
	lock, err := source.ReadLock(l.SourcesLock())
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range lock {
		if e.Name == name {
			return strings.TrimPrefix(e.Resolved, "sha256:")
		}
	}
	t.Fatalf("%s нет в sources.lock", name)
	return ""
}

// sourceNormDigests заменяет ревизии источников (полный hex и rev12 токена
// §12.4) на имена: они зависят от всего дерева фикстур и версии gzip, а
// golden закрепляет форму, а не содержимое testdata.
func sourceNormDigests(out []byte, digests map[string]string) []byte {
	s := string(out)
	for hex, name := range digests {
		s = strings.ReplaceAll(s, hex, name)
	}
	for hex, name := range digests {
		s = strings.ReplaceAll(s, "#"+hex[:12], "#"+name)
	}
	return []byte(s)
}

func TestSourceAdd(t *testing.T) {
	t.Parallel()
	d := sourceTestDeps()
	const zeros = "0000000000000000000000000000000000000000000000000000000000000000"

	t.Run("sync пишет sources.lock и кеш", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		l := paths.Layout{Root: root}
		cat := sourceCopyFixture(t, root, "catalog", "catalog")
		out := sourceRunCLI(t, d, cliIn{Root: root}, "source", "add", "fx", "--path", cat, "--sync")
		if out.Code != 0 {
			t.Fatalf("add --sync: %+v", out)
		}
		lock, err := source.ReadLock(l.SourcesLock())
		if err != nil || len(lock) != 1 || lock[0].Name != "fx" || !strings.HasPrefix(lock[0].Resolved, "sha256:") {
			t.Errorf("sources.lock: %+v, %v", lock, err)
		}
		if _, err := os.Stat(filepath.Join(l.SourceCache("fx"), "cream-catalog.yaml")); err != nil {
			t.Errorf("кеш: %v", err)
		}
		if !strings.Contains(out.Stdout, "fx") {
			t.Errorf("текст: %q", out.Stdout)
		}
	})

	t.Run("идемпотентность и --replace", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		l := paths.Layout{Root: root}
		cat := sourceCopyFixture(t, root, "catalog", "catalog")
		other := sourceCopyFixture(t, root, "other", "catalog-next")
		if out := sourceRunCLI(t, d, cliIn{Root: root}, "source", "add", "fx", "--path", cat); out.Code != 0 {
			t.Fatalf("add: %+v", out)
		}
		before, err := os.ReadFile(l.Sources())
		if err != nil {
			t.Fatal(err)
		}
		out := sourceRunCLI(t, d, cliIn{Root: root}, "source", "add", "fx", "--path", cat, "--json")
		if out.Code != 0 || !strings.Contains(out.Stdout, `"changed": false`) {
			t.Errorf("повтор: %+v", out)
		}
		after, _ := os.ReadFile(l.Sources())
		if !bytes.Equal(before, after) {
			t.Errorf("повтор add изменил sources.yaml")
		}
		out = sourceRunCLI(t, d, cliIn{Root: root}, "source", "add", "fx", "--path", other, "--json")
		if out.Code != 65 || sourceErrCode(t, out) != "source.conflict" {
			t.Errorf("другие поля: %+v", out)
		}
		out = sourceRunCLI(t, d, cliIn{Root: root}, "source", "add", "fx", "--path", other, "--replace", "--json")
		if out.Code != 0 || !strings.Contains(out.Stdout, `"changed": true`) {
			t.Errorf("--replace: %+v", out)
		}
		f, err := source.LoadFile(l.Sources(), false)
		if err != nil || len(f.Sources) != 1 || f.Sources[0].Path != other {
			t.Errorf("после --replace: %+v, %v", f, err)
		}
		// Кеш без sync не появился (§9.1: add не синхронизирует).
		if _, err := os.Stat(l.SourceCache("fx")); !os.IsNotExist(err) {
			t.Errorf("add без --sync создал кеш: %v", err)
		}
	})

	t.Run("--first ставит источник первым", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		l := paths.Layout{Root: root}
		cat := sourceCopyFixture(t, root, "catalog", "catalog")
		other := sourceCopyFixture(t, root, "other", "catalog-next")
		steps := []struct {
			name        string
			args        []string
			wantChanged bool
			wantPos     int
			wantNames   string
		}{
			{"core без --first", []string{"add", "core", "--path", cat}, true, 1, "core"},
			{"stvor без --first — в конец", []string{"add", "stvor", "--path", cat}, true, 2, "core,stvor"},
			{"те же поля с --first — наверх", []string{"add", "stvor", "--path", cat, "--first"}, true, 1, "stvor,core"},
			{"повтор с --first у первого — без изменений", []string{"add", "stvor", "--path", cat, "--first"}, false, 1,
				"stvor,core"},
			{"--replace без --first держит место", []string{"add", "core", "--path", other, "--replace"}, true, 2,
				"stvor,core"},
			{"--replace --first переносит наверх", []string{"add", "core", "--path", cat, "--replace", "--first"}, true, 1,
				"core,stvor"},
			{"новый с --first", []string{"add", "edge", "--path", other, "--first"}, true, 1, "edge,core,stvor"},
		}
		for _, st := range steps {
			out := sourceRunCLI(t, d, cliIn{Root: root}, append([]string{"source", "--json"}, st.args...)...)
			if out.Code != 0 {
				t.Fatalf("%s: %+v", st.name, out)
			}
			var res struct {
				Changed  bool `json:"changed"`
				Position int  `json:"position"`
			}
			if err := json.Unmarshal(sourceParse(t, out).Result, &res); err != nil {
				t.Fatal(err)
			}
			if res.Changed != st.wantChanged || res.Position != st.wantPos {
				t.Errorf("%s: changed=%v position=%d, ждали %v %d", st.name, res.Changed, res.Position,
					st.wantChanged, st.wantPos)
			}
			if got := strings.Join(sourceNames(t, l), ","); got != st.wantNames {
				t.Errorf("%s: порядок %s, ждали %s", st.name, got, st.wantNames)
			}
		}
		f, err := source.LoadFile(l.Sources(), false)
		if err != nil {
			t.Fatal(err)
		}
		if s, _ := f.Get("core"); s.Path != cat {
			t.Errorf("--replace --first не заменил поля: %+v", s)
		}
	})

	t.Run("archive: sha256 не совпал — записи нет", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		l := paths.Layout{Root: root}
		url, sum := sourcePackFixture(t, root, "cat", cliTestdataDir(t, "catalog-next"))
		out := sourceRunCLI(t, d, cliIn{Root: root}, "source", "add", "ar", "--archive", url, "--sha256", zeros,
			"--sync", "--json")
		if out.Code != 69 || sourceErrCode(t, out) != "source.sha256_mismatch" {
			t.Errorf("неверный sha256: %+v", out)
		}
		if names := sourceNames(t, l); len(names) != 0 {
			t.Errorf("запись сохранена при сбое sync: %v", names)
		}
		if _, err := os.Stat(l.SourceCache("ar")); !os.IsNotExist(err) {
			t.Errorf("кеш при сбое: %v", err)
		}
		out = sourceRunCLI(t, d, cliIn{Root: root}, "source", "add", "ar", "--archive", url, "--sha256",
			strings.ToUpper(sum), "--sync", "--json")
		if out.Code != 0 || !strings.Contains(out.Stdout, `"resolved": "sha256:`+sum+`"`) {
			t.Errorf("верный sha256: %+v", out)
		}
	})

	t.Run("отказы вызова", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		cat := cliTestdataDir(t, "catalog")
		tests := []struct {
			name     string
			args     []string
			wantExit int
			wantCode string
		}{
			{"голый путь в --archive", []string{"add", "a", "--archive", cat + ".tar.gz", "--sha256", zeros}, 64, "usage.source"},
			{"--git", []string{"add", "g", "--git", "https://example.org/x.git"}, 64, "usage.reserved"},
			{"без типа", []string{"add", "a"}, 64, "usage.args"},
			{"два типа", []string{"add", "a", "--path", cat, "--archive", "file:///x.tar.gz", "--sha256", zeros}, 64, "usage.args"},
			{"--sha256 без --archive", []string{"add", "a", "--path", cat, "--sha256", zeros}, 64, "usage.args"},
			{"относительный --path", []string{"add", "a", "--path", "testdata/catalog"}, 64, "usage.source"},
			{"без имени", []string{"add", "--path", cat}, 64, "usage.args"},
			{"без подкоманды", nil, 64, "usage.args"},
			{"неизвестная подкоманда", []string{"frob"}, 64, "usage.args"},
			{"pin", []string{"pin", "a"}, 64, "usage.reserved"},
			{"remove без имени", []string{"remove"}, 64, "usage.args"},
			{"remove отсутствующего", []string{"remove", "nope"}, 66, "not_found.source"},
			{"sync отсутствующего", []string{"sync", "nope"}, 66, "not_found.source"},
			{"--replace у list", []string{"list", "--replace"}, 64, "usage.flag"},
			{"--first у sync", []string{"sync", "--first"}, 64, "usage.flag"},
		}
		for _, tc := range tests {
			args := append([]string{"source", "--json"}, tc.args...)
			out := sourceRunCLI(t, d, cliIn{Root: root}, args...)
			if out.Code != tc.wantExit || sourceErrCode(t, out) != tc.wantCode {
				t.Errorf("%s: exit %d, code %q; want %d %q\n%s", tc.name, out.Code, sourceErrCode(t, out),
					tc.wantExit, tc.wantCode, out.Stdout)
			}
		}
		if names := sourceNames(t, paths.Layout{Root: root}); len(names) != 0 {
			t.Errorf("отказы оставили записи: %v", names)
		}
	})
}

func TestSourceRemoveForgets(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	d := sourceTestDeps()
	l := paths.Layout{Root: root}
	cat := sourceCopyFixture(t, root, "catalog", "catalog")
	for _, args := range [][]string{
		{"source", "add", "fx", "--path", cat, "--sync"},
		{"source", "add", "fy", "--path", cat, "--sync"},
		{"source", "remove", "fx"},
	} {
		if out := sourceRunCLI(t, d, cliIn{Root: root}, args...); out.Code != 0 {
			t.Fatalf("%v: %+v", args, out)
		}
	}
	if names := sourceNames(t, l); len(names) != 1 || names[0] != "fy" {
		t.Errorf("sources.yaml: %v", names)
	}
	if _, err := os.Stat(l.SourceCache("fx")); !os.IsNotExist(err) {
		t.Errorf("кеш fx остался: %v", err)
	}
	lock, err := source.ReadLock(l.SourcesLock())
	if err != nil || len(lock) != 1 || lock[0].Name != "fy" {
		t.Errorf("sources.lock: %+v, %v", lock, err)
	}
}

// Синхронизация каталога, где расширению нужен cream новее, — успех с
// catalog.cream_newer (Р22); поставить его из кеша нельзя — 68.
func TestSourceSyncCreamNewer(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	d := sourceTestDeps()
	cat := sourceCopyFixture(t, root, "newer", "invalid", "too-new-cream")
	out := sourceRunCLI(t, d, cliIn{Root: root}, "source", "add", "nw", "--path", cat, "--sync", "--json")
	if out.Code != 0 {
		t.Fatalf("add --sync: %+v", out)
	}
	env := sourceParse(t, out)
	found := false
	for _, w := range env.Warnings {
		if w.Code == "catalog.cream_newer" && w.Details["ext"] == "too-new-cream" {
			found = true
		}
	}
	if !found {
		t.Errorf("нет catalog.cream_newer: %s", out.Stdout)
	}
	if out := sourceRunCLI(t, d, cliIn{Root: root}, "source", "sync", "--json"); out.Code != 0 {
		t.Errorf("sync: %+v", out)
	}
	out = sourceRunCLI(t, d, cliIn{Root: root}, "resolve", "--json", "--phase", "build", "--family", "deb",
		"too-new-cream")
	if out.Code != 68 || sourceErrCode(t, out) != "platform.cream_version" {
		t.Errorf("resolve: %+v", out)
	}
}

// Синхронизация продолжается после сбоя одного источника; код — первого сбоя.
func TestSourceSyncPartialFailure(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	d := sourceTestDeps()
	l := paths.Layout{Root: root}
	cat := sourceCopyFixture(t, root, "catalog", "catalog")
	gone := sourceCopyFixture(t, root, "gone", "catalog-next")
	for _, args := range [][]string{
		{"source", "add", "a", "--path", gone},
		{"source", "add", "b", "--path", cat},
	} {
		if out := sourceRunCLI(t, d, cliIn{Root: root}, args...); out.Code != 0 {
			t.Fatalf("%v: %+v", args, out)
		}
	}
	if err := os.RemoveAll(gone); err != nil {
		t.Fatal(err)
	}
	out := sourceRunCLI(t, d, cliIn{Root: root}, "source", "sync", "--json")
	if out.Code != 69 || sourceErrCode(t, out) != "source.path" {
		t.Errorf("sync: %+v", out)
	}
	if _, err := os.Stat(l.SourceCache("b")); err != nil {
		t.Errorf("b не синхронизирован после сбоя a: %v", err)
	}
}

// На настоящем корне изменение источников машины требует root (77).
func TestSourceNeedsRoot(t *testing.T) {
	t.Parallel()
	d := sourceTestDeps()
	for _, args := range [][]string{
		{"source", "add", "x", "--path", "/nonexistent"},
		{"source", "remove", "x"},
		{"source", "sync"},
	} {
		out := sourceRunCLI(t, d, cliIn{Euid: 1000}, append(args, "--json")...)
		if out.Code != 77 || sourceErrCode(t, out) != "perm.root" {
			t.Errorf("%v: %+v", args, out)
		}
	}
}

// Свои sources.yaml и кеш (--sources, --cache, как у bisquite) — без root и
// без lock/global машины.
func TestSourcePrivateNoRoot(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	d := sourceTestDeps()
	cat := filepath.Join(dir, "catalog")
	if err := fsx.CopyTree(cliTestdataDir(t, "catalog"), cat); err != nil {
		t.Fatal(err)
	}
	sources := filepath.Join(dir, "sources.yaml")
	cache := filepath.Join(dir, "cache")
	out := sourceRunCLI(t, d, cliIn{Euid: 1000}, "--sources", sources, "--cache", cache,
		"source", "add", "fx", "--path", cat, "--sync", "--json")
	if out.Code != 0 {
		t.Fatalf("add --sync: %+v", out)
	}
	if _, err := os.Stat(filepath.Join(cache, "sources.lock")); err != nil {
		t.Errorf("sources.lock в --cache (Р12): %v", err)
	}
}

// Р24: свои источники сериализуются flock на <кеш>/.lock: sync ждёт
// занятую блокировку (75 по --lock-timeout), два sync сразу — оба успешны.
func TestSourcePrivateCacheLock(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	d := sourceTestDeps()
	cat := filepath.Join(dir, "catalog")
	if err := fsx.CopyTree(cliTestdataDir(t, "catalog"), cat); err != nil {
		t.Fatal(err)
	}
	sources := filepath.Join(dir, "sources.yaml")
	cache := filepath.Join(dir, "cache")
	flags := []string{"--sources", sources, "--cache", cache}
	in := cliIn{Euid: 1000}
	if out := sourceRunCLI(t, d, in, append(flags, "source", "add", "fx", "--path", cat)...); out.Code != 0 {
		t.Fatalf("add: %+v", out)
	}
	release, err := source.LockCache(context.Background(), paths.Layout{SourcesFile: sources, CacheDir: cache}, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	out := sourceRunCLI(t, d, in, append(flags, "--lock-timeout", "100ms", "source", "sync", "--json")...)
	release()
	if out.Code != 75 || sourceErrCode(t, out) != "lock.timeout" {
		t.Fatalf("sync при занятом кеше: %+v", out)
	}
	codes := make(chan cliOut, 2)
	for range 2 {
		go func() { codes <- sourceRunCLI(t, d, in, append(flags, "source", "sync", "--json")...) }()
	}
	for range 2 {
		if out := <-codes; out.Code != 0 {
			t.Errorf("параллельный sync: %+v", out)
		}
	}
}

// sources.yaml после `source add … --first` — схема cream 1.5: меняется только
// порядок записей, и файл побайтно совпадает с фикстурой
// testdata/contract/sources-1.5, которую make contract-old читает настоящим
// cream 1.5.0 (откат cream агентом не запирает источники, Р12).
func TestSourceAddFirstContract(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	l := paths.Layout{Root: root}
	const sum = "9f2c000000000000000000000000000000000000000000000000000000000001"
	steps := [][]string{
		{"source", "add", "core", "--path", "/usr/share/cream-catalogs/core-5.30.1"},
		{"source", "add", "stvor", "--first", "--archive",
			"https://portal.example/dist/cream-extensions/v5.33.0/cream-extensions-5.33.0.tar.gz", "--sha256", sum},
	}
	for _, args := range steps {
		if out := sourceRunCLI(t, sourceTestDeps(), cliIn{Root: root}, args...); out.Code != 0 {
			t.Fatalf("%v: %+v", args, out)
		}
	}
	got, err := os.ReadFile(l.Sources())
	if err != nil {
		t.Fatal(err)
	}
	want, err := os.ReadFile(filepath.Join("..", "..", "testdata", "contract", "sources-1.5", "sources.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("sources.yaml:\n%s\nфикстура:\n%s", got, want)
	}
}

// sourceTestKey — значение ключа в тестах: ни один вывод cream его не содержит.
const sourceTestKey = "hunter2-dist"

// sourceNoKey проверяет, что значения ключа нет ни в stdout, ни в stderr.
func sourceNoKey(t *testing.T, what string, out cliOut) {
	t.Helper()
	if strings.Contains(out.Stdout, sourceTestKey) || strings.Contains(out.Stderr, sourceTestKey) {
		t.Errorf("%s: значение ключа в выводе:\n%s\n%s", what, out.Stdout, out.Stderr)
	}
}

// sourceAuthView — вид ключа и база в result source add/show.
type sourceAuthView struct {
	Source struct {
		Dist string `json:"dist"`
		Auth string `json:"auth"`
	} `json:"source"`
}

func sourceAuthOf(t *testing.T, out cliOut) sourceAuthView {
	t.Helper()
	var v sourceAuthView
	if err := json.Unmarshal(sourceParse(t, out).Result, &v); err != nil {
		t.Fatalf("result: %v\n%s", err, out.Stdout)
	}
	return v
}

// Р12: база и ключ источника — в auth.d/<имя>.yaml (0600), не в
// sources.yaml: после `--first --dist --auth-file` и после `--auth-stdin`
// sources.yaml побайтно равен фикстуре, которую читает cream 1.5.0
// (make contract-old). Р4: show/list — только вид ключа; --replace без
// флагов ключа сохраняет его; другой ключ без --replace — конфликт;
// source remove удаляет auth.d.
func TestSourceAddAuth(t *testing.T) {
	t.Parallel()
	const (
		sum  = "9f2c000000000000000000000000000000000000000000000000000000000001"
		url  = "https://portal.example/dist/cream-extensions/v5.33.0/cream-extensions-5.33.0.tar.gz"
		dist = "https://portal.example/dist"
	)
	fixture, err := os.ReadFile(filepath.Join("..", "..", "testdata", "contract", "sources-1.5", "sources.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	d := sourceTestDeps()
	core := []string{"source", "add", "core", "--path", "/usr/share/cream-catalogs/core-5.30.1"}
	stvor := []string{"source", "add", "stvor", "--first", "--archive", url, "--sha256", sum}

	for _, tc := range []struct {
		name  string
		flags []string
		stdin string
		want  source.Auth
		kind  string
	}{
		{"auth-file", []string{"--dist", dist + "/", "--auth-file", "/run/secrets/stvor-dist"}, "",
			source.Auth{Dist: dist, AuthFile: "/run/secrets/stvor-dist"}, "file:/run/secrets/stvor-dist"},
		{"auth-stdin", []string{"--dist", dist, "--auth-stdin"}, sourceTestKey + "\n",
			source.Auth{Dist: dist, Token: sourceTestKey}, "stored"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			l := paths.Layout{Root: root}
			if out := sourceRunCLI(t, d, cliIn{Root: root}, core...); out.Code != 0 {
				t.Fatalf("add core: %+v", out)
			}
			args := append(append(append([]string{}, stvor...), tc.flags...), "--json")
			out := sourceRunCLI(t, d, cliIn{Root: root, Stdin: tc.stdin}, args...)
			if out.Code != 0 {
				t.Fatalf("add stvor: %+v", out)
			}
			sourceNoKey(t, "add", out)
			if v := sourceAuthOf(t, out); v.Source.Dist != dist || v.Source.Auth != tc.kind {
				t.Errorf("add: dist %q, auth %q", v.Source.Dist, v.Source.Auth)
			}
			got, err := os.ReadFile(l.Sources())
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(got, fixture) {
				t.Errorf("sources.yaml:\n%s\nфикстура:\n%s", got, fixture)
			}
			p := source.AuthPath(l.Sources(), "stvor")
			if st, err := os.Stat(p); err != nil || st.Mode().Perm() != 0o600 {
				t.Fatalf("auth.d: %v, %v", st, err)
			}
			if a, err := source.LoadAuth(l.Sources(), "stvor", false); err != nil || a != tc.want {
				t.Errorf("auth.d = %+v, %v; ждали %+v", a, err, tc.want)
			}

			out = sourceRunCLI(t, d, cliIn{Root: root}, "source", "show", "stvor", "--json")
			sourceNoKey(t, "show --json", out)
			if v := sourceAuthOf(t, out); out.Code != 0 || v.Source.Dist != dist || v.Source.Auth != tc.kind {
				t.Errorf("show: %+v", out)
			}
			out = sourceRunCLI(t, d, cliIn{Root: root}, "source", "show", "stvor")
			sourceNoKey(t, "show", out)
			if !strings.Contains(out.Stdout, "dist: "+dist+"\n") || !strings.Contains(out.Stdout, "auth: "+tc.kind+"\n") {
				t.Errorf("show текстом:\n%s", out.Stdout)
			}
			for _, args := range [][]string{{"source", "list", "--json"}, {"source", "list"}} {
				out = sourceRunCLI(t, d, cliIn{Root: root}, args...)
				sourceNoKey(t, "list", out)
				if out.Code != 0 {
					t.Errorf("%v: %+v", args, out)
				}
			}

			// Повтор тех же полей и ключа — без изменений.
			out = sourceRunCLI(t, d, cliIn{Root: root, Stdin: tc.stdin}, args...)
			if out.Code != 0 || !strings.Contains(out.Stdout, `"changed": false`) {
				t.Errorf("повтор: %+v", out)
			}
			// Другая база без --replace — конфликт, auth.d прежний.
			out = sourceRunCLI(t, d, cliIn{Root: root}, append(append([]string{}, stvor...),
				"--dist", "https://other.example/dist", "--json")...)
			if out.Code != 65 || sourceErrCode(t, out) != "source.conflict" {
				t.Errorf("другая база: %+v", out)
			}
			// --replace без флагов ключа и базы сохраняет их.
			out = sourceRunCLI(t, d, cliIn{Root: root}, "source", "add", "stvor", "--replace", "--archive",
				url+"?v=2", "--sha256", sum, "--json")
			if out.Code != 0 {
				t.Fatalf("--replace: %+v", out)
			}
			if a, err := source.LoadAuth(l.Sources(), "stvor", false); err != nil || a != tc.want {
				t.Errorf("после --replace auth.d = %+v, %v", a, err)
			}
			// --replace с другим видом ключа заменяет только ключ.
			out = sourceRunCLI(t, d, cliIn{Root: root}, "source", "add", "stvor", "--replace", "--archive",
				url+"?v=2", "--sha256", sum, "--auth-file", "/run/secrets/other", "--json")
			if out.Code != 0 || !strings.Contains(out.Stdout, `"changed": true`) {
				t.Fatalf("--replace --auth-file: %+v", out)
			}
			if a, _ := source.LoadAuth(l.Sources(), "stvor", false); a != (source.Auth{Dist: dist, AuthFile: "/run/secrets/other"}) {
				t.Errorf("после --replace --auth-file auth.d = %+v", a)
			}

			out = sourceRunCLI(t, d, cliIn{Root: root}, "source", "remove", "stvor")
			if out.Code != 0 {
				t.Fatalf("remove: %+v", out)
			}
			if _, err := os.Stat(p); !os.IsNotExist(err) {
				t.Errorf("source remove оставил auth.d: %v", err)
			}
		})
	}

	t.Run("отказы", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		base := []string{"source", "add", "s", "--path", "/srv/catalog"}
		for _, tc := range []struct {
			name  string
			args  []string
			stdin string
			exit  int
			code  string
		}{
			{"auth-file relative", []string{"--auth-file", "key"}, "", 64, "usage.source"},
			{"auth-file and auth-stdin", []string{"--auth-file", "/k", "--auth-stdin"}, sourceTestKey, 64, "usage.args"},
			{"dist http", []string{"--dist", "http://portal.example/dist"}, "", 64, "usage.source"},
			{"dist credentials", []string{"--dist", "https://u:" + sourceTestKey + "@portal.example/dist"}, "", 64,
				"usage.source"},
			{"auth-stdin empty", []string{"--auth-stdin"}, "", 65, "source.auth_invalid"},
			{"auth-stdin two lines", []string{"--auth-stdin"}, sourceTestKey + "\n" + sourceTestKey + "\n", 65,
				"source.auth_invalid"},
		} {
			args := append(append(append([]string{}, base...), tc.args...), "--json")
			out := sourceRunCLI(t, d, cliIn{Root: root, Stdin: tc.stdin}, args...)
			if out.Code != tc.exit || sourceErrCode(t, out) != tc.code {
				t.Errorf("%s: %+v", tc.name, out)
			}
			sourceNoKey(t, tc.name, out)
		}
		for _, args := range [][]string{{"sync", "--dist", "https://h/d"}, {"show", "s", "--auth-file", "/k"},
			{"list", "--auth-stdin"}} {
			out := sourceRunCLI(t, d, cliIn{Root: root}, append(append([]string{"source"}, args...), "--json")...)
			if out.Code != 64 || sourceErrCode(t, out) != "usage.flag" {
				t.Errorf("%v: %+v", args, out)
			}
		}
		if _, err := os.Stat(paths.Layout{Root: root}.Sources()); !os.IsNotExist(err) {
			t.Errorf("отказ записал sources.yaml: %v", err)
		}
	})
}

// Р5, Р13, Р4: ключ уходит заголовком на https-хост архива и читается из
// файла при каждой синхронизации; нет файла — 69 source.auth_missing с
// путём; file://- и path-источник с отсутствующим файлом ключа работают;
// права auth.d шире 0600 — 77 perm.auth.
func TestSourceSyncAuth(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	l := paths.Layout{Root: root}
	cat := sourceCopyFixture(t, root, "catalog", "catalog")
	var buf bytes.Buffer
	if err := source.Pack(cat, &buf, time.Unix(0, 0)); err != nil {
		t.Fatal(err)
	}
	archive := buf.Bytes()
	sum := sha256.Sum256(archive)
	auths := make(chan string, 8)
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auths <- r.Header.Get("Authorization")
		_, _ = w.Write(archive)
	}))
	t.Cleanup(srv.Close)
	d := sourceTestDeps()
	d.fetch = source.NewHTTPFetcher(srv.Client())
	key := filepath.Join(root, "key")
	if err := os.WriteFile(key, []byte(sourceTestKey+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	out := sourceRunCLI(t, d, cliIn{Root: root}, "source", "add", "stvor", "--archive", srv.URL+"/c.tar.gz",
		"--sha256", hex.EncodeToString(sum[:]), "--auth-file", key, "--sync", "--json")
	if out.Code != 0 {
		t.Fatalf("add --sync: %+v", out)
	}
	sourceNoKey(t, "add --sync", out)
	if got := <-auths; got != "Bearer "+sourceTestKey {
		t.Errorf("заголовок %q", got)
	}
	if err := os.WriteFile(key, []byte(sourceTestKey+"-next"), 0o600); err != nil {
		t.Fatal(err)
	}
	if out := sourceRunCLI(t, d, cliIn{Root: root}, "source", "sync", "stvor", "--json"); out.Code != 0 {
		t.Fatalf("sync: %+v", out)
	}
	if got := <-auths; got != "Bearer "+sourceTestKey+"-next" {
		t.Errorf("новый ключ не прочитан: %q", got)
	}
	if err := os.Remove(key); err != nil {
		t.Fatal(err)
	}
	out = sourceRunCLI(t, d, cliIn{Root: root}, "source", "sync", "stvor", "--json")
	if out.Code != 69 || sourceErrCode(t, out) != "source.auth_missing" || !strings.Contains(out.Stdout, key) {
		t.Errorf("sync без файла ключа: %+v", out)
	}
	select {
	case got := <-auths:
		t.Errorf("запрос без ключа ушёл: %q", got)
	default:
	}
	if err := os.Chmod(source.AuthPath(l.Sources(), "stvor"), 0o644); err != nil {
		t.Fatal(err)
	}
	out = sourceRunCLI(t, d, cliIn{Root: root}, "source", "sync", "stvor", "--json")
	if out.Code != 77 || sourceErrCode(t, out) != "perm.auth" {
		t.Errorf("auth.d 0644: %+v", out)
	}

	// Р13: file:// и path — ключ не читается, файла нет — не ошибка.
	url, fsum := sourcePackFixture(t, root, "local", cat)
	none := filepath.Join(root, "none")
	for _, args := range [][]string{
		{"source", "add", "local", "--archive", url, "--sha256", fsum, "--auth-file", none, "--sync", "--json"},
		{"source", "add", "dev", "--path", cat, "--auth-file", none, "--sync", "--json"},
		{"source", "sync", "local", "dev", "--json"},
	} {
		if out := sourceRunCLI(t, d, cliIn{Root: root}, args...); out.Code != 0 {
			t.Errorf("%v: %+v", args, out)
		}
	}
}
