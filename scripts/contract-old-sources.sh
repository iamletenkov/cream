#!/bin/sh
# Контракт sources.yaml (ADR 0006): новые флаги `source add` (--first, ключ и
# база источника) не меняют схему sources.yaml — меняется только порядок
# записей. Откат cream агентом на 1.5.x не должен запирать источники:
# настоящий релизный cream старой версии читает каждую фикстуру
# testdata/contract/sources-*/sources.yaml (source list и show каждого
# источника — код 0, имена в порядке файла).
#
#   sh scripts/contract-old-sources.sh <версия> <sha256 тарбола linux_amd64> <каталог кеша>
#
# Запуск — из корня репозитория; каталог кеша — относительный путь внутри него.
# Тарбол скачивается один раз и сверяется с закреплённой суммой; бинарь
# запускается в контейнере $DEBIAN_IMAGE без сети. Цель make — contract-old.
set -eu

ver=$1
sum=$2
cache=$3
image=${DEBIAN_IMAGE:-debian:13}

tarball="cream_${ver}_linux_amd64.tar.gz"
url="https://github.com/iamletenkov/cream/releases/download/v${ver}/${tarball}"
dir="$cache/contract-old/$ver"
mkdir -p "$dir"

if [ ! -f "$dir/$tarball" ]; then
    curl -fsSL --retry 3 -o "$dir/$tarball.part" "$url"
    mv "$dir/$tarball.part" "$dir/$tarball"
fi
if ! echo "$sum  $dir/$tarball" | sha256sum -c --status; then
    echo "contract-old-sources: sha256 $tarball не совпала с закреплённой — удалите $dir и проверьте OLD_SOURCES_CREAM_SHA256" >&2
    exit 1
fi
tar -xzf "$dir/$tarball" -C "$dir" cream

# released <fixture> <аргументы cream…> — выпущенный cream с sources.yaml фикстуры.
released() {
    f=$1
    shift
    docker run --rm --platform linux/amd64 --network none -u "$(id -u):$(id -g)" -v "$PWD:/src:ro" \
        -v "$PWD/$dir:/rel:ro" -w /src -e HOME=/tmp "$image" \
        /rel/cream --sources "/src/$f" --cache /tmp/cream-cache "$@"
}

fail=0
n=0
for f in testdata/contract/sources-*/sources.yaml; do
    [ -f "$f" ] || continue
    n=$((n + 1))
    want=$(sed -n 's/^  - name: //p' "$f" | tr '\n' ' ')
    rc=0
    out=$(released "$f" source list --json) || rc=$?
    got=$(printf '%s' "$out" | sed -n 's/^ *"name": "\(.*\)",$/\1/p' | tr '\n' ' ')
    if [ "$rc" -ne 0 ] || [ "$got" != "$want" ]; then
        echo "contract-old-sources: $f — cream $ver: source list ответил $rc, источники «$got», ждали «$want»:" >&2
        printf '%s\n' "$out" >&2
        fail=1
        continue
    fi
    for name in $want; do
        rc=0
        out=$(released "$f" source show "$name" --json) || rc=$?
        if [ "$rc" -ne 0 ]; then
            echo "contract-old-sources: $f — cream $ver: source show $name ответил $rc:" >&2
            printf '%s\n' "$out" >&2
            fail=1
        fi
    done
    echo "contract-old-sources: $f — cream $ver читает источники: $want"
done
if [ "$n" -eq 0 ]; then
    echo "contract-old-sources: нет фикстур testdata/contract/sources-*/sources.yaml" >&2
    exit 1
fi
exit "$fail"
