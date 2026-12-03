# Agentic VMs

An agentic session is a kube-vm VM provisioned with coding agents ready to run:
GitHub Copilot CLI, Claude Code, OpenAI Codex, Gemini CLI and OpenClaw. The
daemon holds API keys in an encrypted vault, injects them before the agents
start, relays prompts over SSH, restricts outbound traffic to allowed domains
and records every interaction in a timestamped, hash-chained audit log.

Use it from `kubevmctl agent …` or **Provision → Agentic** in the web UI.

![Agentic overview](images/agentic/01-overview.png)

## How it works

1. **Vault.** Store API keys with `kubevmctl agent secret set` or the
   **Vault** tab. Values are sealed with AES-256-GCM in `vault.json`; only
   names, target environment variables and fingerprints are ever returned.
2. **Create.** The daemon starts a VM from a library base disk (ideally the
   [agentic image](#build-the-agentic-image)) with a generated SSH key and NAT
   networking. If you set an egress policy, the VM's interface is attached to
   the egress filter before the guest runs.
3. **Provision.** Over SSH (the host key is pinned on first use or checked
   against `--host-key`) the daemon uploads the guest helper to the
   `/run/kube-vm-agent` tmpfs, installs missing agents, clones an optional
   repository, injects keys and starts agent services (the OpenClaw gateway).
4. **Prompt.** Prompts run as the SSH user through the helper. Output is
   streamed live, stored per prompt and redacted of injected key values.
5. **Audit.** Every vault change, session change, injection, prompt, output
   summary, cancellation, shell open and egress change is appended to
   `audit.jsonl` with a UTC timestamp, actor and SHA-256 chain hash.

![Create session](images/agentic/02-create.png)

## Key injection

Keys reach the guest in memory only, before any agent starts. Choose a
transport per session:

| Transport | Mechanism | Notes |
| --- | --- | --- |
| `auto` (default) | kube-vm-init vsock memory files, with SSH tmpfs as a fallback | The fallback is audited as `secrets.transport_fallback`. |
| `vsock` | kube-vm-init receives `/etc/kube-vm-agent/secrets.sh` and `secrets.env` over vsock port 1024 as 0400 memory-file bind mounts owned by the agent user | Requires kube-vm-init in the guest. A failure fails the session. |
| `ssh` | The helper writes `secrets.sh`/`secrets.env` at mode 0400 to the `/run/kube-vm-agent` tmpfs | Works on any image with SSH and a tmpfs. |

`vsock` and `auto` enable vsock and memory protection (`--protect-memory`) on
the VM. Bind a key to a different variable with `--secret NAME=ENV_VAR`.
After rotating a vault key, run `kubevmctl agent inject SESSION` (or
**Re-inject keys**) to replace the guest copies and restart agent services.
The general memory-file mechanism is described in
[Provision guest files & SSH](provisioning.md).

![Vault](images/agentic/08-vault.png)

## Git credentials

To let agents push and pull private repositories, store a GitHub token in the
vault and bind it to `GH_TOKEN`: pick it under **Git credentials** next to
**Clone repository**, or pass `--secret NAME=GH_TOKEN`. Use a fine-grained
personal access token limited to the repositories the agent works on, with
**Contents: read and write** (and **Pull requests: read and write** if agents
should open pull requests through the GitHub API).

During provisioning the helper configures git for the SSH user to ask
`kube-vm-agent git-credential` for `https://github.com` and the cloned
repository's host. The helper answers with `x-access-token` and the first of
`GH_TOKEN`, `GITHUB_TOKEN` or `COPILOT_GITHUB_TOKEN` it finds in the injected
keys. The token is read from memory on every request and never written to
`~/.git-credentials` or the git configuration, so re-injecting a rotated key
takes effect immediately, and the clone, prompt runs and the **Shell** tab
all use it. Other credential helpers (such as a system
`credential.helper store`) are disabled for these hosts.

If `user.email` is not set, commits are attributed to the token's GitHub
account (`ID+login@users.noreply.github.com`), looked up through
`api.github.com`. Copilot's default domains and the `GitHub` preset allow it
and `github.com`; with other agents, add the `GitHub` preset so that git can
reach GitHub. Without a token, public repositories can still be cloned and
pulled, but pushes fail.

## Egress control

The egress filter works at layer 7. iptables redirects the guest's DNS,
HTTP and TLS traffic to host proxies, which allow a connection only when the
DNS name, HTTP `Host` or TLS SNI matches the allowlist. All other forwarded
traffic and guest IPv6 is dropped. `example.com` matches the domain and its
subdomains; `*.example.com` matches subdomains only. Private (RFC1918, CGNAT,
ULA) upstreams are blocked unless `allow_private` is set.

The domains used by the selected agents' model APIs are added
automatically (opt out with `--no-agent-domains`). The domains needed to
install them (`nodejs.org` and `registry.npmjs.org`) and git (the Ubuntu,
Debian and Alpine package mirrors) are allowed temporarily while agents
install, then removed; both changes are audited. Presets: `GitHub`, `Go modules`, `npm`, `PyPI` and
`Ubuntu archive`. Change the policy of a running session with
`kubevmctl agent egress set` or the **Egress** tab. Recent decisions and
counters are shown there and changes are audited.

![Egress](images/agentic/05-egress.png)

The VM `start` action also accepts the filter directly:

```json
{"egress": {"mode": "allowlist", "domains": ["github.com"], "allow_private": false}}
```

## CLI

```bash
# Store keys (read from stdin or --from-file; never echoed).
kubevmctl agent secret set copilot-token --env COPILOT_GITHUB_TOKEN < token.txt
kubevmctl agent secret list

# Provision a VM with Copilot, allowing only GitHub and the Copilot APIs.
kubevmctl agent create review --agent copilot --base-disk agentic.ext4 \
  --secret copilot-token --preset GitHub --repo https://github.com/org/repo \
  --install never --wait

# Run prompts. Ctrl-C once cancels the run in the VM.
kubevmctl agent prompt review "Summarise the open TODOs in this repository"
kubevmctl agent prompt review --continue -f follow-up.md
kubevmctl agent prompt review --detach "Run the test suite"   # prints the ID
kubevmctl agent output review <PROMPT_ID>

# List the models --model accepts, then pick one.
kubevmctl agent models review
kubevmctl agent prompt review --model gpt-6.1-sol "Explain the build"

# Inspect and control.
kubevmctl agent list
kubevmctl agent logs review -f
kubevmctl agent egress get review
kubevmctl agent egress set review --allow proxy.golang.org
kubevmctl agent audit review --verify
kubevmctl agent delete review          # the audit trail is kept
```

`kubevmctl agent catalog` lists the agents, the variables they read and the
presets. `create` also accepts `--template`, `--payload-file`,
`--guest-config`, `--mem`, `--cpu`, `--ssh-user`, `--workdir`, `--transport`,
`--egress-mode open` and `--allow-private`. A
[guest configuration](running.md#guest-configuration-over-vsock) (from the
template or `--guest-config`) may set the hostname, DNS, root and
entrypoints; the session's NAT interface must stay on DHCP.

## Prompt runs

Prompts run headless: no one can answer a permission prompt, so the VM is the
sandbox and each agent is started with its permission checks granted up
front:

| Agent | Command |
| --- | --- |
| Copilot | `copilot -p PROMPT --allow-all --no-ask-user` (tools, paths and URLs) |
| Claude Code | `claude -p PROMPT --dangerously-skip-permissions` |
| Codex | `codex exec --color always --skip-git-repo-check --dangerously-bypass-approvals-and-sandbox PROMPT` |
| Gemini CLI | `gemini -p PROMPT --yolo --skip-trust` (without `--skip-trust`, Gemini ignores `--yolo` in untrusted folders) |
| OpenClaw | `openclaw agent --local --session-id ID --message PROMPT` |

Runs set `TERM=xterm-256color` and `COLORTERM=truecolor` and unset
`NO_COLOR`, and the web UI renders ANSI colour. Output is piped rather than
sent to a terminal, so only agents that colour piped output (such as Codex,
with `--color always`) are coloured; Copilot and Claude Code print plain text.
For the full interactive interface, run the agent in the **Shell** tab.
Injected key values are redacted even when colour or other escape sequences
split them.

## Models

`kubevmctl agent models SESSION [--agent A] [--refresh] [--json]` and the
**Model** field of the prompt composer list the models a ready session's
agent can be prompted with. The list merges two sources, and each is reported
separately with its count or the reason it failed:

- **agent**: what the installed CLI reports, offline. Copilot lists the
  values of its `model` setting (`copilot help config`), Codex its bundled
  catalog (`codex debug models --bundled`), Gemini `gemini models list`, and
  Claude Code the aliases named in `claude --help` (`fable`, `opus`,
  `sonnet`).
- **provider**: what the provider's model API offers to the session's
  injected key, online. The guest calls `api.githubcopilot.com/models`,
  `api.anthropic.com/v1/models`, `api.openai.com/v1/models` or
  `generativelanguage.googleapis.com/v1beta/models` with `curl`, so the
  request passes the egress filter; the agents' default runtime domains
  already allow these hosts. The key reaches `curl` on stdin, never in argv.
  Provider lists are filtered to models the agent can use (for example, no
  embedding or audio models).

The host strips control characters and injected key values from the result
and keeps only IDs that `--model` accepts. Lists are cached per session and
agent for ten minutes and dropped when keys are re-injected; `--refresh` (or
the refresh button) fetches them again. Each fetch is audited as
`models.listed` with the per-source counts. The list is advisory: a model
that is not listed is still sent, with a warning in the CLI and a hint in the
web UI, because a list can be incomplete (for example, Claude Code also
accepts full model names). OpenClaw uses its configured model, so it has no
list and the field is disabled.

Provider listing is best effort. Some keys cannot list models (for example,
a token the Copilot API rejects); the source then shows the HTTP status and
the provider's message, and the agent's own list is still shown.

## Web UI

**Provision → Agentic** lists the sessions and vault keys. A session has these
tabs:

- **Prompts**: a prompt composer (agent, model, continue, timeout) with live
  streamed output, history, cancel and re-run. The model field suggests the
  listed models (see [Models](#models)).
- **Shell**: an interactive shell as the agent user. It answers the
  colour queries (OSC 4, 10, 11 and 12) agents' interactive interfaces send
  to choose their theme.
- **Provisioning**: each step with its duration in milliseconds, and the
  live provisioning log.
- **Egress**: the policy, counters and recent decisions.
- **Audit**: the session's events, with chain verification.

![Prompts](images/agentic/03-prompts.png)
![Provisioning](images/agentic/04-provisioning.png)
![Audit](images/agentic/06-audit.png)
![Failed session](images/agentic/07-failed.png)

## Build the agentic image

`Dockerfiles/agentic` (also offered as a builder preset) builds an Ubuntu 24.04
systemd image with OpenSSH, git, Node.js 24 (checksum-verified) and the agents
installed from their official npm packages. The image has:

- an `ubuntu` user with key-only SSH and passwordless sudo;
- no password logins and no root SSH;
- `/etc/kube-vm-agent` ready for memory files.

```bash
docker build -f Dockerfiles/agentic -t kube-vm-agentic Dockerfiles
docker build -f Dockerfiles/agentic --build-arg AGENTS="copilot claude" -t kube-vm-agentic Dockerfiles
```

Convert the image to a disk with the builder ([Build & sign images](images.md)).
Then create sessions with `--install never`. With other images, the helper
installs git, Node.js and the missing agents over the egress allowlist.

Unless `--install never` is set, the helper installs git (and curl) with the
guest's package manager (`apt-get`, `dnf`, `yum`, `apk` or `zypper`) when the
image lacks them. The install phase shows the git version. Git is required
when the session clones a repository (`--repo`): if it is missing and cannot
be installed, provisioning stops at the install step and the error names the
package mirrors the guest uses, so you can allow them (other distributions'
mirrors are not added automatically) or add git to the image. Without a
repository, a missing git is only a warning.

`--install missing` (the default) keeps agents that the SSH user can already
run; `--install always` reinstalls them. The helper installs into npm's
global prefix with `npm install -g --force` and a `022` umask, so it replaces
an older copy (including a standalone binary at the same path, such as one
left by the Copilot install script) and the SSH user can read the result. If
an older copy elsewhere on the user's `PATH` (for example `~/.local/bin`)
still shadows the new install, the provisioning log shows a warning naming
both paths. When the user still cannot run an agent, the error says where it
was installed and which `PATH` was searched.

## Re-creating a session

Session names map to VM uids (`agent-NAME`). Creating a session whose earlier
attempt **failed** replaces it: the failed session's VM is stopped and
deleted, its logs are removed and `session.deleted` is audited with the
reason. A session in any other state keeps its name; the error names its ID
and state and suggests `kubevmctl agent delete NAME`. A VM named `agent-NAME`
that no session owns is never removed automatically; the error shows its
state and the `kubevmctl stop`/`kubevmctl delete` commands to remove it.

If the daemon exits without stopping a VM, the VM's vsock socket is left
beside the control socket. Starting a VM with that uid again removes the
stale socket. Earlier disk overlays in `vms/<uid>/` are kept and a new
overlay is chosen, so a leftover directory does not block the VM; a path that
exists but is not a directory is reported with the path to remove.

## HTTP API

All endpoints require the web token. They return `503` when no token or store
is configured and are never reachable through read-only console share links.
Bodies are strict JSON.

| Method & path | Purpose |
| --- | --- |
| `GET /api/v1/agentic` | Catalog, presets, sessions and vault metadata |
| `GET, POST, DELETE /api/v1/agentic/secrets` | List, put (`name`, `env`, `description`, `value`) or delete (`?name=`) keys |
| `GET, POST, DELETE /api/v1/agentic/sessions` | List or get (`?id=`), create, or delete sessions |
| `POST /api/v1/agentic/sessions/inject?id=` | Re-inject keys |
| `GET /api/v1/agentic/sessions/log?id=&offset=` | Provisioning log |
| `GET, PUT /api/v1/agentic/sessions/egress?id=` | Read or replace the egress policy |
| `GET /api/v1/agentic/sessions/models?id=&agent=&refresh=1` | Models for an agent, with per-source status |
| `POST /api/v1/agentic/sessions/shell?id=&cols=&rows=` | Open a shell, then use `/api/v1/agentic/shell/{poll,input,close}` |
| `POST, DELETE /api/v1/agentic/prompts` | Submit a prompt, or cancel one (`?session=&id=`) |
| `GET /api/v1/agentic/prompts/stream?session=&id=&offset=` | Prompt output from an offset |
| `GET /api/v1/agentic/audit`, `GET /api/v1/agentic/audit/verify` | Audit events and chain verification |

The control socket exposes the same operations through the `agent` action
(`{"op": "session.create", …}`), which `kubevmctl agent` uses.

## Storage and limitations

State lives in an `agentic/` directory beside the saved configurations (under
`--vm-dir`, or beside the socket):

- `vault.key` and `vault.json`
- `sessions.json`
- `audit.jsonl`
- per-session logs, with every file mode 0600

Limitations:

- **The vault key is stored on disk next to the vault.** Protect the directory
  and its backups as secrets.
- **Egress filtering is by hostname only.** An agent can still send data to
  any allowed domain, including through DNS names under it.
- **Actors are not authenticated on the control socket.** The control-socket
  actor is reported by the client. Web actors are `web:<remote address>`.
- **Agents' headless flags may change.** They follow each agent's documented
  CLI and can change between agent releases.
