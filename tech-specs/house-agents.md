# Jaggery: ready-made agents for the house (track M)

**Status: proposed 2026-12-08, with the proposed answer to each decision below; M1 to M5 built.** Each step is one pull request that leaves `beta` working ([working in small steps](../docs/development/README.md#working-in-small-steps)).

**Goal:** a person puts together a model, instructions, skills and tools into one named agent, at a terminal. Every app in the house can then use it as if it were a model on `ai.local`. The files are the ones Claude Code already uses (subagent files and Agent Skills folders), so agents and skills written for it, or shared on the internet, work in the house with little or no change.

**Done when:** on a house where `desktop` runs Ollama with `qwen3:8b` at 8k, and `nas` shares a folder `house`:
- on `nas`, `jag agent add /srv/house/agents/kitchen` adds the agent `kitchen` from a folder holding `agents/kitchen.md` and `skills/meal-plan/SKILL.md`, and says what it can reach;
- an app pointed at `http://ai.local/v1` sees `agent/kitchen` in `/v1/models`, sends a message with `model: "agent/kitchen"`, and gets an answer that follows the `meal-plan` skill and quotes a recipe it read from the `house` share;
- `jag mcp add weather https://mcp.example.com/weather` on `nas`, and `weather` named in the agent's file: the agent answers "do I need a coat tomorrow" by calling the server's read-only `forecast` tool;
- that server's `set_alert` tool, which isn't marked read-only, is not offered until a person runs `jag mcp allow weather set_alert`;
- editing the instructions in `kitchen.md` changes the next answer with no command; adding a server to its `mcpServers` changes nothing until a person runs `jag agent add` again;
- `jag activity` shows each request as the app's, with model `agent/kitchen`; `jag files log` shows the share reads under "agent kitchen"; `jag agent log` shows each MCP call: server, tool, bytes, no content.

## Why this belongs in Jaggery, and where it stops

`ai.local` gives every app in the house the same models. It doesn't give them the same instructions, skills or tools: each app is set up on its own, and most can't be set up with skills at all. An agent on `ai.local` is set up once, by a person, and works from every app that can talk to an OpenAI-style API.

It stops at:
- **No agent builder.** The files are written in an editor, or copied from somewhere else. The page lists agents and what each can reach; it doesn't edit them.
- **No running of MCP servers.** Jaggery connects to servers that already run and answer over HTTP. It doesn't start, install or update local (stdio) servers; that would be managing apps ([ROADMAP.md](../ROADMAP.md)).
- **No agents changing the house.** Agents get the same powers as any MCP client: read the shares, write only where a person made a share writable, and nothing that approves, trusts, shares or adds providers ([decisions.md](decisions.md#agents-and-content-cmdjagmcpgo-internalshares-internalhosted)).
- **No gateway for other apps' MCP servers.** The servers added here are for the house's agents. Re-offering them on `ai.local/mcp`, logged and controlled, is K3, after per-app keys.

A word on words: elsewhere "agent" sometimes means the `jag` program running on a machine. In the docs and on the page, these are "agents" and the program is "Jaggery". The command is `jag agent`.

## How it works

```
app ──POST /v1/chat/completions, model "agent/kitchen"──▶ ai.local (any machine)
                                                            │ routed like a model
                                                            ▼
                                                  nas: the agent's machine
                                                  │ reads kitchen.md and its skills
                                                  │ fits instructions, skills, tools
                                                  │ runs the tool rounds ──▶ ai.local/mcp (shares)
                                                  │                    ──▶ weather (MCP over HTTP)
                                                  └──▶ ai.local, model qwen3:8b ──▶ desktop
```

- **An agent lives on one machine**, the one it was added on. That machine lists it in its inventory, so every machine's `/v1/models` shows it and the router sends its requests there, the way a model on one machine is reached today. If that machine is away, the request fails with the machine's name and the command to check it.
- **The agent's machine runs the tool rounds.** It adds the agent's instructions and skills to the app's messages, offers the agent's tools, calls them, and sends the final answer back to the app, streamed if the app asked for a stream. The model request itself goes through `ai.local` routing like any other, so it can run on any machine that has the model.
- **The files are read for each request**, as the chat reads its Skills files: an edit to the instructions or a skill takes effect at once. What an agent can reach is fixed when it is added (see "What a file may ask for").

## The agent file

A Claude Code subagent file: Markdown with a front matter block, then the instructions.

```markdown
---
name: kitchen
description: Plans meals and answers cooking questions from the house's recipes.
model: qwen3:8b
skills: meal-plan, grocery
mcpServers: weather
tools: read_file, search, mcp__weather__forecast
maxTurns: 4
---
You help the household plan meals. Use the recipes in the house share...
```

| Field | Here |
|---|---|
| `name` | The agent's name, and `agent/<name>` on `ai.local`. Lower case letters, digits and `-`, as Claude Code requires. |
| `description` | Shown in `jag agent list`, on the page, and in `/v1/models`. |
| `model` | A model from `jag models`, or an allowed hosted model. `inherit` or no `model`: an approved model already loaded somewhere in the house (the smallest, if several are), else the smallest approved one. Claude's `sonnet`, `opus` and `haiku` mean nothing in a house; they are treated as no `model`, and `jag agent add` says so. |
| `skills` | Skill names, found in the folder's `skills/`. |
| `mcpServers` | Names of servers added with `jag mcp add`. A server written out in full in the file is not used; `jag agent add` prints the `jag mcp add` command for it. |
| `tools` | Narrows the tools on offer. No `tools`: everything the agent may reach. |
| `disallowedTools` | Removes tools from what is on offer. |
| `maxTurns` | Tool rounds per answer, at most 8. Default 4. |

Other fields Claude Code reads (`permissionMode`, `hooks`, `color`, `memory` and so on) are ignored, and `jag agent add` lists them as "not used here". A file is read with a small front matter reader in the standard library, not a YAML library: `key: value`, a comma-separated list, or a `- item` list under a key. Anything else is refused with the line number.

**Tool names** follow Claude Code: the shares' read-only tools by their own names (`list_shares`, `list_dir`, `read_file`, `search`), `use_skill` (below), and a server's tools as `mcp__<server>__<tool>`. Claude Code's own `Read`, `Grep`, `Glob` and `LS` mean `read_file`, `search` and `list_dir`. `Write`, `Edit` and `MultiEdit` mean `write_file` (below), and `Agent` or `Task` mean `ask_agent`. `Bash`, `WebFetch` and the rest have no equivalent; they are listed as not used.

**What `jag agent add` accepts:** one agent file; a folder with `agents/` and `skills/` (a Claude Code plugin, whose `.claude-plugin/plugin.json` is read only for its name); or a `.claude` folder. Every agent in it is added. A plugin's `.mcp.json` is not used; its servers are printed as `jag mcp add` commands.

## Skills

An **Agent Skills** folder (`agentskills.io`): `skills/<name>/SKILL.md`, with `name` and `description` in front matter, then the instructions. Other files in the folder (references, examples) can be read by the agent with `read_file` only if the folder is in a share; scripts are never run.

**Fitting:** skills get their own share of the context: a quarter of what is left after the instructions, at most 2,000 tokens. Skills go into the instructions whole, in the order the file names them, while they fit: the most reliable way for a small model. A skill that doesn't fit is listed by name and description, and the model fetches it with `use_skill`, a tool the agent's machine answers itself. A model that can't call tools goes without those, and `jag agent add` says which they are. (Built in M3: an earlier draft listed every skill by name once one didn't fit, which gave a small model less than it had room for.)

The house chat landed first. Agents reuse its MCP toolbox, its model list and its fitting of tool results (M3). Each keeps its own rounds: the chat streams as it goes and keeps a conversation, while an agent answers one request.

## MCP servers

```
jag mcp add <name> <url> [--header 'Authorization: Bearer ...']
jag mcp list
jag mcp allow <name> <tool>
jag mcp refresh <name>
jag mcp remove <name>
```

- **Over HTTP only** (streamable HTTP, with the official Go SDK the shares already use). Servers in the house (`http://homeassistant.local:8123/mcp`) and outside it both work.
- **The tool list is fixed when the server is added.** `jag mcp add` lists the server's tools and keeps that list. A tool the server adds later is not offered until a person runs `jag mcp refresh`, which shows what changed. A server can't widen what agents do by changing its list.
- **Read-only by default.** Only tools the server marks read-only (`readOnlyHint`) are offered. A person allows any other tool by name with `jag mcp allow`, which says that anyone on the home network can then make the agent use it, until keys (K1).
- **Headers are kept like a hosted provider's key:** in a file of their own in the state directory, `0600`, refused if others can read it. They are never shown again, and never sent anywhere but that server.
- **Logged** in `jag agent log`, one line per call: time, agent, app, server, tool, bytes each way, how long it took, and whether it failed. Not the arguments or the result: they can be anything, and are often personal. A server outside the house sees what the model sent it; `jag mcp add` says so for any address not on the home network.

## What a file may ask for

The file says what the agent is; a person decides what it can reach.

- `jag agent add` records, per agent, the servers and tools the file asked for at that moment, and prints them. That record is the most the agent can reach.
- After an edit, the file can still narrow its tools or drop a server, and that applies at once. It can't add a server, a tool, or a write tool: a request is served with what was recorded, and `jag agent list` marks the agent "asks for more: run jag agent add <path>".
- This matters because the folder may be in a writable share, where an agent could rewrite it. Instructions and skills there can still be changed by agents; `jag agent add` and the page say so, and recommend a read-only share for agent folders.

## Requests from apps

- **The app's messages come after the agent's instructions.** An app's own system message is kept, after the agent's. The conversation is the app's: Jaggery doesn't trim or summarise it.
- **Fitting:** sizes are estimated at four characters a token. If the agent's instructions, skills and tool definitions and the app's messages don't fit the model's context, the request is refused with the sizes and the context, and the app sees it as a normal API error. This needs the context each runtime really loads a model with, which the inventory doesn't report yet (H1, [#15](https://github.com/jaggery-dev/jaggery/issues/15)). Until it does, the request is sent and the runtime's own error is passed on.
- **The app's own tools:** offered with the agent's; calls to them go back to the app (decision 4).
- **Which models get tools:** as for the house chat, a house model whose runtime reports it can call tools, with at least an 8k context; a hosted model gets only `use_skill`. Any other model gets the instructions and the skills that fit, with no tools.
- **Tool rounds aren't streamed.** The app sees the final answer stream in, after the rounds. Which tools were called goes in a `jaggery` field next to the answer, which apps ignore.
- **Hosted models:** an agent can use an allowed hosted model. It then reads only the shares its file names in `shares`, recorded by `jag agent add` like its servers, which says where the files go; naming none means no share tools. `shares` narrows the shares for any model, to whole shares or to files and folders in them (`family/Recipes`). No skills come from the shares. Its own folder's skills and its MCP servers are sent, because a person picked both for this agent. The whole request is in `jag outbound`, as any hosted request is.
- **Asking other agents:** an agent whose `tools` name `Agent` (or `Agent(kitchen, household)`) gets `ask_agent(agent, task)`, recorded when it is added like its other tools; never by default. The tool's description lists the agents it may ask, with their descriptions, from the house as it is at each request. The task goes to `agent/<name>` as an app's request would, here or on the agent's machine, with a field saying which agent asked; the agent asked then offers no `ask_agent`, so asks go one level deep. The agent asked runs with only what it may reach, so this widens nothing an app on the network couldn't already ask for. A hosted model asks only the agents its file names, since their answers go to the provider. Asks in one round go out at the same time, up to four; the round's other calls run in order. Each ask is a line in `jag agent log` (server `agent`).
- **Writes** happen only through tools a person allowed. MCP servers' write tools need `jag mcp allow`; they are as undoable as the server makes them, and `jag mcp allow` says so. The shares' `write_file` goes to an agent whose `tools` name `Write`, `Edit` or `write_file`, recorded when it is added, only for the files and folders its `shares` name, in a share a person made writable. Every write keeps the old version for 30 days (`jag files restore`). `delete_file` is never offered to agents.

## State

Two new files in the state directory, on the machine that holds them. Older builds don't read them, so adding them needs no migration; a later change to their format goes through `internal/compat` like any state file:
- `agents.json`: per agent, the path, the name, when it was added, and the servers and tools recorded then.
- `mcp.json`: per server, the URL, the header file, the tool list kept at add time and which tools are allowed.

The inventory gains an optional `agents` list (name, description, model, and for the page its skills, tools, servers and what it asks for), which older builds ignore. That stays within protocol 1.

## Decisions

1. **The format.** Decided: Claude Code subagent files and Agent Skills folders. Agent Skills is an open format read by many tools; the subagent file is the most widely copied way to put a model, tools and skills together. goose recipes and Docker cagent files were the other candidates; each is tied to one tool, as Claude's is, and fewer agents are written in them.
2. **Where an agent lives.** Options: (a) on the machine it was added on, routed like a model; (b) copied to every machine. Proposed: **(a)**. It uses routing that already exists and needs no new kind of house data, like shares. The folder can be in a share for editing from anywhere.
3. **How apps reach an agent.** Options: (a) as a model, `agent/<name>`, on `/v1/chat/completions`; (b) a new endpoint; (c) as an MCP tool. Proposed: **(a)**. Every app that can pick a model can use it with no change. `agent/` can't clash with Ollama names, which use `:`; an agent whose name matches a model already on `ai.local` is refused when it is added.
4. **The app's own tools in a request to an agent.** Options: (a) refuse, with "agent/kitchen brings its own tools: send the request without tools, or pick the model directly"; (b) offer both sets, run the agent's, and hand the app's calls back to it. Decided: **(b)**, so coding agents and chat apps with tools can use an agent. The agent's own rounds aren't in the history the app sends back, and a small model can lose track; the how-to says so. An app tool named like one of the agent's is left out, and listed in the reply's `jaggery` field. When a reply mixes the two, only the app's calls go back; the agent's aren't run.
5. **Local (stdio) MCP servers.** Decided: **not run by Jaggery.** A person can run one behind an HTTP bridge of their choice and add that. Running servers means installing and updating programs, which Jaggery doesn't do.
6. **Who can use an agent.** Proposed: **everyone on the home network**, like `ai.local` today. Per-person agents wait for keys (K1, [#14](https://github.com/jaggery-dev/jaggery/issues/14)). `jag mcp allow` says this when it allows a write tool.
7. **No content checks.** Tool results and arguments are not inspected or filtered ([decisions.md](decisions.md#agents-and-content-cmdjagmcpgo-internalshares-internalhosted)). A server's text can steer the model (prompt injection); that is documented, and limited by read-only defaults and the recorded tool list.

## Slices

| Slice | What | Done when |
|---|---|---|
| **M1** | `internal/agents`: the front matter reader, agent files, `SKILL.md` folders, plugin and `.claude` folder layouts, tool name mapping. | Table tests with real Claude Code agent and plugin files: fields read, fields listed as not used, lines refused with their number. |
| **M2** | `jag agent add`, `list`, `remove`; `agents.json`; agents in the inventory and in `/v1/models`; `agent/<name>` reached from any machine and served with its model, instructions and skills, no tools yet. Split from M3 so the first step is something a person can use. | An app sends `agent/kitchen` to any machine and the answer follows the `meal-plan` skill; an edit to the file applies to the next request; refused with the machine's name when it is away. |
| **M3** | Tools: the shares' read-only tools and `use_skill`, the tool rounds (through this machine's own `/mcp`), `tools` and `disallowedTools` applied, fitting. | The `kitchen` done-when without MCP, using the fake runtime from Q2 ([#9](https://github.com/jaggery-dev/jaggery/issues/9)): a skill followed, a recipe read and quoted, the read in `jag files log`. |
| **M4** | In two steps. M4a: `jag mcp add`, `list`, `remove`; `mcp.json`; the header file; read-only MCP tools in agents; `jag agent log`. M4b: `jag mcp allow` and `refresh`, and the test-house scenario. A server's tools also count as asked for when only a `tools` entry names them, as Claude Code's agents do with their parent's servers. | A fake MCP server in the test house: a read-only tool is called; a write tool isn't offered until allowed; a tool added by the server later isn't offered until refreshed. |
| **M5** | Agents on the page: listed with what each can reach, the model it uses, and its warnings. | The page on a phone shows `kitchen`, its skills, its servers and tools, and "asks for more" after the file is edited to ask for a new server. |
| **M6** | Fitting refused with sizes, once the inventory reports each model's loaded context (H1). | A request too long for an 8k model is refused with the sizes and the context. |
| **M7** | A week of use with two or three agents and real apps (Open WebUI, a phone app, a coding agent). Then `docs/how-to/agents.md`. | Notes here on decision 4, the slot sizes, and which Claude Code agents worked unchanged. |

## Questions to settle in M7

- With apps that send their own tools (decision 4), does a small model lose track of what the agent looked at?
- Is a fixed tool list per server too strict for servers that change their tools often?
- Should agents be able to write to writable shares, with every change undoable as it is for other MCP clients?
- Should `jag agent log` keep arguments for servers outside the house, the way `jag outbound` keeps hosted requests word for word?
