#!/usr/bin/env bash
# ADR 0006, Р12, Р7: база и ключ источника — в /etc/cream/auth.d/<имя>.yaml
# (root, 0600, каталог 0700), не в sources.yaml; show — только вид ключа;
# запись реестра расширения из такого источника — без адреса (origin пуст);
# после source remove ни ключа, ни базы, ни пути источника в состоянии нет.
# Ключ — со stdin (--auth-stdin): path-источник ключ не читает (Р13), сеть не
# нужна.
# shellcheck source=lib.sh
. "$(dirname "$0")/lib.sh"

KEY="it-key-$(od -An -N12 -tx1 /dev/urandom | tr -d ' \n')"
DIST=https://portal.example/dist
SRC="$IT/src/catalog"

step "source add --first --dist --auth-stdin"
c source add keyed --first --path "$SRC" --dist "$DIST" --auth-stdin --sync < <(printf '%s\n' "$KEY")
want_rc 0 "source add keyed"
eq "$(j .result.position)" 1 "keyed — первый"
eq "$(j .result.source.auth)" stored "вид ключа — stored"
eq "$(j .result.source.dist)" "$DIST" "база раздачи"
eq "$(stat -c '%a %U' /etc/cream/auth.d/keyed.yaml)" "600 root" "auth.d/keyed.yaml — 0600 root"
eq "$(stat -c '%a %U' /etc/cream/auth.d)" "700 root" "auth.d — 0700 root"
hasnt /etc/cream/sources.yaml '^ *(dist|auth_file|token):|portal\.example' "sources.yaml — схема 1.5, без базы и ключа"
if grep -qF -- "$KEY" /etc/cream/sources.yaml; then fail "ключ в sources.yaml"; fi
ok "ключа нет в sources.yaml"
if printf '%s\n%s\n' "$OUT" "$ERR" | grep -qF -- "$KEY"; then fail "ключ в выводе source add"; fi
ok "ключа нет в выводе source add"

c source show keyed
want_rc 0 "source show keyed"
eq "$(j .result.source.auth)" stored "show — вид ключа"
if printf '%s\n' "$OUT" | grep -qF -- "$KEY"; then fail "ключ в выводе source show"; fi
ok "ключа нет в выводе source show"

step "install keyed/noop — origin пуст"
c install keyed/noop
want_rc 0 "install keyed/noop"
eq "$(reg noop .source.name)" keyed "реестр: источник keyed"
eq "$(reg noop .source.origin)" "" "реестр: origin пуст"
eq "$(reg noop .source.pinned)" true "реестр: привязка keyed/noop"

step "source remove — следов нет"
c remove noop
want_rc 0 "remove noop"
c source remove keyed
want_rc 0 "source remove keyed"
absent /etc/cream/auth.d/keyed.yaml "auth.d/keyed.yaml удалён"
for what in "$KEY" portal.example "$SRC"; do
	if grep -rqF -- "$what" /var/lib/cream /etc/cream /var/cache/cream 2>/dev/null; then
		fail "«$what» остался в состоянии cream"
	fi
	ok "«$what» нет в /var/lib/cream, /etc/cream, /var/cache/cream"
done
