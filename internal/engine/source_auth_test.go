package engine

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/iamletenkov/cream/internal/cerr"
	"github.com/iamletenkov/cream/internal/source"
)

// sourceAuthKey — значение ключа источника в тестах: его нет ни в выводе,
// ни в дереве состояния.
const sourceAuthKey = "hunter2-dist"

const sourceAuthDist = "https://portal.example/dist"

// envCatalog — каталог с расширениями names версии version: хуки install,
// upgrade, remove и configure пишут свои CREAM_SOURCE_* в logDir/<имя>.<хук>
// и печатают ключ в вывод (его маскирует cream).
func envCatalog(t *testing.T, logDir, version string, names ...string) string {
	t.Helper()
	dir := t.TempDir()
	body := "schema: cream/v1\nname: cream-fixtures\nversion: 1.0.0\nroots: [extensions]\n"
	if err := os.WriteFile(filepath.Join(dir, "cream-catalog.yaml"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, n := range names {
		mf := "schema: cream/v1\nname: " + n + "\nversion: " + version + "\nsummary: фикстура " + n +
			"\ncream: \">=1.0.0\"\nplatform: {family: deb, arch: [amd64, arm64]}\n" +
			"hooks:\n  install: {}\n  upgrade: {}\n  remove: {}\n"
		catalogWrite(t, dir, n, "extension.yaml", mf)
		for _, h := range []string{"install", "upgrade", "remove"} {
			script := "#!/bin/sh\nset -eu\nenv | grep '^CREAM_SOURCE_' | sort > '" +
				filepath.Join(logDir, n+"."+h) + "' || true\necho \"key=${CREAM_SOURCE_TOKEN:-}\"\n"
			catalogWrite(t, dir, n, "hooks/"+h, script)
		}
	}
	return dir
}

// envLog — переменные CREAM_SOURCE_* хука hook расширения name (nil — хук
// не запускался).
func envLog(t *testing.T, logDir, name, hook string) []string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(logDir, name+"."+hook))
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	out := strings.Fields(string(data))
	if out == nil {
		out = []string{}
	}
	return out
}

// Р6: хуки install и upgrade расширения из источника с базой и ключом видят
// CREAM_SOURCE_NAME, CREAM_SOURCE_DIST и CREAM_SOURCE_TOKEN; remove — нет;
// расширение из источника без auth.d — нет; ключ в выводе хука замаскирован.
func TestHookSourceEnv(t *testing.T) {
	t.Parallel()
	logDir := t.TempDir()
	keyFile := filepath.Join(t.TempDir(), "key")
	if err := os.WriteFile(keyFile, []byte(sourceAuthKey+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	te := installEngine(t, installSrc{"stvor", envCatalog(t, logDir, "1.0.0", "x", "dist-only", "nokey")},
		installSrc{"core", envCatalog(t, logDir, "1.0.0", "y")})
	if err := source.SaveAuth(te.L.Sources(), "stvor", source.Auth{Dist: sourceAuthDist, AuthFile: keyFile}); err != nil {
		t.Fatal(err)
	}
	full := []string{"CREAM_SOURCE_DIST=" + sourceAuthDist, "CREAM_SOURCE_NAME=stvor",
		"CREAM_SOURCE_TOKEN=" + sourceAuthKey}

	for _, ref := range []string{"stvor/x", "y"} {
		if _, err := te.Install(context.Background(), InstallRequest{Refs: []string{ref}}); err != nil {
			t.Fatalf("install %s: %v (stderr %s)", ref, err, te.Err.String())
		}
	}
	if got := envLog(t, logDir, "x", "install"); !slices.Equal(got, full) {
		t.Errorf("install x: %q, ждали %q", got, full)
	}
	if got := envLog(t, logDir, "y", "install"); got == nil || len(got) != 0 {
		t.Errorf("install y из core: %q", got)
	}

	// upgrade — те же три переменные (auth.d переживает пересинхронизацию).
	installSync(t, te, installSrc{"stvor", envCatalog(t, logDir, "1.1.0", "x", "dist-only", "nokey")},
		installSrc{"core", envCatalog(t, logDir, "1.0.0", "y")})
	if _, err := te.Upgrade(context.Background(), UpgradeRequest{Names: []string{"x"}}); err != nil {
		t.Fatalf("upgrade x: %v (stderr %s)", err, te.Err.String())
	}
	if got := envLog(t, logDir, "x", "upgrade"); !slices.Equal(got, full) {
		t.Errorf("upgrade x: %q, ждали %q", got, full)
	}

	// Только база — без ключа.
	if err := source.SaveAuth(te.L.Sources(), "stvor", source.Auth{Dist: sourceAuthDist}); err != nil {
		t.Fatal(err)
	}
	if _, err := te.Install(context.Background(), InstallRequest{Refs: []string{"stvor/dist-only"}}); err != nil {
		t.Fatalf("install dist-only: %v", err)
	}
	if got, want := envLog(t, logDir, "dist-only", "install"), full[:2]; !slices.Equal(got, want) {
		t.Errorf("install dist-only: %q, ждали %q", got, want)
	}

	// Файла ключа нет — хук идёт без CREAM_SOURCE_TOKEN, предупреждение source.auth_missing.
	if err := source.SaveAuth(te.L.Sources(), "stvor",
		source.Auth{Dist: sourceAuthDist, AuthFile: keyFile + ".none"}); err != nil {
		t.Fatal(err)
	}
	if _, err := te.Install(context.Background(), InstallRequest{Refs: []string{"stvor/nokey"}}); err != nil {
		t.Fatalf("install nokey: %v", err)
	}
	if got, want := envLog(t, logDir, "nokey", "install"), full[:2]; !slices.Equal(got, want) {
		t.Errorf("install nokey: %q, ждали %q", got, want)
	}
	if !slices.ContainsFunc(te.Warn.List(), func(w cerr.Warning) bool { return w.Code == "source.auth_missing" }) {
		t.Errorf("нет предупреждения source.auth_missing: %+v", te.Warn.List())
	}

	if _, err := te.Remove(context.Background(), "x", RemoveOptions{}); err != nil {
		t.Fatalf("remove x: %v", err)
	}
	if got := envLog(t, logDir, "x", "remove"); got == nil || len(got) != 0 {
		t.Errorf("remove x: %q", got)
	}

	if strings.Contains(te.Err.String(), sourceAuthKey) || strings.Contains(te.Out.String(), sourceAuthKey) {
		t.Errorf("ключ в выводе cream:\n%s", te.Err.String())
	}
	sourceAuthNoTrace(t, te.Root, sourceAuthKey)
}

// Р5, Р13: ключ без базы раздачи хуку не нужен — у него нет допустимого
// адресата. Файл ключа не читается (нет предупреждения source.auth_missing),
// CREAM_SOURCE_TOKEN нет, CREAM_SOURCE_NAME есть.
func TestHookSourceKeyWithoutDist(t *testing.T) {
	t.Parallel()
	logDir := t.TempDir()
	keyFile := filepath.Join(t.TempDir(), "key")
	if err := os.WriteFile(keyFile, []byte(sourceAuthKey+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	te := installEngine(t, installSrc{"stvor", envCatalog(t, logDir, "1.0.0", "missing", "present", "stored")})
	only := []string{"CREAM_SOURCE_NAME=stvor"}
	for _, tc := range []struct {
		ext  string
		auth source.Auth
	}{
		{"missing", source.Auth{AuthFile: keyFile + ".none"}},
		{"present", source.Auth{AuthFile: keyFile}},
		{"stored", source.Auth{Token: sourceAuthKey}},
	} {
		if err := source.SaveAuth(te.L.Sources(), "stvor", tc.auth); err != nil {
			t.Fatal(err)
		}
		if _, err := te.Install(context.Background(), InstallRequest{Refs: []string{"stvor/" + tc.ext}}); err != nil {
			t.Fatalf("install %s: %v (stderr %s)", tc.ext, err, te.Err.String())
		}
		if got := envLog(t, logDir, tc.ext, "install"); !slices.Equal(got, only) {
			t.Errorf("install %s: %q, ждали %q", tc.ext, got, only)
		}
	}
	if w := te.Warn.List(); len(w) != 0 {
		t.Errorf("ключ без базы прочитан: предупреждения %+v", w)
	}
	if strings.Contains(te.Err.String(), sourceAuthKey) || strings.Contains(te.Out.String(), sourceAuthKey) {
		t.Errorf("ключ в выводе cream:\n%s", te.Err.String())
	}
}

// Р6: CREAM_SOURCE_* получают только хуки install и upgrade; configure и
// действия расширения из источника с базой и ключом их не видят.
func TestSourceEnvNotInConfigureAndAction(t *testing.T) {
	t.Parallel()
	logDir := t.TempDir()
	dir := t.TempDir()
	body := "schema: cream/v1\nname: cream-fixtures\nversion: 1.0.0\nroots: [extensions]\n"
	if err := os.WriteFile(filepath.Join(dir, "cream-catalog.yaml"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	catalogWrite(t, dir, "act", "extension.yaml", "schema: cream/v1\nname: act\nversion: 1.0.0\n"+
		"summary: фикстура act\ncream: \">=1.0.0\"\nplatform: {family: deb, arch: [amd64, arm64]}\n"+
		"hooks:\n  install: {}\n  configure: {stage: system}\n  remove: {}\n"+
		"actions:\n  env: {summary: \"окружение\", args: free, lock: none}\n")
	logScript := func(name string) string {
		return "#!/bin/sh\nset -eu\nenv | grep '^CREAM_SOURCE_' | sort > '" +
			filepath.Join(logDir, name) + "' || true\n"
	}
	for _, h := range []string{"install", "configure", "remove"} {
		catalogWrite(t, dir, "act", "hooks/"+h, logScript("act."+h))
	}
	catalogWrite(t, dir, "act", "actions/env", logScript("act.action"))
	if err := os.Chmod(filepath.Join(dir, "extensions", "act", "actions", "env"), 0o755); err != nil {
		t.Fatal(err)
	}

	te := installEngine(t, installSrc{"stvor", dir})
	keyFile := filepath.Join(t.TempDir(), "key")
	if err := os.WriteFile(keyFile, []byte(sourceAuthKey+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := source.SaveAuth(te.L.Sources(), "stvor", source.Auth{Dist: sourceAuthDist, AuthFile: keyFile}); err != nil {
		t.Fatal(err)
	}
	if _, err := te.Install(context.Background(), InstallRequest{Refs: []string{"stvor/act"}}); err != nil {
		t.Fatalf("install act: %v (stderr %s)", err, te.Err.String())
	}
	if got := envLog(t, logDir, "act", "install"); len(got) != 3 {
		t.Fatalf("install act: %q — хук install должен видеть CREAM_SOURCE_*", got)
	}
	if err := te.Configure(context.Background(), "act", "", ConfigureOptions{FromUnit: true}); err != nil {
		t.Fatalf("configure act: %v (stderr %s)", err, te.Err.String())
	}
	if _, err := te.RunAction(context.Background(), ActionRequest{Ext: "act", Action: "env"}); err != nil {
		t.Fatalf("run act/env: %v (stderr %s)", err, te.Err.String())
	}
	for _, h := range []string{"configure", "action"} {
		if got := envLog(t, logDir, "act", h); got == nil || len(got) != 0 {
			t.Errorf("%s act: %q, ждали пусто", h, got)
		}
	}
}

// sourceAuthNoTrace — строки s нет ни в одном файле дерева root (кроме auth.d,
// где ключ хранится по --auth-stdin).
func sourceAuthNoTrace(t *testing.T, root, s string) {
	t.Helper()
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return err
		}
		if strings.Contains(p, "/auth.d/") {
			return nil
		}
		data, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		if strings.Contains(string(data), s) {
			t.Errorf("%q в %s", s, p)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// Р7: у источника с базой или ключом origin записи пуст (имя и resolved
// остаются); после source remove в дереве состояния нет ни адреса
// источника, ни базы. Источник без auth.d — origin как раньше.
func TestInstallSourceOriginHidden(t *testing.T) {
	t.Parallel()
	stvorCat := planCatalog(t, planExt{name: "x", version: "1.0.0"})
	coreCat := planCatalog(t, planExt{name: "y", version: "1.0.0"})
	te := installEngine(t, installSrc{"stvor", stvorCat}, installSrc{"core", coreCat})
	if err := source.SaveAuth(te.L.Sources(), "stvor", source.Auth{Dist: sourceAuthDist, Token: sourceAuthKey}); err != nil {
		t.Fatal(err)
	}
	for _, ref := range []string{"stvor/x", "y"} {
		if _, err := te.Install(context.Background(), InstallRequest{Refs: []string{ref}}); err != nil {
			t.Fatalf("install %s: %v (stderr %s)", ref, err, te.Err.String())
		}
	}
	x, ok, err := te.Store.Get("x")
	if err != nil || !ok {
		t.Fatalf("запись x: %v", err)
	}
	if x.Source.Origin != "" || x.Source.Name != "stvor" || !strings.HasPrefix(x.Source.Resolved, "sha256:") {
		t.Errorf("x.source = %+v", x.Source)
	}
	y, _, _ := te.Store.Get("y")
	if y.Source.Origin != coreCat {
		t.Errorf("y.source.origin = %q, ждали %q", y.Source.Origin, coreCat)
	}

	// source remove stvor: запись sources.yaml, кеш, sources.lock, auth.d.
	f, err := source.LoadFile(te.L.Sources(), false)
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Remove("stvor"); err != nil {
		t.Fatal(err)
	}
	if err := f.Save(te.L.Sources()); err != nil {
		t.Fatal(err)
	}
	if err := source.Forget(te.L, "stvor"); err != nil {
		t.Fatal(err)
	}
	if err := source.RemoveAuth(te.L.Sources(), "stvor"); err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{stvorCat, "portal.example", sourceAuthKey} {
		sourceAuthNoTrace(t, te.Root, s)
	}
}
