# Вывод `--json`

С глобальным флагом `--json` любая команда печатает в stdout ровно один
JSON-объект; сообщения cream и вывод хуков уходят в stderr. Эталонные ответы
каждой команды лежат в тестах —
[`internal/cli/testdata/golden/`](../../internal/cli/testdata/golden/)
(`"cream": "dev"` и `<ROOT>`, `<TESTDATA>` в них — подстановки тестового окружения).

## Конверт

```json
{
  "cream": "1.1.4",
  "command": "install",
  "ok": true,
  "result": {},
  "warnings": [{"code": "source.shadowed", "message": "…", "details": {}}],
  "error": null
}
```

| Поле | Значение |
|---|---|
| `cream` | версия cream |
| `command` | команда (`install`, `source`, `run`, …) |
| `phase`, `reason` | только `install`, `upgrade`, `remove` (с 1.2.0): фаза `live`/`build` и почему — `flag` (`--phase`), `env` (`CREAM_PHASE` родителя), `pid1=<имя>` (по PID 1); нет, если фаза не решена |
| `ok` | нет ошибки и код выхода 0 (у `cream run` — `exit_code == 0`) |
| `result` | форма своя у каждой команды; при ошибке — `null` |
| `warnings` | всегда массив; `details` — только если есть |
| `error` | `null` или `{"code", "message", "details"}` — [коды](exit-codes.md) |

**Совместимость.** В пределах `cream/v1` поля только добавляются; удаление или
смена типа — только с новой мажорной версией. Потребитель обязан игнорировать
незнакомые поля.

## Формы `result`

| Команда | `result` | Пример |
|---|---|---|
| `version` | `{version, contract}` | [version.json](../../internal/cli/testdata/golden/version.json) |
| `source add` | `{source: {name, type, url\|path, sha256, dist?, auth?, synced, lock}, changed, position}`; `position` — место в `sources.yaml` с 1 (1 — наивысший приоритет); `dist` — база раздачи, `auth` — вид ключа `file:<путь>`, `stored` или `unreadable`, никогда не значение | [source-add-sync.json](../../internal/cli/testdata/golden/source-add-sync.json) |
| `source list` | `{sources: [<source>…]}` в порядке приоритета | [source-list.json](../../internal/cli/testdata/golden/source-list.json) |
| `source show` | `{source: <source>}` | [source-show.json](../../internal/cli/testdata/golden/source-show.json) |
| `source remove` | `{name, removed}` | [source-remove.json](../../internal/cli/testdata/golden/source-remove.json) |
| `source sync` | `{synced: [{name, type, origin, resolved, synced_at, catalog_version}…]}` | [source-sync.json](../../internal/cli/testdata/golden/source-sync.json) |
| `validate` | `{reports: [{target, kind, catalog?, catalog_version?, extensions, not_applicable, errors}]}` | [validate-catalog.json](../../internal/cli/testdata/golden/validate-catalog.json) |
| `check` | `{phase, steps: [{step, command, status: ok\|error\|skipped, layers: [{name, version, source, op: install\|upgrade\|noop, mode, deps}], removed, error: {exit, code, message, details}\|null, warnings}], installed: [{name, version, source, provides}]}`; при ошибке шага — `result: null`, код и `error.code` первого упавшего шага, весь ответ — в `error.details` (`step`, `phase`, `steps`, `installed`) | [check-state.json](../../internal/cli/testdata/golden/check-state.json), [check-graph.json](../../internal/cli/testdata/golden/check-graph.json) |
| `resolve` (устарело) | `{phase, layers: [{name, version, source, source_resolved, catalog_version, ext_digest, params_digest, deps, mode, token, pinned, secret_params, dir}]}` | [resolve-params.json](../../internal/cli/testdata/golden/resolve-params.json) |
| `install`, `upgrade <ext>` | запись реестра (`cream-state/v1`) и `changed`; `install` нескольких — `{extensions: […]}` | [install-noop.json](../../internal/cli/testdata/golden/install-noop.json), [install-several.json](../../internal/cli/testdata/golden/install-several.json), [upgrade.json](../../internal/cli/testdata/golden/upgrade.json) |
| `install --dry-run` | та же оболочка, в порядке установки; `name`, `version`, `kind`, `phase`, `status: planned`, `changed: false`; прочие поля записи не заполнены, записи реестра не создаются. При конфликте обычный конверт ошибки 67: путь `error.details.dst`, расширения `owners` (`conflict.file` / `conflict.file_owner`), для существующего неучтённого файла — `ext` (`conflict.file_unowned`) | |
| `upgrade --all`, несколько имён, `--dry-run` | `{dry_run, plan, extensions, summary}` — [ниже](#upgrade) | [upgrade-partial.json](../../internal/cli/testdata/golden/upgrade-partial.json), [upgrade-dry-run.json](../../internal/cli/testdata/golden/upgrade-dry-run.json) |
| `hold`, `unhold` | `{extensions: [{name, version, held, changed}]}` | [hold.json](../../internal/cli/testdata/golden/hold.json) |
| `remove` | `{ext, version, hook, purged, forgotten, dependents, reboot_required}` | [remove.json](../../internal/cli/testdata/golden/remove.json) |
| `list` | `{extensions: [{name, version, kind, status, domain, apply, secret, actions, reboot_required, held}]}` | [list.json](../../internal/cli/testdata/golden/list.json) |
| `show` | `{ext, keys: [{key, value, origin, type, secret, invalid}], configured: {at, matches, every_boot}\|null}` (ключи `scope: build` не печатаются) | [show.json](../../internal/cli/testdata/golden/show.json) |
| `get`, `config get` | `{ext, key, value}` | [get.json](../../internal/cli/testdata/golden/get.json) |
| `set` | `{ext, changed, changed_keys, apply: none\|hook\|restart\|skipped, reboot_required}` | [set.json](../../internal/cli/testdata/golden/set.json) |
| `config export` | `{ext, format, text}` | [config-export.json](../../internal/cli/testdata/golden/config-export.json) |
| `configure` | `{ext, reason, mode: hook\|restart\|queued\|up-to-date\|none, status?, reboot_required}`; `status` — исход хука `ok` или `skipped` (вернул 20): при `mode: hook` (хук исполнил сам cream) всегда, при `mode: restart` (`--wait`, юнит) — из файла исхода юнита; нет поля — исход неизвестен (`queued`, пропуск по отметке, нет хука). Сбой — 79 `hook.failed` с `details.status: failed`. `configure --force --all` — `{extensions: [<то же>…]}`; сбой одного не останавливает остальные: у упавшего элемента `status: failed`, итог — ошибка первого сбоя (79 `hook.failed`), список элементов при этом — текстом в stderr | [configure.json](../../internal/cli/testdata/golden/configure.json), [configure-force-all.json](../../internal/cli/testdata/golden/configure-force-all.json) |
| `system init` | `{unit, daemon_reload}` | [system-init.json](../../internal/cli/testdata/golden/system-init.json) |
| `run` | `{action, exit_code, output}` — ниже | [run-json.json](../../internal/cli/testdata/golden/run-json.json) |
| `actions` | `{ext, version, actions: [ActionInfo…]}` — ниже | [actions.json](../../internal/cli/testdata/golden/actions.json) |

Ошибка — `result: null` и заполненный `error`, например
[install-deps-missing.json](../../internal/cli/testdata/golden/install-deps-missing.json)
(`details.missing`, `details.candidates`).

## upgrade

`cream upgrade --all --json` (и несколько имён, и `--dry-run`):

```json
{"dry_run": false,
 "plan": [{"name": "agent", "from": "1.0.0", "to": "1.1.0", "action": "upgrade", "reason": "", "status": "upgraded", "error": null},
          {"name": "firewall", "from": "1.0.0", "to": "1.1.0", "action": "blocked", "reason": "risk", "status": "blocked",
           "error": {"exit": 68, "code": "target.confirm", "message": "…", "details": {"ext": "firewall", "note": "…"}}}],
 "extensions": [<запись реестра + changed>…],
 "summary": {"upgraded": 1, "unchanged": 0, "skipped": 1, "failed": 0, "exit_code": 68}}
```

- `from_source` и `source` у пункта плана — источник записи реестра и источник,
  откуда придёт версия ([ADR 0006](../adr/0006-upgrade-across-sources.md)); при
  смене источника текстовый план показывает `core → stvor`.
- В записи реестра `source.pinned: true` — расширение привязано к источнику
  (`install источник/имя`, `--source`); поле отсутствует у записей cream ≤ 1.5 и
  установок по имени. У источника с базой или ключом `source.origin` пуст.
- `plan` — в порядке обновления (поставщики раньше потребителей), затем расширения,
  которым нечего делать. `to` — версия в источнике (для `held` и не найденных —
  установленная).
- `action` — решение плана: `upgrade`, `retry`, `up-to-date`, `held`, `skipped`,
  `blocked`. `reason` — `risk`, `platform`, `dependency`, `held`, `source`,
  `version`, `data`, `no_source`, `error` или `""`.
- `status` — итог: `upgraded`, `unchanged`, `failed`, `blocked`, `held`, `skipped`,
  `not_run` (`--fail-fast`); с `--dry-run` у обновляемых — `planned`. Обновляемое,
  которое пропущено из-за упавшего поставщика, — `action: upgrade`,
  `status: blocked`, `reason: dependency`, `error.code: deps.failed`.
- `error` — причина пропуска или сбоя: код выхода `exit`, `code`, `message`, `details`
  как у [ошибки конверта](#конверт).
- `extensions` — записи реестра обновлённых (и упавших: `failed-upgrade`) и актуальных,
  форма 1.1; с `--dry-run` пусто.
- `summary.exit_code` — код выхода процесса; `ok` конверта — `exit_code == 0`,
  `error` конверта — `null` (причины — в `plan`).

С одним именем без `--dry-run` форма прежняя: запись реестра или ошибка этого
расширения ([upgrade-held.json](../../internal/cli/testdata/golden/upgrade-held.json)).

## Контракт для агентов: `run` и `actions`

Программы на машине (например,
[stvor-agent](https://github.com/iamletenkov/stvor-agent)) вызывают cream через
`cream run --json` и `cream actions --json`. Нужные действия агент проверяет по
`name` в `cream actions --json` при старте.

### `cream run --json <ext> <action> …`

```json
{"action": "action-json/status", "exit_code": 0, "output": {"ok": true, "ext": "action-json", "phase": "live"}}
```

- `output` — объект, который действие с `output: json` напечатало в stdout;
  `null` у `output: text` (его stdout при `--json` уходит в stderr) и у упавшего
  действия, которое ничего не напечатало.
- Код выхода процесса = `exit_code`; `ok` = `exit_code == 0`; `error` — `null`,
  пока действие запустилось и соблюло протокол.
- Ошибки до запуска и нарушение протокола — `result: null`, `error` с кодом
  cream 64–79.

| Случай | Пример |
|---|---|
| действие вернуло 3: `ok: false`, `error: null`, выход 3 | [run-exit-code.json](../../internal/cli/testdata/golden/run-exit-code.json) |
| `output: text` — `output: null` | [run-text.json](../../internal/cli/testdata/golden/run-text.json) |
| секрет `KEY=-` со stdin | [run-join.json](../../internal/cli/testdata/golden/run-join.json) |
| код 100 — 76 `action.protocol` | [run-exit-high.json](../../internal/cli/testdata/golden/run-exit-high.json) |
| два JSON-объекта — 76 | [run-protocol.json](../../internal/cli/testdata/golden/run-protocol.json) |
| нет действия — 66 `not_found.action` | [run-not-found.json](../../internal/cli/testdata/golden/run-not-found.json) |
| недопустимая фаза — 68 `action.phase` | [run-phase.json](../../internal/cli/testdata/golden/run-phase.json) |
| секрет в argv — 64 `secret.in_argv` | [run-secret-in-argv.json](../../internal/cli/testdata/golden/run-secret-in-argv.json) |

### `cream actions --json <ext>`

Элемент `actions`:

```json
{"name": "join", "summary": "регистрация: секрет со stdin", "args": "pairs",
 "params": [{"name": "FIXTURE_SECRET", "type": "str", "required": true, "secret": true}],
 "stdin": "secret", "lock": "exclusive", "output": "json", "timeout_seconds": 30,
 "phases": ["live"], "root": true}
```

`args`: `none|pairs|free`; `stdin`: `none|secret|pass`; `lock`:
`exclusive|shared|none`; `output`: `json|text`; `params` — пустой массив, если
параметров нет.
