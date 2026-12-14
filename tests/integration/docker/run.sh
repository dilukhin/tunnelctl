#!/usr/bin/env bash
set -Eeuo pipefail

SCRIPT_DIR="$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")" && pwd)"
REPO_ROOT="$(cd -- "$SCRIPT_DIR/../../.." && pwd)"
COMPOSE_FILE="$SCRIPT_DIR/compose.yml"
TEST_TMP="$(mktemp -d)"
export TUNNELCTL_TEST_TMP="$TEST_TMP"
export COMPOSE_PROJECT_NAME="tunnelctl-integration-$$"
export XDG_CONFIG_HOME="$TEST_TMP/config"
export XDG_STATE_HOME="$TEST_TMP/state"
export XDG_RUNTIME_DIR="$TEST_TMP/runtime"

BIN="$TEST_TMP/tunnelctl"
CONFIG="$TEST_TMP/tunnelctl.json"
TUNNEL_LOG="$TEST_TMP/tunnelctl.stdout.log"
TUNNEL_PID=""
REVERSE_PID=""
SSH_HOME="$(getent passwd "$(id -u)" 2>/dev/null | cut -d: -f6 || true)"
SSH_HOME="${SSH_HOME:-$HOME}"
SSH_DIR="$SSH_HOME/.ssh"
KNOWN_HOSTS="$SSH_DIR/known_hosts"
KNOWN_HOSTS_BACKUP="$TEST_TMP/known_hosts.backup"
KNOWN_HOSTS_EXISTED=false
if [[ -e "$KNOWN_HOSTS" ]]; then
    cp -p "$KNOWN_HOSTS" "$KNOWN_HOSTS_BACKUP"
    KNOWN_HOSTS_EXISTED=true
fi

compose() {
    docker compose -f "$COMPOSE_FILE" "$@"
}

cleanup() {
    local status=$?
    set +e

    if [[ -n "$REVERSE_PID" ]] && kill -0 "$REVERSE_PID" 2>/dev/null; then
        "$BIN" reverse stop alpha >/dev/null 2>&1 || true
        wait "$REVERSE_PID" || true
    fi
    if [[ -n "$TUNNEL_PID" ]] && kill -0 "$TUNNEL_PID" 2>/dev/null; then
        "$BIN" stop >/dev/null 2>&1 || true
        sleep 1
        kill "$TUNNEL_PID" >/dev/null 2>&1 || true
    fi

    if (( status != 0 )); then
        echo "--- tunnelctl stdout/stderr ---" >&2
        cat "$TUNNEL_LOG" >&2 2>/dev/null || true
        cat "$XDG_STATE_HOME/tunnelctl/tunnelctl.log" >&2 2>/dev/null || true
        echo "--- docker compose logs ---" >&2
        compose logs --no-color >&2 2>/dev/null || true
    fi

    compose down --volumes --remove-orphans >/dev/null 2>&1 || true

    if [[ "$KNOWN_HOSTS_EXISTED" == true ]]; then
        cp -p "$KNOWN_HOSTS_BACKUP" "$KNOWN_HOSTS" >/dev/null 2>&1 || true
    else
        rm -f "$KNOWN_HOSTS" >/dev/null 2>&1 || true
        rmdir "$SSH_DIR" >/dev/null 2>&1 || true
    fi

    rm -rf "$TEST_TMP"
    return "$status"
}
trap cleanup EXIT

fail() {
    echo "Ошибка интеграционного теста: $*" >&2
    return 1
}

wait_for_ssh() {
    local port=$1
    local output=$2
    local attempt
    for attempt in $(seq 1 40); do
        if ssh-keyscan -p "$port" 127.0.0.1 >"$output" 2>/dev/null && [[ -s "$output" ]]; then
            return 0
        fi
        sleep 0.5
    done
    fail "SSH на порту $port не стал доступен"
}

wait_for_profile() {
    local expected=$1
    local attempt output
    for attempt in $(seq 1 80); do
        if [[ -n "$TUNNEL_PID" ]] && ! kill -0 "$TUNNEL_PID" 2>/dev/null; then
            fail "управляющий процесс tunnelctl завершился раньше времени"
        fi
        output="$("$BIN" status --config "$CONFIG" 2>&1 || true)"
        if grep -Fq "Активный профиль: $expected" <<<"$output" \
            && grep -Fq "Состояние: работает" <<<"$output"; then
            return 0
        fi
        sleep 0.5
    done
    echo "$output" >&2
    fail "профиль $expected не стал активным"
}

wait_for_target() {
    local attempt body
    for attempt in $(seq 1 40); do
        body="$(compose exec -T ssh-one wget -qO- http://target:8080/health 2>/dev/null || true)"
        if [[ "$body" == "tunnelctl integration ok" ]]; then
            return 0
        fi
        sleep 0.5
    done
    fail "тестовый HTTP-ресурс не стал доступен из сети SSH-серверов"
}

assert_socks() {
    local body
    body="$(curl --fail --silent --show-error \
        --socks5-hostname 127.0.0.1:1080 \
        --max-time 5 \
        http://target:8080/health)"
    [[ "$body" == "tunnelctl integration ok" ]] || fail "неожиданный ответ через SOCKS: $body"
}

for required_command in docker go ssh-keygen ssh-keyscan curl; do
    command -v "$required_command" >/dev/null 2>&1 \
        || fail "не найдена обязательная команда: $required_command"
done
docker compose version >/dev/null

cd "$REPO_ROOT"
mkdir -p "$SSH_DIR" "$XDG_CONFIG_HOME" "$XDG_STATE_HOME" "$XDG_RUNTIME_DIR"
chmod 0700 "$SSH_DIR" "$XDG_RUNTIME_DIR"
if [[ "$KNOWN_HOSTS_EXISTED" == false ]]; then
    : > "$KNOWN_HOSTS"
fi
chmod 0600 "$KNOWN_HOSTS"

ssh-keygen -q -t ed25519 -N '' -f "$TEST_TMP/id_ed25519"
go build -o "$BIN" ./cmd/tunnelctl

compose up -d --build
wait_for_ssh 22221 "$TEST_TMP/known_hosts.one"
wait_for_ssh 22222 "$TEST_TMP/known_hosts.two"
wait_for_target
cat "$TEST_TMP/known_hosts.one" "$TEST_TMP/known_hosts.two" >> "$KNOWN_HOSTS"
chmod 0600 "$KNOWN_HOSTS"

key_one="$(awk '$2=="ssh-ed25519" { print $2, $3; exit }' "$TEST_TMP/known_hosts.one")"
key_two="$(awk '$2=="ssh-ed25519" { print $2, $3; exit }' "$TEST_TMP/known_hosts.two")"
cat > "$CONFIG" <<EOF_CONFIG
{
  "version": 2,
  "reverse": [{"name":"alpha","group":"auto","local_port":22222,"service_key":"$key_two",
               "ports":{"ssh-one":22022,"ssh-two":23022}}],
  "defaults": {
    "listen": "127.0.0.1:1080",
    "health_url": "http://target:8080/health",
    "health_interval_sec": 1,
    "health_timeout_sec": 2,
    "connect_timeout_sec": 3,
    "reconnect": {
      "enabled": true,
      "min_delay_sec": 1,
      "max_delay_sec": 2
    },
    "port_conflict": "error",
    "allow_listen_all_hosts": false
  },
  "profiles": [
    {
      "name": "ssh-one",
      "host_key": "$key_one",
      "user": "tunnel",
      "host": "127.0.0.1",
      "port": 22221,
      "key": "$TEST_TMP/id_ed25519"
    },
    {
      "name": "ssh-two",
      "host_key": "$key_two",
      "user": "tunnel",
      "host": "127.0.0.1",
      "port": 22222,
      "key": "$TEST_TMP/id_ed25519"
    }
  ],
  "groups": [
    {
      "name": "auto",
      "strategy": "ordered",
      "profiles": ["ssh-one", "ssh-two"]
    }
  ]
}
EOF_CONFIG
chmod 0600 "$CONFIG"

"$BIN" ensure auto --config "$CONFIG" >"$TUNNEL_LOG" 2>&1 &
TUNNEL_PID=$!

wait_for_profile ssh-one
assert_socks

wait_reverse() {
    local output
    for _ in {1..70}; do
        output="$("$BIN" reverse status alpha 2>/dev/null || true)"
        if [[ "$output" == *"ssh-one — ключ службы проверен"* && "$output" == *"ssh-two — ключ службы проверен"* ]]; then
            return
        fi
        sleep 0.5
    done
    cat "$TEST_TMP/reverse.log" >&2
    fail "не подтверждены оба обратных пути"
}

echo "Проверяются два обратных пути и независимое управление SOCKS"
"$BIN" reverse start alpha --config "$CONFIG" >"$TEST_TMP/reverse.log" 2>&1 &
REVERSE_PID=$!
wait_reverse
if timeout 4 "$BIN" reverse start alpha --config "$CONFIG"; then
    fail "запущена вторая копия задачи"
fi
cat > "$TEST_TMP/operator" <<EOF_OPERATOR
Host *
    User tunnel
    BatchMode yes
    StrictHostKeyChecking yes
    IdentitiesOnly yes
    IdentityFile $TEST_TMP/id_ed25519
    UserKnownHostsFile $TEST_TMP/peers
    ConnectTimeout 5
Host gateway
    HostName 127.0.0.1
    Port 22221
Host alpha
    HostName 127.0.0.1
    HostKeyAlias alpha
    Port 22022
    ProxyJump gateway
EOF_OPERATOR
printf '[127.0.0.1]:22221 %s\nalpha %s\n' "$key_one" "$key_two" > "$TEST_TMP/peers"
[[ "$(ssh -F "$TEST_TMP/operator" alpha id -un)" == tunnel ]] || fail "не подтверждён вход через обратный порт"
printf '[127.0.0.1]:22221 %s\nalpha %s\n' "$key_one" "$key_one" > "$TEST_TMP/peers"
if ssh -F "$TEST_TMP/operator" alpha true; then fail "принят чужой ключ конечного узла"; fi
assert_socks

echo "Проверяется автоматический failover ssh-one -> ssh-two"
compose stop -t 0 ssh-one
wait_for_profile ssh-two
assert_socks

echo "Проверяется switch next после восстановления ssh-one"
compose start ssh-one
wait_for_ssh 22221 "$TEST_TMP/known_hosts.restarted"
"$BIN" switch next
wait_for_profile ssh-one
assert_socks

wait_reverse
"$BIN" reverse restart alpha
wait_reverse
"$BIN" reverse stop alpha
wait "$REVERSE_PID"
REVERSE_PID=""
assert_socks

echo "Проверяется явный switch ssh-two"
"$BIN" switch ssh-two
wait_for_profile ssh-two
assert_socks

echo "Проверяется повторный ensure без потери ручного выбора"
ensure_output="$("$BIN" ensure auto --config "$CONFIG")"
[[ "$ensure_output" == "TUNNELCTL_ENSURE_MANAGED_V1" ]] || fail "ensure не подтвердил владельца"
wait_for_profile ssh-two
assert_socks

echo "Проверяется восстановление после гибели владельца и его SSH"
old_pid="$TUNNEL_PID"
ssh_pid="$(pgrep -P "$TUNNEL_PID" -x ssh)"
[[ "$ssh_pid" =~ ^[0-9]+$ ]] || fail "не подтверждён единственный дочерний SSH"
kill -KILL "$ssh_pid" "$TUNNEL_PID"
wait "$TUNNEL_PID" 2>/dev/null || true
TUNNEL_PID=""
"$BIN" ensure auto --config "$CONFIG" >"$TUNNEL_LOG" 2>&1 &
TUNNEL_PID=$!
[[ "$TUNNEL_PID" != "$old_pid" ]] || fail "владелец не заменился"
wait_for_profile ssh-one
assert_socks

echo "Проверяется корректный stop"
"$BIN" stop
wait "$TUNNEL_PID"
TUNNEL_PID=""

[[ ! -e "$XDG_STATE_HOME/tunnelctl/tunnelctl.state.json" ]] \
    || fail "после stop остался state-файл"
[[ ! -e "$XDG_RUNTIME_DIR/tunnelctl/control.sock" ]] \
    || fail "после stop остался управляющий сокет"
if (echo > /dev/tcp/127.0.0.1/1080) >/dev/null 2>&1; then
    fail "после stop SOCKS-порт остался открыт"
fi

status_output="$("$BIN" status --config "$CONFIG" 2>&1)"
grep -Fq "Управляемый tunnelctl сейчас не запущен." <<<"$status_output" \
    || fail "status после stop не подтвердил остановку"

echo "Docker-интеграционный тест tunnelctl успешно завершён"
