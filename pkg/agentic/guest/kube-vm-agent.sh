#!/bin/bash
# kube-vm-agent: guest helper uploaded by the kube-vm agentic manager.
#
# It lives on a private tmpfs (/run/kube-vm-agent) and is re-uploaded on every
# bootstrap, so the host controls the exact version that runs. Privileged
# commands are invoked with sudo -n; "run" executes as the SSH user.
#
# Secrets are sourced from a 0400 shell file owned by the SSH user. The file is
# either a kube-vm-init memory-file bind mount under /etc/kube-vm-agent (vsock)
# or a file on the /run/kube-vm-agent tmpfs (SSH). Neither reaches disk.
set -euo pipefail
umask 077

RUN_DIR=/run/kube-vm-agent
ETC_DIR=/etc/kube-vm-agent
SECRET_FILES=("$RUN_DIR/secrets.sh" "$RUN_DIR/secrets.env" "$ETC_DIR/secrets.sh" "$ETC_DIR/secrets.env")
NODE_MAJOR=24
OPENCLAW_PORT=18789
export PATH="${HOME:-/root}/.local/bin:/usr/local/bin:/usr/local/sbin:/usr/bin:/usr/sbin:/bin:/sbin:$PATH"

die() { echo "kube-vm-agent: $*" >&2; exit 1; }
log() { echo "==> $*"; }

require_root() { [ "$(id -u)" -eq 0 ] || die "$1 must run as root"; }

valid_agent() {
	case "$1" in copilot | claude | codex | gemini | openclaw) return 0 ;; esac
	return 1
}

valid_user() {
	[[ "$1" =~ ^[A-Za-z0-9_][A-Za-z0-9_.-]*[$]?$ ]] && id -u "$1" >/dev/null 2>&1
}

user_home() { getent passwd "$1" | cut -d: -f6; }

user_path() {
	if [ "$(id -un)" = "$1" ]; then
		echo "$PATH"
	else
		echo "$(user_home "$1")/.local/bin:/usr/local/bin:/usr/bin:/bin"
	fi
}

as_user() {
	local user=$1
	shift
	if [ "$(id -un)" = "$user" ]; then
		"$@"
	else
		sudo -n -u "$user" -H env PATH="$(user_path "$user")" "$@"
	fi
}

agent_bin() {
	case "$1" in
	copilot) echo copilot ;; claude) echo claude ;; codex) echo codex ;;
	gemini) echo gemini ;; openclaw) echo openclaw ;;
	esac
}

agent_installed() {
	local user=$1 bin
	bin=$(agent_bin "$2")
	as_user "$user" bash -c 'command -v "$1" >/dev/null 2>&1' _ "$bin"
}

node_ok() {
	command -v node >/dev/null 2>&1 || return 1
	local major
	major=$(node -p 'process.versions.node.split(".")[0]' 2>/dev/null) || return 1
	[ "$major" -ge 22 ]
}

install_node() {
	node_ok && return 0
	local arch tarball sums dir
	case "$(uname -m)" in
	x86_64) arch=x64 ;; aarch64 | arm64) arch=arm64 ;;
	*) die "unsupported architecture $(uname -m) for Node.js" ;;
	esac
	log "installing Node.js $NODE_MAJOR.x from nodejs.org"
	dir=$(mktemp -d)
	sums=$(curl -fsSL "https://nodejs.org/dist/latest-v$NODE_MAJOR.x/SHASUMS256.txt")
	tarball=$(awk -v s="-linux-$arch.tar.gz" 'index($2, s) && $2 ~ /^node-v[0-9.]+-linux-/ {print $2; exit}' <<<"$sums")
	[ -n "$tarball" ] || die "could not resolve the Node.js release tarball"
	curl -fsSL -o "$dir/$tarball" "https://nodejs.org/dist/latest-v$NODE_MAJOR.x/$tarball"
	(cd "$dir" && grep " $tarball\$" <<<"$sums" | sha256sum -c --quiet -) || die "Node.js checksum mismatch"
	(umask 022 && tar -xzf "$dir/$tarball" -C /usr/local --strip-components=1 --no-same-owner)
	rm -rf "$dir"
	node --version
}

git_ok() { command -v git >/dev/null 2>&1; }

# install_packages installs distribution packages with the guest's package
# manager, under a 022 umask so every user can run them.
install_packages() {
	if command -v apt-get >/dev/null 2>&1; then
		(
			umask 022
			export DEBIAN_FRONTEND=noninteractive
			apt-get -o DPkg::Lock::Timeout=300 update -qq || true
			apt-get -o DPkg::Lock::Timeout=300 install -y -qq --no-install-recommends "$@"
		)
	elif command -v dnf >/dev/null 2>&1; then
		(umask 022 && dnf install -y -q "$@")
	elif command -v yum >/dev/null 2>&1; then
		(umask 022 && yum install -y -q "$@")
	elif command -v apk >/dev/null 2>&1; then
		(umask 022 && apk add --no-cache "$@")
	elif command -v zypper >/dev/null 2>&1; then
		(umask 022 && zypper --non-interactive install "$@")
	else
		echo "kube-vm-agent: warning: no supported package manager (apt-get, dnf, yum, apk or zypper) found" >&2
		return 1
	fi
}

# package_hosts lists the hosts the package manager downloads from, so a
# failed install can name the domains the egress policy must allow.
package_hosts() {
	local hosts
	hosts=$(cat /etc/apt/sources.list /etc/apt/sources.list.d/*.list /etc/apt/sources.list.d/*.sources \
		/etc/apk/repositories /etc/yum.repos.d/*.repo /etc/zypp/repos.d/*.repo 2>/dev/null |
		grep -v '^[[:space:]]*#' | grep -oE 'https?://[A-Za-z0-9.-]+' | sed -E 's#^https?://##' | sort -u | paste -sd ' ' -) || true
	[ -z "$hosts" ] || echo " ($hosts)"
}

# install_tools installs git, which repository clones and the agents use, and
# curl when the image lacks them.
install_tools() {
	local packages=()
	git_ok || packages+=(git)
	command -v curl >/dev/null 2>&1 || packages+=(curl)
	[ ${#packages[@]} -gt 0 ] || return 0
	log "installing ${packages[*]} with the guest package manager"
	install_packages "${packages[@]}" ca-certificates && return 0
	echo "kube-vm-agent: warning: installing ${packages[*]} failed; allow the package mirrors$(package_hosts) in the egress policy or add the packages to the image" >&2
}

# check_git reports the git version; git is required to clone a repository.
check_git() {
	local need=$1 mode=$2
	if git_ok; then
		echo "git installed $(git --version 2>/dev/null | awk '{print $3}')"
	elif [ "$need" != required ]; then
		echo "kube-vm-agent: warning: git is not installed, so the agents cannot use git" >&2
	elif [ "$mode" = never ]; then
		die "git is required to clone the repository but is not installed and install=never; add git to the image or use install missing"
	else
		die "git is required to clone the repository but could not be installed; allow the package mirrors$(package_hosts) in the egress policy or add git to the image"
	fi
}

npm_package() {
	case "$1" in
	copilot) echo @github/copilot ;; claude) echo @anthropic-ai/claude-code ;;
	codex) echo @openai/codex ;; gemini) echo @google/gemini-cli ;;
	openclaw) echo openclaw@latest ;;
	esac
}

# share_install makes a root-owned global npm package readable by every user,
# repairing installs made under a restrictive umask.
share_install() {
	local root pkg dir
	root=$(npm root -g) || return 0
	pkg=$(npm_package "$1")
	dir="$root/${pkg%@latest}"
	[ -d "$dir" ] || return 0
	chmod go+rx "$root" "$(dirname "$dir")"
	chmod -R go+rX "$dir"
}

# install_agent installs the agent's official npm package into npm's global
# prefix (/usr/local in the kube-vm agentic image). The helper's umask 077
# would make the package unreadable by the SSH user, so npm runs with 022.
# --force replaces an older copy, including a standalone binary that another
# installer left at the same path.
install_agent() {
	local pkg
	pkg=$(npm_package "$2")
	install_node
	log "installing $pkg"
	(umask 022 && npm install -g --force --no-fund --no-audit "$pkg")
	share_install "$2"
}

# installed_report explains where an install went when the SSH user cannot
# run it, and warns when an older copy earlier on PATH shadows a new install.
installed_report() {
	local user=$1 agent=$2 installed=$3 bin prefix found
	bin=$(agent_bin "$agent")
	prefix=$(npm prefix -g 2>/dev/null || true)
	found=$(as_user "$user" bash -c 'command -v "$1"' _ "$bin" 2>/dev/null || true)
	if [ -z "$found" ]; then
		if [ -n "$prefix" ] && [ -e "$prefix/bin/$bin" ]; then
			die "$agent was installed at $prefix/bin/$bin, but $user cannot run $bin from PATH $(user_path "$user")"
		fi
		die "$agent installation did not produce $bin on $user's PATH $(user_path "$user")"
	fi
	if [ "$installed" = 1 ] && [ -n "$prefix" ] && [ -e "$prefix/bin/$bin" ] && [ "$found" != "$prefix/bin/$bin" ]; then
		echo "kube-vm-agent: warning: $user runs $found, which shadows the npm install at $prefix/bin/$bin; remove it to use the new version" >&2
	fi
}

cmd_check() {
	local user=${1:?user} agent bin version
	shift
	for agent in "$@"; do
		valid_agent "$agent" || die "unknown agent $agent"
		bin=$(agent_bin "$agent")
		if agent_installed "$user" "$agent"; then
			version=$(as_user "$user" "$bin" --version 2>/dev/null | head -n1 || true)
			echo "$agent installed ${version:-unknown}"
		else
			echo "$agent missing"
		fi
	done
}

cmd_install() {
	require_root install
	local user=${1:?user} mode=${2:?mode} git=optional agent installed
	shift 2
	if [ "${1:-}" = --require-git ]; then
		git=required
		shift
	fi
	valid_user "$user" || die "unknown user"
	case "$mode" in
	never) ;;
	missing | always) install_tools ;;
	*) die "invalid install mode" ;;
	esac
	command -v curl >/dev/null 2>&1 || die "curl is required in the guest image"
	check_git "$git" "$mode"
	for agent in "$@"; do
		valid_agent "$agent" || die "unknown agent $agent"
		installed=0
		case "$mode" in
		never) agent_installed "$user" "$agent" || die "$agent is not installed and install=never" ;;
		missing)
			if agent_installed "$user" "$agent"; then
				log "$agent already installed"
			else
				install_agent "$user" "$agent"
				installed=1
			fi
			;;
		always)
			install_agent "$user" "$agent"
			installed=1
			;;
		esac
		installed_report "$user" "$agent" "$installed"
	done
	cmd_check "$user" "$@"
}

cmd_setup() {
	require_root setup
	local user=${1:?user} home
	valid_user "$user" || die "unknown user"
	home=$(user_home "$user")
	install -d -m 0755 -o root -g root "$ETC_DIR"
	install -d -m 0700 -o "$user" -g "$(id -gn "$user")" "$home/.kube-vm-agent" "$home/.kube-vm-agent/runs"
	if [ -r /proc/sys/kernel/core_pattern ] && [ "$(head -c1 /proc/sys/kernel/core_pattern)" = "|" ]; then
		log "disabling piped core dumps so secrets cannot leave memory"
		echo core >/proc/sys/kernel/core_pattern || true
	fi
	if [ -n "$(tail -n +2 /proc/swaps 2>/dev/null)" ]; then
		log "disabling guest swap so secrets stay in RAM"
		swapoff -a || true
	fi
	echo "uid=$(id -u "$user") gid=$(id -g "$user") home=$home"
}

is_mounted() { awk -v p="$1" '$5 == p { found = 1 } END { exit !found }' /proc/self/mountinfo; }

cmd_wipe() {
	require_root wipe
	local f i
	for f in "${SECRET_FILES[@]}"; do
		for i in $(seq 1 32); do
			is_mounted "$f" || break
			umount "$f" 2>/dev/null || umount -l "$f"
		done
		if [ -f "$f" ]; then
			shred -u "$f" 2>/dev/null || rm -f "$f"
		fi
	done
	echo wiped
}

# inject-stdin <user> <secrets.sh|secrets.env> writes stdin to the tmpfs.
cmd_inject_stdin() {
	require_root inject-stdin
	local user=${1:?user} name=${2:?name} tmp
	valid_user "$user" || die "unknown user"
	case "$name" in secrets.sh | secrets.env) ;; *) die "invalid secret file" ;; esac
	[ "$(stat -f -c %T "$RUN_DIR")" = tmpfs ] || die "$RUN_DIR is not a tmpfs"
	tmp=$(mktemp "$RUN_DIR/.inject.XXXXXX")
	cat >"$tmp"
	chown "$user:$(id -gn "$user")" "$tmp"
	chmod 0400 "$tmp"
	mv -f "$tmp" "$RUN_DIR/$name"
	echo "injected $name"
}

has_systemd() { [ -d /run/systemd/system ] && command -v systemctl >/dev/null 2>&1; }

env_files() {
	local f
	for f in "$RUN_DIR/secrets.env" "$ETC_DIR/secrets.env"; do
		echo "EnvironmentFile=-$f"
	done
}

cmd_start() {
	require_root start
	local user=${1:?user} agent unit
	shift
	valid_user "$user" || die "unknown user"
	for agent in "$@"; do
		[ "$agent" = openclaw ] || continue
		as_user "$user" bash -c 'openclaw config set gateway.mode local >/dev/null 2>&1 || true'
		if has_systemd; then
			unit=/run/systemd/system/kube-vm-openclaw-gateway.service
			cat >"$unit" <<EOF
[Unit]
Description=OpenClaw gateway (kube-vm agentic)
After=network-online.target

[Service]
User=$user
Environment=HOME=$(user_home "$user")
Environment=PATH=$(user_home "$user")/.local/bin:/usr/local/bin:/usr/bin:/bin
$(env_files)
ExecStart=/usr/bin/env openclaw gateway --port $OPENCLAW_PORT --bind loopback
Restart=on-failure
RestartSec=5
NoNewPrivileges=yes

[Install]
WantedBy=multi-user.target
EOF
			systemctl daemon-reload
			systemctl restart kube-vm-openclaw-gateway.service
			log "started kube-vm-openclaw-gateway.service"
		else
			pkill -u "$user" -f 'openclaw gateway' 2>/dev/null || true
			as_user "$user" setsid bash -c 'for f in /run/kube-vm-agent/secrets.sh /etc/kube-vm-agent/secrets.sh; do [ -r "$f" ] && . "$f"; done; exec openclaw gateway --port '"$OPENCLAW_PORT"' --bind loopback' \
				</dev/null >>"$(user_home "$user")/.kube-vm-agent/openclaw-gateway.log" 2>&1 &
			log "started OpenClaw gateway without systemd"
		fi
	done
	echo started
}

load_secrets() {
	local f
	for f in "$RUN_DIR/secrets.sh" "$ETC_DIR/secrets.sh"; do
		if [ -r "$f" ] && [ -s "$f" ]; then
			set -a
			# shellcheck disable=SC1090
			. "$f"
			set +a
			return 0
		fi
	done
	echo "kube-vm-agent: warning: no injected secrets found" >&2
}

valid_id() { [[ "$1" =~ ^[A-Za-z0-9_-]{1,64}$ ]]; }

# run <agent> --id ID [--timeout SEC] [--continue] [--model M] [--workdir DIR]
# reads the prompt from stdin and streams merged output.
cmd_run() {
	local agent=${1:?agent} id="" timeout=1800 cont=0 model="" workdir="$HOME" prompt state
	shift
	valid_agent "$agent" || die "unknown agent"
	while [ $# -gt 0 ]; do
		case "$1" in
		--id) id=$2; shift 2 ;;
		--timeout) timeout=$2; shift 2 ;;
		--continue) cont=1; shift ;;
		--model) model=$2; shift 2 ;;
		--workdir) workdir=$2; shift 2 ;;
		*) die "unknown run flag $1" ;;
		esac
	done
	valid_id "$id" || die "invalid run id"
	[[ "$timeout" =~ ^[0-9]{1,6}$ ]] || die "invalid timeout"
	[ -z "$model" ] || [[ "$model" =~ ^[A-Za-z0-9._:/-]{1,100}$ ]] || die "invalid model"
	prompt=$(cat)
	[ -n "$prompt" ] || die "empty prompt"
	state="$HOME/.kube-vm-agent/runs"
	mkdir -p "$state"
	[ -d "$workdir" ] || workdir="$HOME"
	cd "$workdir"
	load_secrets
	# Output is piped, not a terminal, so agents run headless: every permission
	# is granted up front (the VM is the sandbox) and nothing waits for an
	# answer. Colour stays enabled where an agent can emit it on a pipe; the
	# web UI renders ANSI colour.
	export KUBE_VM_AGENT_RUN_ID="$id" CI=1 TERM=xterm-256color COLORTERM=truecolor
	unset NO_COLOR
	local -a cmd
	case "$agent" in
	copilot)
		# --allow-all also grants path and URL access; with tools alone,
		# copilot -p denies them because no one can answer the prompt.
		cmd=(copilot -p "$prompt" --allow-all --no-ask-user)
		if [ "$cont" = 1 ]; then cmd+=(--continue); fi
		if [ -n "$model" ]; then cmd+=(--model "$model"); fi
		;;
	claude)
		if [ "$(id -u)" -eq 0 ]; then export IS_SANDBOX=1; fi
		cmd=(claude -p "$prompt" --dangerously-skip-permissions)
		if [ "$cont" = 1 ]; then cmd+=(--continue); fi
		if [ -n "$model" ]; then cmd+=(--model "$model"); fi
		;;
	codex)
		if [ -z "${CODEX_API_KEY:-}" ] && [ -n "${OPENAI_API_KEY:-}" ]; then export CODEX_API_KEY="$OPENAI_API_KEY"; fi
		if [ "$cont" = 1 ]; then
			cmd=(codex exec --color always resume --last --skip-git-repo-check --dangerously-bypass-approvals-and-sandbox)
		else
			cmd=(codex exec --color always --skip-git-repo-check --dangerously-bypass-approvals-and-sandbox)
		fi
		if [ -n "$model" ]; then cmd+=(--model "$model"); fi
		cmd+=("$prompt")
		;;
	gemini)
		# --skip-trust keeps --yolo: in an untrusted folder Gemini falls back to
		# asking for approval, which a headless run cannot give.
		cmd=(gemini -p "$prompt" --yolo --skip-trust)
		if [ -n "$model" ]; then cmd+=(--model "$model"); fi
		;;
	openclaw)
		local session=kube-vm
		if [ "$cont" != 1 ]; then session="kube-vm-$id"; fi
		cmd=(openclaw agent --local --session-id "$session" --message "$prompt")
		;;
	esac
	# A new session makes the agent and its children one process group that
	# "cancel" can signal; timeout bounds runaway prompts.
	setsid bash -c 'echo $$ >"$1"; shift; exec timeout --kill-after=10 "$@"' _ "$state/$id.pid" "${timeout}s" "${cmd[@]}" </dev/null 2>&1 &
	local child=$! status=0
	wait "$child" || status=$?
	rm -f "$state/$id.pid"
	if [ "$status" -eq 124 ]; then echo "kube-vm-agent: prompt timed out after ${timeout}s" >&2; fi
	exit "$status"
}

# models <agent> reports the models the installed agent lists and those its
# provider API offers to the injected key. Each record is one line: "cli STATUS
# B64" for the agent's own list, "api PROVIDER STATUS B64" for a provider
# response. The host parses, filters and redacts the records.
cmd_models() {
	local agent=${1:?agent} tmp status=0
	valid_agent "$agent" || die "unknown agent"
	mkdir -p "$HOME/.kube-vm-agent"
	tmp=$(mktemp -d "$HOME/.kube-vm-agent/models.XXXXXX")
	# shellcheck disable=SC2064
	trap "rm -rf '$tmp'" EXIT
	load_secrets 2>/dev/null
	export CI=1 NO_COLOR=1 TERM=dumb
	case "$agent" in
	copilot) timeout 30 copilot help config >"$tmp/cli" 2>&1 </dev/null || status=$? ;;
	claude) timeout 30 claude --help >"$tmp/cli" 2>&1 </dev/null || status=$? ;;
	codex) timeout 30 codex debug models --bundled >"$tmp/cli" 2>"$tmp/cli.err" </dev/null || status=$? ;;
	gemini) timeout 30 gemini models list -o json >"$tmp/cli" 2>"$tmp/cli.err" </dev/null || status=$? ;;
	openclaw) status=0; : >"$tmp/cli" ;;
	esac
	if [ "$status" -ne 0 ] && [ -s "$tmp/cli.err" ]; then cat "$tmp/cli.err" >>"$tmp/cli"; fi
	printf 'cli %s %s\n' "$status" "$(base64 -w0 <"$tmp/cli")"
	local key
	case "$agent" in
	copilot)
		key=${COPILOT_GITHUB_TOKEN:-${GH_TOKEN:-${GITHUB_TOKEN:-}}}
		provider_models github-copilot https://api.githubcopilot.com/models "$key" \
			"Authorization: Bearer %s" "Copilot-Integration-Id: copilot-developer-cli" "Accept: application/json"
		;;
	claude)
		if [ -n "${ANTHROPIC_API_KEY:-}" ]; then
			provider_models anthropic 'https://api.anthropic.com/v1/models?limit=1000' "$ANTHROPIC_API_KEY" \
				"x-api-key: %s" "anthropic-version: 2023-06-01"
		else
			provider_models anthropic 'https://api.anthropic.com/v1/models?limit=1000' "${CLAUDE_CODE_OAUTH_TOKEN:-}" \
				"Authorization: Bearer %s" "anthropic-version: 2023-06-01" "anthropic-beta: oauth-2025-04-20"
		fi
		;;
	codex)
		key=${CODEX_API_KEY:-${OPENAI_API_KEY:-}}
		provider_models openai https://api.openai.com/v1/models "$key" "Authorization: Bearer %s"
		;;
	gemini)
		key=${GEMINI_API_KEY:-${GOOGLE_API_KEY:-}}
		provider_models gemini 'https://generativelanguage.googleapis.com/v1beta/models?pageSize=1000' "$key" "x-goog-api-key: %s"
		;;
	esac
}

# provider_models NAME URL KEY HEADER... fetches URL with the headers, where %s
# in a header is replaced by KEY. Headers reach curl as a config file on
# stdin, so the key never appears in argv, the URL or the environment of curl.
provider_models() {
	local name=$1 url=$2 key=$3 code status=0 h
	shift 3
	if [ -z "$key" ]; then
		printf 'api %s nokey\n' "$name"
		return 0
	fi
	if ! [[ "$key" =~ ^[A-Za-z0-9._~+/=:-]{1,4096}$ ]]; then
		printf 'api %s badkey\n' "$name"
		return 0
	fi
	command -v curl >/dev/null 2>&1 || { printf 'api %s nocurl\n' "$name"; return 0; }
	code=$(for h in "$@"; do
		# shellcheck disable=SC2059
		printf 'header = "%s"\n' "$(printf "$h" "$key")"
	done | curl -sS --max-time 20 --max-filesize 16777216 -K - -o "$tmp/api" -w '%{http_code}' -- "$url" 2>"$tmp/api.err") || status=$?
	if [ "$status" -ne 0 ]; then
		printf 'api %s curl-%s %s\n' "$name" "$status" "$(head -c 400 "$tmp/api.err" | base64 -w0)"
		return 0
	fi
	[ -f "$tmp/api" ] || : >"$tmp/api"
	printf 'api %s %s %s\n' "$name" "$code" "$(base64 -w0 <"$tmp/api")"
}

cmd_cancel() {
	local id=${1:?id} pidfile pid i
	valid_id "$id" || die "invalid run id"
	pidfile="$HOME/.kube-vm-agent/runs/$id.pid"
	[ -f "$pidfile" ] || { echo "not running"; return 0; }
	pid=$(cat "$pidfile")
	[[ "$pid" =~ ^[0-9]+$ ]] || die "invalid pid file"
	kill -TERM -- "-$pid" 2>/dev/null || true
	for i in $(seq 1 20); do
		kill -0 -- "-$pid" 2>/dev/null || { echo cancelled; return 0; }
		sleep 0.25
	done
	kill -KILL -- "-$pid" 2>/dev/null || true
	echo killed
}

# github_token prints the injected GitHub token git uses, if any.
github_token() { printf '%s' "${GH_TOKEN:-${GITHUB_TOKEN:-${COPILOT_GITHUB_TOKEN:-}}}"; }

valid_token() { [[ "$1" =~ ^[A-Za-z0-9._~+/=:-]{1,4096}$ ]]; }

# git-credential get|store|erase is the git credential helper that git-setup
# configures. For an HTTPS "get" it answers with the injected GitHub token,
# read from the memory-only secrets file on every request, so the token is
# never written to disk and re-injected keys apply at once. "store" and
# "erase" are ignored.
cmd_git_credential() {
	local action=${1:-} line protocol="" token
	while IFS= read -r line && [ -n "$line" ]; do
		case "$line" in protocol=*) protocol=${line#protocol=} ;; esac
	done
	[ "$action" = get ] && [ "$protocol" = https ] || return 0
	load_secrets 2>/dev/null
	token=$(github_token)
	valid_token "$token" || return 0
	printf 'username=x-access-token\npassword=%s\n' "$token"
}

# git-setup [HOST...] runs as the SSH user. It makes git authenticate to
# https://github.com and each HOST with the injected GitHub token, so agents
# and the terminal can pull and push, and sets the commit identity from the
# token's GitHub account unless one is configured.
cmd_git_setup() {
	local host seen=" " token account login uid name
	if ! git_ok; then
		echo "kube-vm-agent: warning: git is not installed; skipping git credential setup" >&2
		return 0
	fi
	for host in github.com "$@"; do
		[[ "$host" =~ ^[A-Za-z0-9.-]{1,253}(:[0-9]{1,5})?$ ]] || die "invalid git host"
		case "$seen" in *" $host "*) continue ;; esac
		seen+="$host "
		# The empty entry clears helpers from the system config, so none of
		# them (such as credential.helper=store) is handed the token.
		git config --global --unset-all "credential.https://$host.helper" || true
		git config --global --add "credential.https://$host.helper" ""
		git config --global --add "credential.https://$host.helper" "!$RUN_DIR/kube-vm-agent git-credential"
		log "git authenticates to https://$host with the injected GitHub token"
	done
	if [ -n "$(git config --global --get user.email || true)" ]; then
		log "git identity: $(git config --global --get user.name || true) <$(git config --global --get user.email)>"
		return 0
	fi
	load_secrets 2>/dev/null
	token=$(github_token)
	if [ -z "$token" ]; then
		echo "kube-vm-agent: warning: no GitHub token is bound (GH_TOKEN, GITHUB_TOKEN or COPILOT_GITHUB_TOKEN); git can only pull public repositories" >&2
		return 0
	fi
	if ! valid_token "$token" || ! command -v curl >/dev/null 2>&1 ||
		! account=$(printf 'header = "Authorization: token %s"\nheader = "Accept: application/vnd.github+json"\nheader = "User-Agent: kube-vm-agent"\n' "$token" |
			curl -fsS --max-time 15 --max-filesize 1048576 -K - https://api.github.com/user 2>/dev/null); then
		echo "kube-vm-agent: warning: could not read the GitHub account of the token (allow api.github.com); set user.name and user.email with git config before committing" >&2
		return 0
	fi
	login=$(grep -oE '"login": *"[^"]*"' <<<"$account" | head -n1 | sed -E 's/^"login": *"(.*)"$/\1/' || true)
	uid=$(grep -oE '"id": *[0-9]+' <<<"$account" | head -n1 | grep -oE '[0-9]+$' || true)
	name=$(grep -oE '"name": *(null|"[^"]*")' <<<"$account" | head -n1 | sed -E 's/^"name": *"?//; s/"$//' || true)
	if ! [[ "$login" =~ ^[A-Za-z0-9-]{1,39}$ ]] || ! [[ "$uid" =~ ^[0-9]{1,20}$ ]]; then
		echo "kube-vm-agent: warning: the GitHub account of the token has no user login; set user.name and user.email with git config before committing" >&2
		return 0
	fi
	if [ "$name" = null ] || ! [[ "$name" =~ ^[^[:cntrl:]\"\\]{1,100}$ ]]; then name=$login; fi
	git config --global user.name "$name"
	git config --global user.email "$uid+$login@users.noreply.github.com"
	log "git identity: $name <$uid+$login@users.noreply.github.com> (GitHub account of the token)"
}

# clone <https-url> <dir> clones with the injected GitHub token supplied by the
# git-credential helper, so tokens never appear in argv or .git/config.
cmd_clone() {
	local url=${1:?url} dir=${2:?dir}
	[[ "$url" =~ ^https://[A-Za-z0-9.-]+(:[0-9]+)?/[A-Za-z0-9._~/%+-]+$ ]] || die "repository must be an https URL"
	git_ok || die "git is not installed in the guest; add git to the image or create the session with install missing"
	if [ -d "$dir/.git" ]; then
		log "repository already present at $dir"
		return 0
	fi
	mkdir -p "$(dirname "$dir")"
	git -c credential.helper= -c "credential.helper=!$RUN_DIR/kube-vm-agent git-credential" \
		clone --progress "$url" "$dir" 2>&1
}

main() {
	local command=${1:-}
	if [ $# -gt 0 ]; then shift; fi
	case "$command" in
	check) cmd_check "$@" ;;
	install) cmd_install "$@" ;;
	setup) cmd_setup "$@" ;;
	wipe) cmd_wipe ;;
	inject-stdin) cmd_inject_stdin "$@" ;;
	start) cmd_start "$@" ;;
	run) cmd_run "$@" ;;
	models) cmd_models "$@" ;;
	cancel) cmd_cancel "$@" ;;
	clone) cmd_clone "$@" ;;
	git-setup) cmd_git_setup "$@" ;;
	git-credential) cmd_git_credential "$@" ;;
	version) echo "kube-vm-agent 4" ;;
	*) die "usage: kube-vm-agent check|install|setup|wipe|inject-stdin|start|run|models|cancel|clone|git-setup|git-credential" ;;
	esac
}

main "$@"
