# Files, ports and environment variables

## Ports

| Port | Reachable from | Serves |
|---|---|---|
| 80/tcp | home network | The page, `ai.local/v1`, `ai.local/api` (Ollama's API), `ai.local/mcp` (when the agent may bind it) |
| 443/tcp | home network | The same over HTTPS, on machines holding the house key, for devices that trust the house root (`jag https root`) |
| 7373/tcp | home network | The same, always; plus identity and join requests between machines |
| 7374/tcp | approved machines | Mutual TLS between agents |
| 5353/udp | home network | mDNS (shared with Avahi or mDNSResponder) |

AI runtimes the agent looks for on its own machine: Ollama 11434, LM Studio 1234, llama.cpp 8080, vLLM 8000, plus the ports in `runtimes.json`.

## The state directory

`~/.config/jaggery` on Linux, `~/Library/Application Support/jaggery` on macOS, or `$JAGGERY_STATE_DIR`. Owned by the user the agent runs as. Uninstalling keeps it; deleting it makes the machine new to the house.

| Path | What | You edit it? |
|---|---|---|
| `identity.json` | This machine's id, name and Ed25519 key pair | No. Keep it private. |
| `peers.json` | Machines this one knows, approved or pending, with pinned keys | No: `jag approve`, `jag forget` |
| `house.json` | The house's signed lists of trusted machines | No |
| `invite.json` | The one pending invite code, while it lasts | No |
| `models.json`, `approvals.json` | Models seen, and the house-wide approvals | No: `jag models approve` |
| `tools.json` | Apps seen on the network, for the page's alerts | No |
| `shares.json` | Folders this machine lends | No: `jag share` |
| `agents.json` | Agents added on this machine, and what each file asked for when added | No: `jag agent` |
| `mcp.json` | MCP servers added on this machine, with the tool list kept when each was added | No: `jag mcp` |
| `mcp-<name>.headers` | A server's headers, such as an API key, readable only by you | No: `jag mcp add` |
| `apps.json` | Apps and links added to the page from this machine, and the names given to its apps | No: `jag apps` |
| `found-apps.json` | Known apps the last look found on this machine, and when it looked | No: `jag apps refresh` |
| `chat-threads/`, `chat-settings.json`, `chat-home.json` | The house chat's threads, each with its summary, one file each; the model new threads start with and what was learnt about each model's tokens; and that the chat lives here. (`chat-conversation.json`, the one conversation from before threads, becomes the first thread on the first start.) | No: the Chat tab, `jag chat` |
| `chat/` | The house chat's `memory.md` and saved chats; the one folder here that can be lent | **Yes**: [how-to](../how-to/house-chat.md#the-chat-folder) |
| `files/` | Shared-folder access log, a file per day (30 days) | No: `jag files log` |
| `activity/` | Model requests, a file per day (30 days) | No: `jag activity` |
| `agent-log/` | Agents' calls to MCP servers, a file per day (30 days): tool names and sizes, not what was sent | No: `jag agent log` |
| `runtimes.json` | AI runtimes on ports other than their defaults | **Yes**: [how-to](../how-to/use-ai-local.md#a-runtime-on-another-port) |
| `ai-pause.json` | This machine's AI pause, while it lasts | No: `jag ai pause`, `jag ai resume` |
| `providers.json` | Hosted model providers, caps and groups | **Yes**: [how-to](../how-to/hosted-models.md) |
| `*.key` | Hosted providers' API keys, mode `0600` | **Yes** |
| `hosted-spend.json` | Spend and free allowance used, per provider | No |
| `outbound/` | Every hosted request and reply, word for word (30 days, `0700`) | No: `jag outbound` |
| `update.json` | Update policy and channel | No: `jag update --policy` |
| `update-pending.json`, `update-bad.json`, `update-withdrawn.json` | A build on trial, builds that failed here, builds withdrawn | No |
| `releases/` | Builds kept to pass on to machines without GitHub access | No |
| `github-token` | Optional GitHub token for update checks; raises GitHub's rate limit | Yes, `0600` |
| `https.json` | The house root for HTTPS, and on machines that aren't laptops the house key that signs certificates for `.local` names (`0600`) | No: `jag https status` shows it |
| `https-rotate.json` | Machines forgotten here while they held the house key, so `jag doctor` reminds you to replace it | No: `jag https rotate` clears it |
| `state.json` | The state format's version, for upgrades and rollbacks | No |

Inside each writable share, `.jaggery-versions/` keeps old copies of changed files for 30 days.

## Environment variables

| Variable | Effect |
|---|---|
| `JAGGERY_STATE_DIR` | Use another state directory (tests run many agents on one machine this way) |
| `JAGGERY_GITHUB_TOKEN` (or `GITHUB_TOKEN`) | Token for update checks |
| `JAGGERY_RELEASES_API` | Another release server (tests) |
| `JAGGERY_UPDATE_TIMES` | Update timings in seconds instead of minutes (tests) |
| `JAGGERY_ALLOW_FROM` | More addresses or prefixes the page port answers, comma-separated, beyond private, link-local, on-link and approved machines' addresses (see [security](../security.md#web-pages-and-the-internet)) |
| `JAGGERY_ALLOW_HOSTS` | More host names the page port answers to, beyond IP addresses and local names |
