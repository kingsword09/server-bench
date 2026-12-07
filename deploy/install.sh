#!/usr/bin/env bash
set -euo pipefail
umask 077

base="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
deploy="$base/deploy"
state="${SERVER_BENCH_HOME:-$HOME/.server-bench}"
mkdir -p "$state"
state="$(cd "$state" && pwd)"
# shellcheck source=deploy/benchctl
source "$deploy/benchctl" --functions-only
take_lock

runner_ip=""
rows=100000
port=5432
listen=:8080
pool=16
boot=0
dependencies=1
if [[ -f "$state/settings" ]]; then
  # shellcheck source=/dev/null
  source "$state/settings"
fi
while [[ $# -gt 0 ]]; do
  case "$1" in
    --runner-ip|--rows|--pg-port|--listen|--pool) [[ $# -ge 2 ]] || die "$1 需要参数" ;;
  esac
  case "$1" in
    --runner-ip) runner_ip="$2"; shift 2 ;;
    --rows) rows="$2"; shift 2 ;;
    --pg-port) port="$2"; shift 2 ;;
    --listen) listen="$2"; shift 2 ;;
    --pool) pool="$2"; shift 2 ;;
    --boot) boot=1; shift ;;
    --skip-dependencies) dependencies=0; shift ;;
    *) die "未知参数 $1" ;;
  esac
done

if [[ ! "$rows" =~ ^[1-9][0-9]{0,8}$ ]] || (( rows > 100000000 )); then die "--rows 必须为 1–100000000"; fi
if [[ ! "$port" =~ ^[1-9][0-9]{0,4}$ ]] || (( port > 65535 )); then die "--pg-port 必须为 1–65535"; fi
if [[ ! "$pool" =~ ^[1-9][0-9]{0,3}$ ]] || (( pool > 1000 )); then die "--pool 必须为 1–1000"; fi
if [[ -n "$runner_ip" ]]; then
  [[ "$runner_ip" =~ ^([0-9]{1,3}\.){3}[0-9]{1,3}$ ]] || die "--runner-ip 需要 Windows 的 IPv4 地址"
  IFS=. read -r a b c d <<< "$runner_ip"
  for octet in "$a" "$b" "$c" "$d"; do
    (( 10#$octet <= 255 )) || die "--runner-ip 的 IPv4 地址无效"
  done
fi
os=$(uname -s)
arch=$(uname -m)
termux=0
bin_dir=""
case "$os:$arch" in
  Darwin:arm64) binary=darwin-arm64 ;;
  Darwin:x86_64) binary=darwin-amd64 ;;
  Linux:aarch64) binary=android-arm64 ;;
  *) die "此架构需要从源码编译 Go 服务并手动部署" ;;
esac
if [[ "$os" == Linux ]]; then
  if [[ -z "${PREFIX:-}" ]] || ! command -v pkg >/dev/null; then die "请在 Android Termux 内运行"; fi
  termux=1
  bin_dir="$PREFIX/bin"
elif (( boot )); then
  die "--boot 适用于 Android Termux"
fi
if (( dependencies )); then
  if (( termux )); then
    packages=(postgresql)
    [[ -x "$base/bin/server-$binary" ]] || packages+=(golang)
    pkg install -y "${packages[@]}"
  else
    command -v brew >/dev/null || die "请先安装 Homebrew，或使用 --skip-dependencies 自备 PostgreSQL"
    brew list --versions postgresql@18 >/dev/null || brew install postgresql@18
    bin_dir="$(brew --prefix postgresql@18)/bin"
    if [[ ! -x "$base/bin/server-$binary" ]] && ! command -v go >/dev/null; then
      brew install go
    fi
  fi
fi
if [[ -z "$bin_dir" ]]; then
  command -v pg_ctl >/dev/null || die "找不到 PostgreSQL 的 pg_ctl"
  bin_dir="$(dirname "$(command -v pg_ctl)")"
fi
export PATH="$bin_dir:$PATH"
[[ "$state" != *$'\n'* && "$state" != *,* ]] || die "安装路径不能包含换行或逗号"

mkdir -p "$state/socket" "$state/log"
chmod 700 "$state" "$state/socket" "$state/log"
if [[ -x "$state/benchctl" && -f "$state/settings" ]]; then
  # Use the installed settings until the previous services have stopped.
  SERVER_BENCH_HOME="$state" bash "$state/benchctl" stop --installing
fi
if [[ ! -s "$state/password" ]]; then
  od -An -N24 -tx1 /dev/urandom | tr -d ' \n' > "$state/password"
fi
save_settings

if (( termux )); then
  { printf '#!%s/bin/bash\n' "$PREFIX"; tail -n +2 "$deploy/benchctl"; } > "$state/benchctl"
else
  cp "$deploy/benchctl" "$state/benchctl"
fi
cp "$base/benchmarks/init.sql" "$state/init.sql"
if [[ -x "$base/bin/server-$binary" ]]; then
  cp "$base/bin/server-$binary" "$state/server.new"
else
  command -v go >/dev/null || die "源码安装需要 Go 1.25 或以上"
  (cd "$base" && CGO_ENABLED=0 go build -o "$state/server.new" ./server)
fi
mv -f "$state/server.new" "$state/server"
chmod 700 "$state/benchctl" "$state/server"

if [[ ! -d "$state/pg" ]]; then
  new_cluster="$(mktemp -d "$state/.pg-init.XXXXXX")"
  trap 'rm -rf "$new_cluster"; rmdir "$state/.lock" 2>/dev/null || true' EXIT
  initdb -D "$new_cluster" -U bench_admin --auth-local=trust --auth-host=scram-sha-256 --no-locale -E UTF8
  mv "$new_cluster" "$state/pg"
elif [[ ! -s "$state/pg/PG_VERSION" ]]; then
  die "已有测试集群缺少 PG_VERSION，请检查 $state/pg"
fi
address=127.0.0.1
[[ -z "$runner_ip" ]] || address='*'
socket_path=${state//\\/\\\\}
socket_path=${socket_path//\'/\'\'}
cat > "$state/pg/server-bench.conf" <<SETTINGS
listen_addresses = '$address'
port = $port
unix_socket_directories = '$socket_path/socket'
password_encryption = 'scram-sha-256'
max_connections = 100
SETTINGS
if ! grep -Fxq "include = 'server-bench.conf'" "$state/pg/postgresql.conf"; then
  printf "\ninclude = 'server-bench.conf'\n" >> "$state/pg/postgresql.conf"
fi
{
  printf '%s\n' 'local all bench_admin trust' 'host server_bench server_bench 127.0.0.1/32 scram-sha-256'
  if [[ -n "$runner_ip" && "$runner_ip" != 127.0.0.1 ]]; then
    printf 'host server_bench server_bench %s/32 scram-sha-256\n' "$runner_ip"
  fi
} > "$state/pg/pg_hba.conf"
start_pg
password="$(cat "$state/password")"
existing="$(admin -At -d postgres -c "SELECT 1 FROM pg_roles WHERE rolname = 'server_bench'")"
if [[ "$existing" != 1 ]]; then
  admin -d postgres -c "CREATE ROLE server_bench LOGIN PASSWORD '$password'"
fi
existing="$(admin -At -d postgres -c "SELECT 1 FROM pg_database WHERE datname = 'server_bench'")"
if [[ "$existing" != 1 ]]; then
  admin -d postgres -c 'CREATE DATABASE server_bench OWNER server_bench'
fi
configured="$(database -At -c "SELECT coalesce(to_regclass('bench_items')::text, '')")"
if [[ -z "$configured" ]]; then
  seed "$rows"
else
  actual="$(database -At -c 'SELECT coalesce(max(id), 0) FROM bench_items')"
  if [[ "$actual" != "$rows" ]]; then
    if [[ "$actual" == 0 ]]; then
      seed "$rows"
    else
      rows="$actual"
      save_settings
      printf '保留已有的 %s 行。运行 benchctl reset <行数> 可重建测试数据。\n' "$rows"
    fi
  fi
fi
start_http
if (( boot )); then
  mkdir -p "$HOME/.termux/boot"
  {
    printf '#!%s/bin/bash\n' "$PREFIX"
    printf 'export SERVER_BENCH_HOME=%q\n' "$state"
    printf '%s\n' 'command -v termux-wake-lock >/dev/null && termux-wake-lock'
    printf 'exec %q start >> %q 2>&1\n' "$state/benchctl" "$state/log/boot.log"
  } > "$HOME/.termux/boot/90-server-bench"
  chmod 700 "$HOME/.termux/boot/90-server-bench"
fi
printf 'Go 和 PostgreSQL 已启动。\n管理命令  %s/benchctl\n数据库密码读取命令  %q password\n' "$state" "$state/benchctl"
