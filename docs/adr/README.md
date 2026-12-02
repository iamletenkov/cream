# Architecture Decision Records

Формат — MADR, шаблон — [0000-template.md](0000-template.md). Когда писать ADR — [.claude/rules/docs.md](../../.claude/rules/docs.md).
Новый ADR: следующий номер, `NNNN-slug.md`, строка в таблице ниже (и в `docs/README.md` не нужно — индекс ADR здесь).

| № | Решение | Статус | Дата |
|---|---|---|---|
| [0001](0001-contract-cream-v1.md) | контракт cream/v1: формат расширения, пути на машине, CLI, коды выхода, `--json` | Accepted | 2026-10-18 |
| [0002](0002-single-dependency-stdlib-cli.md) | одна внешняя зависимость (yaml), CLI на stdlib `flag`, `.deb` через nfpm без goreleaser | Accepted | 2026-10-18 |
| [0003](0003-upgrade-plan-hold.md) | `upgrade`: план до действий, частичный исход с кодом худшего, `hold` в записи реестра, `--accept-risk <ext>` | Accepted | 2026-10-21 |
| [0004](0004-bundled-cream-contract-1-2.md) | контракт `cream/v1` в 1.2: фаза сама, `cream check`, `cream.json`, configure по отметке и код `20`, поля `every_boot` и `scope: build` с `cream: ">=1.2.0"` | Accepted | 2026-10-21 |
| [0005](0005-openwrt-family-procd.md) | семейство `openwrt` (cream 1.3): раскладка `/opt/cream/var`, configure из init-скриптов procd, `TMPDIR` на диске, `IPKG_INSTROOT=/` в build, поставка `tar.gz` | Accepted | 2026-10-21 |
| [0006](0006-upgrade-across-sources.md) | приоритет источников — порядок `sources.yaml`, привязка `источник/имя`, `source add --first`; ключ и база источника — в `auth.d`, не в `sources.yaml` (пересматривает Р8 ADR 0001) | Accepted | 2026-12-02 |
