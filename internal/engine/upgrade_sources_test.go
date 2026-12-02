package engine

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/iamletenkov/cream/internal/cerr"
	"github.com/iamletenkov/cream/internal/state"
)

// srcCat — источник теста обновления: имя и расширения его каталога.
type srcCat struct {
	name string
	exts []planExt
}

// rebuilt — та же версия, другое дерево (другой отпечаток).
const rebuilt = "# пересборка без подъёма версии\n"

// sourcesInstall ставит refs из источников first (sources.yaml в их порядке),
// затем переписывает sources.yaml списком then (в порядке приоритета),
// синхронизируя каждый. order.log установки стирается.
func sourcesInstall(t *testing.T, first []srcCat, refs []InstallRequest, then ...srcCat) *testEngine {
	t.Helper()
	list := make([]installSrc, 0, len(first))
	for _, s := range first {
		list = append(list, installSrc{s.name, planCatalog(t, s.exts...)})
	}
	te := installEngine(t, list...)
	for _, r := range refs {
		if _, err := te.Install(context.Background(), r); err != nil {
			t.Fatalf("install %v: %v (stderr %s)", r.Refs, err, te.Err.String())
		}
	}
	list = list[:0]
	for _, s := range then {
		list = append(list, installSrc{s.name, planCatalog(t, s.exts...)})
	}
	installSync(t, te, list...)
	if err := os.Remove(filepath.Join(te.Root, "order.log")); err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return te
}

// sourcesSetup ставит installed из источника core (без привязки) и
// переписывает sources.yaml списком srcs.
func sourcesSetup(t *testing.T, installed []planExt, srcs ...srcCat) *testEngine {
	t.Helper()
	refs := make([]InstallRequest, 0, len(installed))
	for _, x := range installed {
		refs = append(refs, InstallRequest{Refs: []string{x.name}})
	}
	return sourcesInstall(t, []srcCat{{"core", installed}}, refs, srcs...)
}

// planExtDir — дерево расширения x в отдельном каталоге.
func planExtDir(t *testing.T, x planExt) string {
	t.Helper()
	return filepath.Join(planCatalog(t, x), "extensions", x.name)
}

func selkies(v, extra string) planExt { return planExt{name: "selkies", version: v, extra: extra} }

// Р3 (2026-12-02, вариант C): порядок sources.yaml — приоритет. Расширение без
// привязки берётся из первого источника, где оно есть; не новее поставленной —
// «без изменений», дальше не ищем; нет — следующий источник.
func TestUpgradeSourcePriority(t *testing.T) {
	t.Parallel()
	other := planExt{name: "other", version: "1.0.0"}
	tests := []struct {
		name       string
		srcs       []srcCat
		all        bool
		wantAction string
		wantStatus string
		wantTo     string
		wantSource string // источник в плане и в реестре после обновления
		wantHooks  []string
	}{
		{name: "Nano: stvor первым — selkies из stvor", all: true,
			srcs:       []srcCat{{"stvor", []planExt{selkies("7.1.1", "")}}, {"core", []planExt{selkies("7.0.2", "")}}},
			wantAction: ActionUpgrade, wantStatus: StatusUpgraded, wantTo: "7.1.1", wantSource: "stvor",
			wantHooks: []string{"selkies@7.1.1"}},
		{name: "Nano поимённо",
			srcs:       []srcCat{{"stvor", []planExt{selkies("7.1.1", "")}}, {"core", []planExt{selkies("7.0.2", "")}}},
			wantAction: ActionUpgrade, wantStatus: StatusUpgraded, wantTo: "7.1.1", wantSource: "stvor",
			wantHooks: []string{"selkies@7.1.1"}},
		{name: "core первым — без изменений, хоть в stvor новее", all: true,
			srcs:       []srcCat{{"core", []planExt{selkies("7.0.2", "")}}, {"stvor", []planExt{selkies("7.1.1", "")}}},
			wantAction: ActionUpToDate, wantStatus: StatusUnchanged, wantTo: "7.0.2", wantSource: "core"},
		{name: "нет в первом — следующий",
			srcs:       []srcCat{{"stvor", []planExt{other}}, {"core", []planExt{selkies("7.2.0", "")}}},
			wantAction: ActionUpgrade, wantStatus: StatusUpgraded, wantTo: "7.2.0", wantSource: "core",
			wantHooks: []string{"selkies@7.2.0"}},
		{name: "старее в первом — без изменений, без отката и без поиска дальше", all: true,
			srcs:       []srcCat{{"stvor", []planExt{selkies("7.0.0", "")}}, {"core", []planExt{selkies("7.2.0", "")}}},
			wantAction: ActionUpToDate, wantStatus: StatusUnchanged, wantTo: "7.0.2", wantSource: "core"},
		{name: "та же версия в первом, другое дерево — без переустановки", all: true,
			srcs:       []srcCat{{"stvor", []planExt{selkies("7.0.2", rebuilt)}}, {"core", []planExt{selkies("7.0.2", "")}}},
			wantAction: ActionUpToDate, wantStatus: StatusUnchanged, wantTo: "7.0.2", wantSource: "core"},
		{name: "та же версия и дерево в первом — без изменений, источник прежний", all: true,
			srcs:       []srcCat{{"stvor", []planExt{selkies("7.0.2", "")}}, {"core", []planExt{selkies("7.0.2", "")}}},
			wantAction: ActionUpToDate, wantStatus: StatusUnchanged, wantTo: "7.0.2", wantSource: "core"},
		{name: "источника установки больше нет — из первого, где есть",
			srcs:       []srcCat{{"stvor", []planExt{selkies("7.1.1", "")}}},
			wantAction: ActionUpgrade, wantStatus: StatusUpgraded, wantTo: "7.1.1", wantSource: "stvor",
			wantHooks: []string{"selkies@7.1.1"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			te := sourcesSetup(t, []planExt{selkies("7.0.2", "")}, tc.srcs...)
			r := UpgradeRequest{All: tc.all}
			if !tc.all {
				r.Names = []string{"selkies"}
			}
			rep, err := te.Upgrade(context.Background(), r)
			if err != nil {
				t.Fatalf("upgrade: %v (stderr %s)", err, te.Err.String())
			}
			if err := rep.Err(); err != nil {
				t.Fatalf("исход: %v", err)
			}
			it := wantItem(t, rep, "selkies", tc.wantAction, "", tc.wantStatus)
			if it.From != "7.0.2" || it.To != tc.wantTo || it.Source != tc.wantSource || it.FromSource != "core" {
				t.Errorf("пункт плана: %+v", it)
			}
			rec := installRecord(t, te, "selkies")
			if rec.Version != tc.wantTo || rec.Source.Name != tc.wantSource || rec.Source.Pinned {
				t.Errorf("реестр: версия %s источник %s привязка %v", rec.Version, rec.Source.Name, rec.Source.Pinned)
			}
			if got := planOrder(t, te); !slices.Equal(got, tc.wantHooks) {
				t.Errorf("хуки: %v, ждали %v", got, tc.wantHooks)
			}
			if slices.Contains(warningCodes(te), "source.shadowed") {
				t.Errorf("upgrade не предупреждает о затенении: %v", te.Warn.List())
			}
		})
	}
}

// Правило version.same_digest — только для источника установки: та же
// версия в нём с другим деревом — пересборка без подъёма версии, отказ.
func TestUpgradeSourcePrioritySameDigestRule(t *testing.T) {
	t.Parallel()
	te := sourcesSetup(t, []planExt{selkies("7.0.2", "")},
		srcCat{"core", []planExt{selkies("7.0.2", rebuilt)}},
		srcCat{"stvor", []planExt{selkies("7.0.2", "")}})
	rep := upgradeAll(t, te, UpgradeRequest{})
	it := wantItem(t, rep, "selkies", ActionBlocked, ReasonVersion, StatusBlocked)
	if it.Error == nil || it.Error.Code != "version.same_digest" || it.Source != "core" {
		t.Errorf("пункт: %+v (error %+v)", it, it.Error)
	}
}

func TestUpgradeSourcePriorityHeld(t *testing.T) {
	t.Parallel()
	te := sourcesSetup(t, []planExt{selkies("7.0.2", "")},
		srcCat{"stvor", []planExt{selkies("7.1.1", "")}},
		srcCat{"core", []planExt{selkies("7.0.2", "")}})
	if _, err := te.Hold(context.Background(), []string{"selkies"}, true); err != nil {
		t.Fatal(err)
	}
	rep := upgradeAll(t, te, UpgradeRequest{})
	wantItem(t, rep, "selkies", ActionHeld, ReasonHeld, StatusHeld)
	_, err := upgradeRun(te, []string{"selkies"}, false)
	wantCode(t, err, cerr.ExitNotApplicable, "hold.held")
	if rec := installRecord(t, te, "selkies"); rec.Version != "7.0.2" || rec.Source.Name != "core" {
		t.Errorf("закреплённое изменилось: %+v", rec)
	}
	if got := planOrder(t, te); got != nil {
		t.Errorf("хуки закреплённого: %v", got)
	}
}

// Р2: поставленное как источник/имя или с --source привязано к источнику.
func TestInstallPinned(t *testing.T) {
	t.Parallel()
	tp := planExt{name: "teleport", version: "1.0.0"}
	srcs := []srcCat{{"core", []planExt{tp}}, {"stvor", []planExt{tp}}}
	tests := []struct {
		name       string
		req        InstallRequest
		wantSource string
		wantPinned bool
	}{
		{name: "источник/имя", req: InstallRequest{Refs: []string{"stvor/teleport"}}, wantSource: "stvor", wantPinned: true},
		{name: "--source", req: InstallRequest{Refs: []string{"teleport"}, Source: "stvor"}, wantSource: "stvor",
			wantPinned: true},
		{name: "по имени — без привязки", req: InstallRequest{Refs: []string{"teleport"}}, wantSource: "core"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			te := sourcesInstall(t, srcs, []InstallRequest{tc.req}, srcs...)
			rec := installRecord(t, te, "teleport")
			if rec.Source.Name != tc.wantSource || rec.Source.Pinned != tc.wantPinned {
				t.Errorf("источник %s привязка %v, ждали %s %v", rec.Source.Name, rec.Source.Pinned, tc.wantSource,
					tc.wantPinned)
			}
		})
	}
}

// Повтор установки: привязка ставится повтором с источником, а повтор по
// имени из того же источника её не снимает.
func TestInstallPinnedRepeat(t *testing.T) {
	t.Parallel()
	tp := planExt{name: "teleport", version: "1.0.0"}
	srcs := []srcCat{{"stvor", []planExt{tp}}, {"core", []planExt{tp}}}
	te := sourcesInstall(t, srcs, []InstallRequest{{Refs: []string{"teleport"}}}, srcs...)
	if rec := installRecord(t, te, "teleport"); rec.Source.Pinned {
		t.Fatalf("по имени — привязка: %+v", rec.Source)
	}
	res, err := te.Install(context.Background(), InstallRequest{Refs: []string{"stvor/teleport"}})
	if err != nil {
		t.Fatal(err)
	}
	if !res.Source.Pinned {
		t.Errorf("результат без привязки: %+v", res.Source)
	}
	if rec := installRecord(t, te, "teleport"); !rec.Source.Pinned || rec.Source.Name != "stvor" {
		t.Errorf("повтор stvor/teleport не привязал: %+v", rec.Source)
	}
	if got := planOrder(t, te); got != nil {
		t.Errorf("повтор без изменений запустил хуки: %v", got)
	}
	if _, err := te.Install(context.Background(), InstallRequest{Refs: []string{"teleport"}}); err != nil {
		t.Fatal(err)
	}
	if rec := installRecord(t, te, "teleport"); !rec.Source.Pinned {
		t.Errorf("повтор по имени снял привязку: %+v", rec.Source)
	}
}

// Р2: upgrade привязанного — только его источник.
func TestUpgradePinned(t *testing.T) {
	t.Parallel()
	tp := func(v string) planExt { return planExt{name: "teleport", version: v} }
	first := []srcCat{{"core", []planExt{tp("1.0.0")}}, {"stvor", []planExt{tp("1.0.0")}}}
	pinned := []InstallRequest{{Refs: []string{"stvor/teleport"}}}
	tests := []struct {
		name       string
		then       []srcCat
		all        bool
		wantAction string
		wantStatus string
		wantTo     string
		wantWarn   string
	}{
		{name: "core первым и новее — не уходит в core", all: true,
			then:       []srcCat{{"core", []planExt{tp("9.0.0")}}, {"stvor", []planExt{tp("1.0.0")}}},
			wantAction: ActionUpToDate, wantStatus: StatusUnchanged, wantTo: "1.0.0"},
		{name: "новее в своём источнике — из него",
			then:       []srcCat{{"core", []planExt{tp("9.0.0")}}, {"stvor", []planExt{tp("1.1.0")}}},
			wantAction: ActionUpgrade, wantStatus: StatusUpgraded, wantTo: "1.1.0"},
		{name: "источник привязки удалён — без изменений с предупреждением, --all не падает", all: true,
			then:       []srcCat{{"core", []planExt{tp("9.0.0")}}},
			wantAction: ActionUpToDate, wantStatus: StatusUnchanged, wantTo: "1.0.0", wantWarn: "upgrade.source_gone"},
		{name: "источник привязки удалён, поимённо",
			then:       []srcCat{{"core", []planExt{tp("9.0.0")}}},
			wantAction: ActionUpToDate, wantStatus: StatusUnchanged, wantTo: "1.0.0", wantWarn: "upgrade.source_gone"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			te := sourcesInstall(t, first, pinned, tc.then...)
			r := UpgradeRequest{All: tc.all}
			if !tc.all {
				r.Names = []string{"teleport"}
			}
			rep, err := te.Upgrade(context.Background(), r)
			if err != nil {
				t.Fatalf("upgrade: %v (stderr %s)", err, te.Err.String())
			}
			if err := rep.Err(); err != nil {
				t.Fatalf("исход: %v", err)
			}
			it := wantItem(t, rep, "teleport", tc.wantAction, "", tc.wantStatus)
			if it.To != tc.wantTo || it.Source != "stvor" || it.FromSource != "stvor" {
				t.Errorf("пункт плана: %+v", it)
			}
			rec := installRecord(t, te, "teleport")
			if rec.Version != tc.wantTo || rec.Source.Name != "stvor" || !rec.Source.Pinned {
				t.Errorf("реестр: %s %+v", rec.Version, rec.Source)
			}
			if codes := warningCodes(te); tc.wantWarn != "" && !slices.Contains(codes, tc.wantWarn) {
				t.Errorf("нет предупреждения %s: %v", tc.wantWarn, codes)
			}
		})
	}
}

// --source S: кандидат — только источник S; обновлённое привязано к S.
func TestUpgradeSourceFlag(t *testing.T) {
	t.Parallel()
	srcs := []srcCat{{"core", []planExt{selkies("7.0.2", "")}},
		{"stvor", []planExt{selkies("7.1.1", "")}},
		{"edge", []planExt{selkies("7.2.0", "")}},
		{"empty", []planExt{{name: "other", version: "1.0.0"}}}}
	tests := []struct {
		name               string
		source             string
		all                bool
		wantAction, reason string
		wantStatus, wantTo string
		wantCode           string // код пункта плана или ошибки Upgrade
		wantExit           int    // ≠ 0 — ошибка самого Upgrade
	}{
		{name: "stvor, а не первый core и не edge", source: "stvor",
			wantAction: ActionUpgrade, wantStatus: StatusUpgraded, wantTo: "7.1.1"},
		{name: "источник установки — без изменений", source: "core",
			wantAction: ActionUpToDate, wantStatus: StatusUnchanged, wantTo: "7.0.2"},
		{name: "в источнике нет расширения", source: "empty",
			wantAction: ActionBlocked, reason: ReasonSource, wantStatus: StatusBlocked, wantTo: "7.0.2",
			wantCode: "not_found.extension"},
		{name: "источника нет в sources.yaml", source: "nope", wantExit: cerr.ExitNotFound, wantCode: "not_found.source"},
		{name: "--source и --all", source: "stvor", all: true, wantExit: cerr.ExitUsage, wantCode: "usage.args"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			te := sourcesSetup(t, []planExt{selkies("7.0.2", "")}, srcs...)
			r := UpgradeRequest{Source: tc.source, All: tc.all}
			if !tc.all {
				r.Names = []string{"selkies"}
			}
			rep, err := te.Upgrade(context.Background(), r)
			if tc.wantExit != 0 {
				wantCode(t, err, tc.wantExit, tc.wantCode)
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			it := wantItem(t, rep, "selkies", tc.wantAction, tc.reason, tc.wantStatus)
			if it.To != tc.wantTo {
				t.Errorf("to = %s, ждали %s", it.To, tc.wantTo)
			}
			if tc.wantCode != "" && (it.Error == nil || it.Error.Code != tc.wantCode) {
				t.Errorf("ошибка пункта: %+v", it.Error)
			}
			if tc.wantStatus == StatusUpgraded {
				rec := installRecord(t, te, "selkies")
				if rec.Source.Name != tc.source || rec.Version != tc.wantTo || !rec.Source.Pinned {
					t.Errorf("реестр: %s из %+v", rec.Version, rec.Source)
				}
			}
		})
	}
}

// --source уводит привязанное в другой источник и привязывает к нему.
func TestUpgradeSourceFlagMovesPinned(t *testing.T) {
	t.Parallel()
	tp := func(v string) planExt { return planExt{name: "teleport", version: v} }
	te := sourcesInstall(t, []srcCat{{"stvor", []planExt{tp("1.0.0")}}},
		[]InstallRequest{{Refs: []string{"stvor/teleport"}}},
		srcCat{"stvor", []planExt{tp("1.0.0")}}, srcCat{"edge", []planExt{tp("2.0.0")}})
	rep, err := te.Upgrade(context.Background(), UpgradeRequest{Names: []string{"teleport"}, Source: "edge"})
	if err != nil {
		t.Fatal(err)
	}
	wantItem(t, rep, "teleport", ActionUpgrade, "", StatusUpgraded)
	if rec := installRecord(t, te, "teleport"); rec.Source.Name != "edge" || !rec.Source.Pinned || rec.Version != "2.0.0" {
		t.Errorf("реестр: %s %+v", rec.Version, rec.Source)
	}
}

// Поставленное не из источника (--from-dir) обновляется только с --source.
func TestUpgradeSourceFlagFromDir(t *testing.T) {
	t.Parallel()
	te := sourcesSetup(t, []planExt{{name: "other", version: "1.0.0"}},
		srcCat{"stvor", []planExt{selkies("7.1.1", "")}})
	seedInstalled(t, te, planExtDir(t, selkies("7.0.2", "")),
		func(r *state.Record) { r.Source = state.SourceRef{} })
	rep := upgradeAll(t, te, UpgradeRequest{})
	wantItem(t, rep, "selkies", ActionSkipped, ReasonNoSource, StatusSkipped)
	rep, err := te.Upgrade(context.Background(), UpgradeRequest{Names: []string{"selkies"}, Source: "stvor"})
	if err != nil {
		t.Fatal(err)
	}
	if it := wantItem(t, rep, "selkies", ActionUpgrade, "", StatusUpgraded); it.Source != "stvor" || it.FromSource != "" {
		t.Errorf("пункт: %+v", it)
	}
}
