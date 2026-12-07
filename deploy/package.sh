#!/usr/bin/env bash
set -euo pipefail

root="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$root"
out="$root/dist"
cache="$out/cache"
mkdir -p "$cache"
stage="$(mktemp -d "$out/.package.XXXXXX")"
trap 'rm -rf "$stage"' EXIT

# Pin and verify both Windows archives before extracting executables.
k6_version=v1.5.0
k6_zip="k6-$k6_version-windows-amd64.zip"
k6_hash=baca373ef778da94ed2b74a7226167fe306f609f8c349be348dcdfdc14e98f78
pg_version=18.7.0
pg_name="postgresql-$pg_version-x86_64-pc-windows-msvc"
pg_hash=64948bd862b2f9c253067d3476e971b8b31291376fb004c5c7d5d016509401f7

download() {
  local name="$1" url="$2" digest="$3"
  if ! (cd "$cache" && printf '%s  %s\n' "$digest" "$name" | shasum -a 256 -c -s); then
    curl -fsSL --retry 3 -o "$cache/$name.tmp" "$url"
    (cd "$cache" && printf '%s  %s\n' "$digest" "$name.tmp" | shasum -a 256 -c)
    mv -f "$cache/$name.tmp" "$cache/$name"
  fi
}

download "$k6_zip" "https://github.com/grafana/k6/releases/download/$k6_version/$k6_zip" "$k6_hash"
download "$pg_name.zip" "https://github.com/theseus-rs/postgresql-binaries/releases/download/$pg_version/$pg_name.zip" "$pg_hash"

if revision="$(git rev-parse --verify HEAD 2>/dev/null)"; then
  if [[ -n "$(git status --porcelain)" ]]; then revision+=+dirty; fi
else
  revision=uncommitted
fi
if [[ -n "${SERVER_BENCH_REVISION:-}" ]]; then revision="$SERVER_BENCH_REVISION"; fi

build() {
  local os="$1" arch="$2" output="$3" command="$4"
  GOOS="$os" GOARCH="$arch" CGO_ENABLED=0 go build -trimpath -buildvcs=false \
    -ldflags "-s -w -X github.com/kingsword09/server-bench/internal/buildinfo.Revision=$revision" \
    -o "$output" "./$command"
}

win="$stage/windows-amd64"
mac="$stage/macos"
android="$stage/android-termux"
mkdir -p "$win/tools/k6" "$win/tools/pgbench" "$win/licenses"
build windows amd64 "$win/server-bench.exe" runner
printf '%s\n' "$revision" > "$win/REVISION.txt"
awk '{printf "%s\r\n", $0}' deploy/start-windows.bat > "$win/启动压测.bat"
cp config.example/config.json "$win/config.example.json"
cp README.md "$win/"
unzip -qj "$cache/$k6_zip" '*/k6.exe' -d "$win/tools/k6"
pg_files=(pgbench.exe libpq.dll libssl-3-x64.dll libcrypto-3-x64.dll)
for file in "${pg_files[@]}"; do
  unzip -qj "$cache/$pg_name.zip" "$pg_name/bin/$file" -d "$win/tools/pgbench"
done
unzip -p "$cache/$pg_name.zip" "$pg_name/LICENSE" > "$win/licenses/theseus.txt"
curl -fsSL --retry 3 "https://raw.githubusercontent.com/grafana/k6/$k6_version/LICENSE.md" > "$win/licenses/k6.md"
curl -fsSL --retry 3 'https://raw.githubusercontent.com/postgres/postgres/REL_18_7/COPYRIGHT' > "$win/licenses/postgresql.txt"
cat > "$win/licenses/sources.txt" <<SOURCES
Grafana k6 $k6_version (AGPL-3.0)
https://github.com/grafana/k6/tree/$k6_version

PostgreSQL client tools $pg_version
https://github.com/theseus-rs/postgresql-binaries/releases/tag/$pg_version
https://github.com/postgres/postgres/tree/REL_18_7
The Theseus release links to its build recipe and third-party source dependencies.
SOURCES

for device in "$mac" "$android"; do
  mkdir -p "$device/bin" "$device/benchmarks" "$device/deploy"
  cp deploy/install.sh deploy/benchctl "$device/deploy/"
  cp benchmarks/init.sql "$device/benchmarks/"
  cp README.md "$device/"
  printf '%s\n' "$revision" > "$device/REVISION.txt"
done
build darwin arm64 "$mac/bin/server-darwin-arm64" server
build darwin amd64 "$mac/bin/server-darwin-amd64" server
build android arm64 "$android/bin/server-android-arm64" server
for device in "$win" "$mac" "$android"; do
  name="$(basename "$device")"
  (cd "$stage" && python3 -m zipfile -c "$stage/$name.zip" "$name")
  mv -f "$stage/$name.zip" "$out/$name.zip"
done
(cd "$out" && shasum -a 256 windows-amd64.zip macos.zip android-termux.zip > SHA256SUMS)
printf '%s\n' "$out/windows-amd64.zip" "$out/macos.zip" "$out/android-termux.zip"
